# Job OIDC and signed provenance (`id-token: write`)

Status: **implemented**. KERN mints GitHub Actions-compatible job OIDC tokens
and signs KERN-native in-toto/SLSA provenance bundles with the same issuer key.
`actions/attest-build-provenance` / `actions/attest` cannot use a custom
issuer; see [GitHub attestation action compatibility](#github-attestation-action-compatibility).

## Configuration

Job OIDC is disabled unless `KERN_OIDC_ISSUER_KEY_FILE` points at an explicit
PEM private key inside the API container:

- RSA >= 2048-bit (RS256), or
- P-256 EC (ES256).

KERN never generates an ephemeral key. Empty unset disables the feature
cleanly and logs `job OIDC issuer disabled: KERN_OIDC_ISSUER_KEY_FILE is
empty`; the discovery, JWKS, token, and attestation routes return 404
`oidc_disabled`. Invalid key material or an empty issuer URL logs an error and
leaves the feature off.

Generate a key and mount it (Compose deployments):

```sh
mkdir -p /opt/kern/keys
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 \
  -out /opt/kern/keys/oidc.pem
chmod 600 /opt/kern/keys/oidc.pem
```

Set in `/opt/kern/.env`:

```sh
KERN_OIDC_ISSUER_KEY_FILE=/run/kern-oidc-key.pem
KERN_OIDC_ISSUER_KEY_HOST_FILE=/opt/kern/keys/oidc.pem
# Optional: defaults to KERN_PUBLIC_URL. Must be reachable by token consumers
# (cloud STS, verifiers) because they fetch {issuer}/.well-known/jwks.json.
KERN_OIDC_ISSUER_URL=
```

`deployments/docker-compose.yml` and `deployments/docker-compose.ha.yml` pass
both variables to the API and mount the host PEM read-only at
`/run/kern-oidc-key.pem` (default host path `/dev/null` is a no-op when the
feature is disabled). Restart the API after changing the key or issuer URL.

Verify the public issuer documents:

```sh
curl -fsS "$KERN_PUBLIC_URL/.well-known/openid-configuration"
curl -fsS "$KERN_PUBLIC_URL/.well-known/jwks.json"
```

The issuer is `KERN_OIDC_ISSUER_URL` if set, else `KERN_PUBLIC_URL`. It must be
the externally reachable URL whose JWKS consumers will fetch; a localhost URL
works only for local tests.

## Job contract

A job receives `ACTIONS_ID_TOKEN_REQUEST_URL` and
`ACTIONS_ID_TOKEN_REQUEST_TOKEN` only when all of these hold:

1. the issuer is configured and loaded;
2. the run trust level is `trusted`, `protected`, or `deployment` - `fork` and
   `pull_request` runs never receive an id-token request credential;
3. the job's effective `permissions:` map (job-level, else workflow-level) has
   `id-token: write`.

`permissions: write-all` expands to all GitHub Actions scopes, including
`id-token`, `attestations`, and `artifact-metadata`.

`ACTIONS_ID_TOKEN_REQUEST_URL` is
`{KERN_PUBLIC_URL}/api/v1/runners/jobs/{jobID}/oidc-token?api-version=2.0`.
The request token is an HMAC-signed, job-bound credential
(`oidc1.<jobID>.<exp>.<sig>`) with a TTL of job timeout + 5 minutes, clamped to
15 minutes .. 24 hours. It is masked in runner logs and server-side job log
masking alongside clone, GitHub, and cache tokens.

`GET /api/v1/runners/jobs/{jobID}/oidc-token?audience=...` accepts the job
request token or the claimed runner token and mints a 5-minute JWT signed by
the configured key. Required audience query parameter; each request gets a
fresh `jti`. Claims:

| Claim | Value |
| --- | --- |
| `iss` | configured issuer URL |
| `sub` | `repo:<owner/repo>:ref:<ref>` or `repo:<owner/repo>:environment:<env>` |
| `aud` | requested audience |
| `iat`, `exp` | issue time, +5 minutes |
| `jti` | random UUID |
| `repository`, `ref`, `sha`, `actor` | run metadata |
| `workflow`, `environment` | workflow name/path; job environment when set |
| `run_id`, `run_number` | KERN run identity |

The endpoint refuses non-`in_progress` jobs, wrong job tokens, ineligible trust
tiers or permissions, and missing audiences. Minted JWTs are added to server-
side log masking immediately. Tokens and private key bytes are never logged;
the startup log names only issuer URL and algorithm.

Example inside a job (for example AWS STS / Vault):

```sh
curl -fsS -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
  "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=sts.amazonaws.com" | jq -r .value
```

## GitHub attestation action compatibility

`actions/attest-build-provenance` (v4.2.2 and the `actions/attest` action it
calls) is not usable with a KERN-issued OIDC token:

- `@actions/attest` requests a Sigstore Fulcio certificate using OIDC audience
  `sigstore` (`CIContextProvider('sigstore')`) and builds a Sigstore bundle.
- For public repositories it calls `https://fulcio.sigstore.dev` and Rekor;
  for private repositories it calls GitHub's `https://fulcio.githubapp.com`
  and timestamp service. Both Fulcio instances validate OIDC tokens only from
  trusted identity providers such as GitHub Actions
  (`https://token.actions.githubusercontent.com`). A KERN issuer URL and key
  are not in that trust set, so certificate issuance fails.
- The resulting bundle is then uploaded to GitHub's attestations API
  (`POST /repos/{owner}/{repo}/attestations`), which requires a GitHub token
  with `attestations: write` and a supported GitHub repository plan. KERN's
  app-installation token is not a GitHub attestation identity.

KERN therefore does not hide or fake that path. Workflow compilation emits a
warning when a step uses `actions/attest-build-provenance`, `actions/attest`,
or `actions/attest-sbom` explaining the constraint. Use KERN-native signed
provenance instead, which is verifiable against the KERN issuer JWKS.

## KERN-native signed provenance

KERN signs an in-toto Statement v1 (predicate type
`https://slsa.dev/provenance/v1`) over job-supplied subjects with the same
issuer key used for OIDC JWTs.

`POST /api/v1/runners/jobs/{jobID}/attestations` accepts the job OIDC request
token or the claimed runner token and the same trust/permission gate as the
token endpoint. Request:

```json
{
  "subjects": [
    {"name": "dist/app-linux-amd64.tar.gz", "digest": {"sha256": "<64 hex>"}}
  ]
}
```

Limits: 1..1024 subjects, names up to 512 characters, lowercase-normalized
64-hex SHA-256 digests; duplicate name+digest pairs are collapsed. The
statement records repo/ref/sha/workflow/run/actor/event and job/runner builder
metadata (no secrets or raw source payload). Response:

```json
{
  "bundle": {
    "payloadType": "application/vnd.in-toto+json",
    "payload": "<base64 statement>",
    "signatures": [{"keyid": "<JWKS kid>", "sig": "<base64 signature>"}]
  },
  "issuer": "https://ci.example.com",
  "key_id": "<JWKS kid>",
  "jwks_uri": "https://ci.example.com/.well-known/jwks.json",
  "predicate_type": "https://slsa.dev/provenance/v1",
  "subjects": 1
}
```

The `bundle` is a standard DSSE v1 envelope; its signature is over the DSSE
PAE encoding with RS256 or ES256. Verify it with the issuer JWKS:

```sh
# From a KERN job with permissions: {id-token: write}
kern attest create --subject-path 'dist/*' \
  --output dist/provenance.intoto.dsse.json

# Anywhere, using the public issuer URL:
kern attest verify dist/provenance.intoto.dsse.json \
  --issuer https://ci.example.com
```

`kern attest create` reads `ACTIONS_ID_TOKEN_REQUEST_URL` and
`ACTIONS_ID_TOKEN_REQUEST_TOKEN`, hashes files (or `--subject-checksums
dist/SHA256SUMS`), posts to the job attestation endpoint, and writes the DSSE
envelope. When the `kern` CLI is not installed in the job image, use the
stdlib-only script in this repository:

```yaml
jobs:
  release:
    runs-on: [self-hosted, linux, x64]
    permissions:
      contents: write
      id-token: write
    steps:
      - uses: actions/checkout@v7
      # ... build and checksum artifacts into dist/ ...
      - name: Check KERN job OIDC
        id: oidc
        run: |
          if [ -n "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
            echo "enabled=true" >> "$GITHUB_OUTPUT"
          else
            echo "enabled=false" >> "$GITHUB_OUTPUT"
            echo "KERN job OIDC unavailable; skipping signed provenance. Enable KERN_OIDC_ISSUER_KEY_FILE on the KERN API and declare id-token: write."
          fi
      - name: Attest build provenance (KERN-signed)
        if: steps.oidc.outputs.enabled == 'true'
        run: |
          python3 scripts/kern_attest.py \
            --subject-checksums dist/SHA256SUMS \
            --output dist/provenance.intoto.dsse.json
```

Upload the resulting `provenance.intoto.dsse.json` with the release assets.
`kern attest verify --issuer ...` fetches
`{issuer}/.well-known/jwks.json`, verifies the DSSE signature, and prints the
statement type, predicate type, key id, and subjects. `--jwks-url` skips issuer
URL construction.

## Diagnostics and release UX

- Startup log: `job OIDC issuer enabled` (issuer, alg) or
  `job OIDC issuer disabled: ...`.
- Claim-time warning: a job whose effective permissions request `id-token:
  write` gets a `config_warnings` entry when the issuer is disabled or the run
  trust tier is `fork`/`pull_request`. The runner prints it in the first step's
  environment audit (`KERN: env: ... | warnings: ...`), and `kern diagnose`
  shows it on historical runs.
- Compile-time warning: `actions/attest-build-provenance`, `actions/attest`,
  and `actions/attest-sbom` steps warn that GitHub Fulcio/API trust is
  required and point at KERN's signed provenance path.
- `GET /api/v1/meta` exposes `job_oidc_enabled` and `job_oidc_issuer` (distinct
  from SSO `oidc_enabled`/`oidc_issuer`). `kern doctor` reports `job oidc` as
  `ok` with the issuer or `warn` with the remediation when disabled.
- Release workflows should gate on `ACTIONS_ID_TOKEN_REQUEST_URL` and print
  the exact remedy when it is absent (see the snippet above).

| Symptom | Cause | Fix |
| --- | --- | --- |
| `ACTIONS_ID_TOKEN_REQUEST_URL` is empty | Issuer disabled, run is `fork`/`pull_request`, or job lacks `id-token: write` | Check the first-step warning; set `KERN_OIDC_ISSUER_KEY_FILE` and the Compose host mount, use an eligible trust tier, declare the permission |
| `404 oidc_disabled` | Issuer unconfigured or key/issuer URL invalid | Check API startup log; validate the PEM key and `KERN_OIDC_ISSUER_URL`/`KERN_PUBLIC_URL` |
| `403 oidc_not_allowed` | Job trust tier or permissions changed after claim | Re-run on an eligible tier with `id-token: write` |
| Token verifier cannot fetch JWKS | `KERN_OIDC_ISSUER_URL` points at an internal/localhost address | Set it to the public URL that reaches the API |
| `actions/attest-build-provenance` fails at Fulcio | Sigstore trusts GitHub OIDC issuers only | Use KERN-native `kern attest create` / `scripts/kern_attest.py` and verify against KERN JWKS |

## KERN's own release mechanism

`.github/workflows/release.yml` gives the `release` job `id-token: write` and,
when KERN job OIDC is available, signs `dist/SHA256SUMS` subjects into
`dist/provenance.intoto.dsse.json` before uploading release assets. When OIDC
is unavailable it prints the actionable skip message above rather than failing
silently.

Separately, the `manifest` job signs `kern-update.json` with the configured
Ed25519 `KERN_UPDATE_SIGNING_KEY`; runners verify that signature before
self-updating. That signed update manifest and the KERN-signed DSSE release
bundle are independent, verifiable release artifacts.
