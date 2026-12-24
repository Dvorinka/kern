# Contributor access

A maintainer, or the maintainer's agent, can give an outside contributor
temporary access to one project's CI, or to just one pull request. The
contributor can then use it from the `kern` CLI or MCP. The access is tied
to the contributor's GitHub account: anyone else who sees the invite link
cannot use it. Operators can also create, copy, list, and revoke invites from
the project detail page's Invites card (admin role and admin token scope).

## Flow

```sh
# maintainer (or their agent)
kern invite create --project herald --pr 120
#   invite for @vestyxdev (contributor, herald PR #120), expires ...
#   kern invite accept 'https://kern.example/invite/<id>#<secret>'

# contributor (or their agent)
kern invite accept 'https://kern.example/invite/<id>#<secret>'
#   Open https://github.com/login/device and enter code ABCD-1234, signed in as @vestyxdev.
kern whoami                      # token limited to herald PR #120 (read,write) as @vestyxdev
kern runs list --project herald --pr 120
kern diagnose <run-id>
kern runs rerun <run-id> --failed
```

Headless agents cannot always hold a foreground process open while the human
approves in a browser, so the flow splits in two:
`kern invite accept '<url>' --no-wait` starts the flow, prints the code and
exits, saving the pending state (mode `0600`) next to the CLI config. After
approval, `kern invite claim '<url>'` polls that same device code to
completion and saves the token. A plain `kern invite accept '<url>'` also
resumes a live pending flow for the same invite instead of starting a new
code; an expired pending flow is discarded and restarted. Only one pending
flow is kept per machine.

With `--pr` set and `--github` omitted, the invite goes to the PR author.
KERN looks the author up through the project's GitHub App or token. A
project without a GitHub repo needs `--github LOGIN`. Link-only invites are
not issued.

## Why a leaked link is harmless

1. The link carries a random secret in its URL fragment (`#...`). Browsers
   and proxies do not send fragments, so it stays out of server logs.
2. The secret alone only lets someone start a claim. To finish, they must
   approve GitHub's device flow, and KERN reads the approving account from
   GitHub's `/user`. If it is not the invited login, the claim is refused
   and audited as `invite.claim_denied`.
3. A successful claim consumes the invite. It is single use.

The GitHub user token from the device flow is used for that one `/user`
lookup and is never stored.

Residual risk: the device flow does not stop phishing. If the invited person
is talked into entering a code that someone else started, that other person
gets the token. Only enter a code that your own `kern invite accept` printed.
GitHub's approval screen shows the app's name. Revoking the invite deletes
the token.

## What the issued token can do

The invite mints an ordinary API token (`kern_...`). It is owned by the
inviter's user, so it can never outrank the inviter. It is also narrowed:

| Profile | Scopes | Reach |
| --- | --- | --- |
| `viewer` | read | the project, or one PR if `--pr` is given |
| `contributor` (default) | read, write | one PR only (`--pr` required) |
| `maintainer` | read, write | the whole project; only an admin with an admin-scope token can create it |

A project-scoped token cannot list the whole runner fleet (`kern runners
list`, the fleet half of `kern doctor`, `/overview`); the server refuses
those surfaces rather than narrowing them. `kern doctor` notices the scoped
grant, reports those checks as `skip` (exit still zero when the scoped
project endpoints answer), and checks the token's projects directly. For the
runner behind a specific failed run, `kern diagnose <run-id>` and
`kern runs show <run-id>` carry the runner name and version — that is the
supported diagnostic path for scoped tokens.

A token limited to a PR (`pull_request > 0`) may only:

- read that PR's runs, jobs, step logs, diagnosis and artifacts;
- rerun or cancel that PR's runs;
- use MCP. `tools/list` advertises only the tools above, and resources are
  refused.

It cannot dispatch workflows, change project settings, read secrets or
variables, search logs across PRs, mint child tokens, create invites, or
`exec` into jobs. A run from another PR answers 404, the same as a run that
does not exist. `GET /runs` needs `?project=<slug>&pr=<n>`.

Defaults: the token lives 72h (`--ttl`, max 30 days), the unclaimed invite
lives 7 days (`--expires`), and the token holds at most 1 concurrent job
(`--concurrency`, 1-8). Rerunning is compute, so keep the cap low.

`kern invite revoke <id> --project S` revokes the invite and deletes the
token it issued. `kern invite list --project S` shows each invite as
pending, claimed, revoked or expired.

Every claimed token is pseudonymous rather than anonymous. Other users see
the token name `invite:<login>:<project>#<pr>`. The audit log records which
invite, GitHub account (login and numeric id) and token acted. Logs a
contributor can read are their own PR's job logs, with stored secrets masked
as usual. Arbitrary program output is not otherwise redacted.

## Server setup

Claiming needs a GitHub client id with **device flow enabled**:

1. In the GitHub App KERN already uses (or a dedicated OAuth App), open
   *Settings > General* and tick **Enable Device Flow**.
2. Set `KERN_GITHUB_CLIENT_ID` to that app's client id (`Iv1...` / `Iv23...`).
   No client secret is needed.

Without it, `invite create` still works but warns, and `accept` fails with
`device_flow_unconfigured`. For GitHub Enterprise Server, `KERN_GITHUB_API_URL`
(`https://ghe.example/api/v3`) also selects the device-flow host.

## Not in this version

- Email delivery of invites.
- Owner/role checks against the GitHub repository itself (for example
  requiring the claimant to still be the PR author at claim time).
- Infrastructure redaction of logs (runner names, internal hosts) beyond
  secret masking.
