# Runner fleet on shared hosts

Keep the control plane and ingress responsive when CI runners share a host.
On an LXC/VM where `runtime.NumCPU()` reports the host's logical CPUs (for
example 20 on a 14C/20T Proxmox host), each runner job container gets the full
host CPU ceiling unless `KERN_JOB_CPUS` is pinned. A few concurrent Go builds
or multi-arch image jobs can then saturate the host, starve Postgres and the
Cloudflare tunnel, and surface as 502/530 (error 1033) at the edge.

For a four-runner LXC fleet sharing a 20-thread host with the control plane:

- Point runners at the control plane over the LAN, not the public tunnel:
  `KERN_CONTROL_URL=http://<control-plane-LAN-IP>:8080`. This keeps heartbeats,
  claims, logs, and the `type=gha` cache API off Cloudflare and lets jobs keep
  reporting while the tunnel is down. Job containers must be able to reach
  that address; verify from a job container before rolling it out.
- Cap per-runner capacity: `KERN_RUNNER_CONCURRENCY=1`,
  `KERN_RUNNER_MAX_CONCURRENCY=1` (disable elastic burst), `KERN_JOB_CPUS=4`,
  `KERN_RUNNER_LOAD_GATE=0`, `KERN_RUNNER_PSI_GATE=25`. That bounds each
  runner CT to four job CPUs (16 total across four CTs) while giving each job
  four CPUs; two concurrent 2-CPU jobs caused Playwright e2e timeouts, so
  prefer one job at four CPUs over two at two. Preserve `KERN_JOB_MEMORY`,
  labels, work-root mounts, and the join token.
- Keep a co-located compose runner conservative: `KERN_RUNNER_CONCURRENCY=1`,
  `KERN_RUNNER_MAX_CONCURRENCY=1`, `KERN_JOB_CPUS=2`,
  `KERN_RUNNER_PSI_GATE=25` (the compose runner already talks to
  `http://api:8080`). Start it with `--profile runner`.
- Give the control-plane CT/VM its own CPU and memory budget (for example
  `cores: 4`, memory 8 GiB, plus a higher LXC `cpuunits` than CI hosts if
  available) and keep `cloudflared` on that CT. Adding CI runners to the
  control-plane CT does not replace a CPU budget for it.

External dockerized runner recipe (run inside each runner CT):

```sh
docker run -d --name kern-runner --restart always \
  --env-file /root/kern-runner.env \
  -e KERN_CONTROL_URL=http://<control-plane-LAN-IP>:8080 \
  -e KERN_RUNNER_CONCURRENCY=1 \
  -e KERN_RUNNER_MAX_CONCURRENCY=1 \
  -e KERN_JOB_CPUS=4 \
  -e KERN_RUNNER_PSI_GATE=25 \
  -v /opt/kern/work:/opt/kern/work \
  -v /github:/github \
  -v /var/run/docker.sock:/var/run/docker.sock \
  ghcr.io/dvorinka/kern-runner@sha256:<release-digest>
```

Keep `KERN_RUNNER_UPDATE=1` in the runner env for the signed self-update
channel, and re-apply these values when rebuilding runners (`<User>:<Host>`
`kern-ops` rolling replacements preserve the existing container env; do not
replace them with an old recipe).

## Smart host-group budgeting, fast lanes, and disk caps

Co-located runners sharing one physical host can coordinate through a single
scheduler budget instead of static worst-case throttling:

- **Shared host-group budget:** Set the same `KERN_HOST_GROUP=<group>` plus
  `KERN_HOST_CPU_BUDGET=16` and `KERN_HOST_MEM_BUDGET=48g` on co-located
  runners. The scheduler sums estimated CPU and memory of active jobs across
  the group before claiming heavy/medium work.
- **Light fast-lane slots:** Set `KERN_RUNNER_LIGHT_SLOTS=2` so historically
  light jobs (`resource_class=light`: short runtime, low CPU/RAM peak) claim
  ahead of saturated heavy queues with `--cpu-shares 256`, capped at 2 CPUs
  and 1536 MiB RAM.
- **Work-conserving solo sizing:** Set `KERN_JOB_CPUS_MAX=8` to let a lone
  trusted heavy/medium job expand to 8 CPUs when no sibling job is active and
  no overload gate is engaged.
- **Warm container pool:** Set `KERN_RUNNER_WARM_POOL=1` to pre-create idle
  default-image containers for trusted jobs (resized with `docker update`
  when needed).
- **BuildKit and stale job-image GC:** Runners seed a BuildKit TOML config
  and run `docker buildx prune --builder kern` capped by `KERN_BUILDX_KEEP`
  (default `8g`). `KERN_RUNNER_JOB_IMAGE_MAX_AGE` (default `72h`) sweeps unused
  in-job Docker images during routine image GC.
