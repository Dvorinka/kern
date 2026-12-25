# Deployment workflow examples

Reusable KERN / GitHub Actions workflow templates for common deployment
targets. Copy one into `.github/workflows/` of the project that owns the
release and define the named secrets/variables in KERN (project or
environment scope). Every step executes on a runner; the KERN API never
opens SSH connections, runs `kubectl`, or calls Docker on your behalf.

| Template | Target | Secrets / configuration |
| --- | --- | --- |
| `docker-deploy.yml` | Docker Compose stack on the runner host (docker socket) | `REGISTRY_PASSWORD` (optional private registry), compose file and `.env` in the repo |
| `ssh-deploy.yml` | Remote host over SSH/rsync | `DEPLOY_SSH_KEY`, `DEPLOY_KNOWN_HOSTS`, `DEPLOY_HOST`, `DEPLOY_USER`, `DEPLOY_PATH` |
| `http-webhook.yml` | Deployment webhook / control API | `DEPLOY_WEBHOOK_URL`, optional `DEPLOY_WEBHOOK_TOKEN`; uses job OIDC `id-token: write` |
| `kubernetes-apply.yml` | Kubernetes cluster via `kubectl apply` | `KUBE_CONFIG` (base64 kubeconfig), `KUBE_NAMESPACE` (optional), `kubectl` on the runner image |

## Notes

- `environment: production` gates the job with KERN environment protection
  rules (approvals, wait, branch pattern, reviewer list). Rename it to match
  your environment; create/protect the environment in the UI or with
  `kern environments set production --protected true --approvals 1 --project <slug>`.
- `id-token: write` issues a short-lived job OIDC JWT only when
  `KERN_OIDC_ISSUER_KEY_FILE` is configured; `ACTIONS_ID_TOKEN_REQUEST_URL` and
  `ACTIONS_ID_TOKEN_REQUEST_TOKEN` are provided to the job and the minted
  token is masked in logs. Fork and pull_request runs never receive it.
- Add a post-deploy health check by passing `health_url` (and optional
  `health_timeout_seconds`, `health_expected_status`) on a manual trigger,
  promotion, or rollback. Private/loopback targets stay blocked unless
  `KERN_DEPLOY_ALLOW_PRIVATE=true` is set on the API.
- Promote and roll back from the CLI or UI:
  - `kern deployments promote staging production --project <slug>`
  - `kern deployments rollback <deployment-id>`
  - `kern deployments history --project <slug> --env production`
