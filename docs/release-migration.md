# Migrating release tags from GitHub self-hosted runners to KERN

KERN already ingests annotated and lightweight tag pushes. For an annotated
tag it uses the tagged commit SHA (`head_commit.id`), not the tag object SHA;
for a lightweight tag it uses the push `after` SHA. No workflow rewrite is
required for ingestion.

The v0.22.1 production miss was operational, not a webhook parsing failure:
the synced `Release` workflow was disabled in KERN, so the correctly processed
tag delivery intentionally started nothing.

## Preflight

Before cutting over a repository, run:

```sh
kern projects readiness <project> <workflow>
```

Treat every `BLOCKER` as release-blocking. The check covers:

- workflow disabled state;
- whether push events for `refs/tags/v*` match the workflow trigger filters;
- online runner coverage for each job's exact `runs-on` label set;
- GHCR publishing that still depends on `GITHUB_TOKEN`;
- referenced but undefined `secrets.*` and `vars.*` (reported as warnings
  because some workflows deliberately treat them as optional).

## Runner labels

KERN runners advertise `self-hosted` plus OS/architecture labels. Linux x64
docker runners normally include `linux`, `x64`, `ubuntu-latest`, and `docker`.
A legacy workflow using:

```yaml
runs-on: [self-hosted, linux, x64]
```

therefore matches the KERN fleet without changing the workflow. If the fleet
uses custom labels, either register those labels on the runners or migrate the
workflow to a canonical label such as `ubuntu-latest`.

## GHCR credentials

KERN mints GitHub App installation tokens for `GITHUB_TOKEN`. GHCR does not
accept those tokens for package publishing. Store a classic PAT with
`write:packages` as `GHCR_TOKEN` and use this dual-path login pattern:

```yaml
- name: verify GHCR credentials on KERN
  env:
    GHCR_TOKEN: ${{ secrets.GHCR_TOKEN }}
  run: |
    if [ -n "${KERN_CACHE_DIR:-}" ] && [ -z "$GHCR_TOKEN" ]; then
      echo "GHCR_TOKEN is required on KERN" >&2
      exit 1
    fi
- uses: docker/login-action@v4
  with:
    registry: ghcr.io
    username: ${{ github.actor }}
    password: ${{ secrets.GHCR_TOKEN || secrets.GITHUB_TOKEN }}
```

`KERN_CACHE_DIR` is present on KERN jobs and absent on GitHub-hosted legacy
jobs, so the preflight fails closed only on KERN while the fallback keeps the
GitHub release path working during migration.

## Cutover order

1. Sync the repository and confirm `kern projects readiness` is ready.
2. Enable the release workflow in KERN if it is disabled.
3. Push a lightweight or annotated `v*` tag and inspect
   `kern runs list -p <project>` plus the webhook delivery detail.
4. Keep the GitHub Actions workflow enabled until the KERN release has proven
   artifact upload, image publishing, signing, and downstream tap updates.
5. Only then disable or delete the legacy GitHub self-hosted release lane.

Do not delete the GitHub path before parity is proven: KERN and GitHub receive
independent webhooks, and KERN readiness does not suppress a simultaneously
enabled legacy workflow.
