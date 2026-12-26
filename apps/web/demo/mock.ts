// In-browser stand-in for the KERN API, used only by the design demo build
// (vite.demo.config.ts). Never imported from src/, so it cannot ship.
import * as d from "./data";

const { iso, now, D, H, M, uid, hex, rnd } = d;
const signedOut = location.hash.includes("signed-out");
const geoOff = location.search.includes("geo=off");
let session = !signedOut;
let prefs: Record<string, unknown> = {};

const day = (i: number) => new Date(now - i * D).toISOString().slice(0, 10);
const page = <T>(xs: T[], q: URLSearchParams) =>
	xs.slice(
		Number(q.get("offset") ?? 0),
		Number(q.get("offset") ?? 0) + Number(q.get("limit") ?? 50),
	);

function listRuns(q: URLSearchParams) {
	let rs = d.runs;
	const project = q.get("project");
	if (project) rs = rs.filter((r) => r.project_slug === project || r.project_id === project);
	const wf = q.get("workflow_id") ?? q.get("workflow");
	if (wf) rs = rs.filter((r) => r.workflow_id === wf || r.workflow_name === wf);
	const text = q.get("q")?.toLowerCase();
	if (text)
		rs = rs.filter((r) =>
			`${r.commit_message} ${r.project_slug} ${r.actor} ${r.ref}`.toLowerCase().includes(text),
		);
	const active = (s: string) => s === "in_progress" || s === "queued" || s === "awaiting_approval";
	const counts = {
		all: rs.length,
		running: rs.filter((r) => active(r.status)).length,
		completed: rs.filter((r) => r.status === "completed").length,
		median_seconds: 312,
		failed: rs.filter((r) => r.conclusion === "failure").length,
		success: rs.filter((r) => r.conclusion === "success").length,
		cancelled: rs.filter((r) => r.conclusion === "cancelled").length,
	};
	const st = q.get("status") ?? q.get("conclusion") ?? "";
	if (st === "active") rs = rs.filter((r) => active(r.status));
	else if (st) rs = rs.filter((r) => st.split(",").includes(r.status) || r.conclusion === st);
	return { runs: page(rs, q), total: rs.length, counts };
}

const deliveries = Array.from({ length: 26 }, (_, i) => ({
	id: uid(),
	provider: "github",
	delivery_id: hex(12),
	event: ["push", "pull_request", "check_run", "release"][i % 4]!,
	payload: { ref: "refs/heads/main", repository: { full_name: d.projects[i % 7]!.repo_full_name } },
	status: i === 5 ? "failed" : i % 6 === 2 ? "ignored" : "processed",
	error: i === 5 ? "compile error: unknown runner label gpu" : "",
	received_at: iso(now - i * 19 * M),
	processed_at: iso(now - i * 19 * M + 900),
}));
const cache = Array.from({ length: 18 }, (_, i) => ({
	id: uid(),
	project_id: d.projects[i % 7]!.id,
	key: `${["pnpm", "go-build", "playwright"][i % 3]}-linux-${hex(8)}`,
	version: hex(10),
	scope: "refs/heads/main",
	size_bytes: Math.round(3e7 + rnd() * 6e8),
	created_at: iso(now - i * 9 * H),
	last_used_at: iso(now - i * 2 * H),
	expires_at: null,
}));
const secret = (name: string, project: string | null, env: string | null = null) => ({
	id: uid(),
	name,
	project_id: project,
	environment_id: env,
	created_at: iso(now - 40 * D),
	updated_at: iso(now - 6 * D),
});
const usageDays = Array.from({ length: 30 }, (_, i) => {
	const jobs = Math.round(40 + rnd() * 90) * (i % 7 > 4 ? 0.4 : 1);
	return {
		date: `${day(29 - i)}T00:00:00Z`,
		seconds: jobs * 130,
		billable_minutes: Math.round(jobs * 2.6),
		jobs: Math.round(jobs),
		failed_jobs: Math.round(jobs * 0.07),
	};
});

let settings: Record<string, unknown> = {
	settings: {},
	self_heal: "approve",
	public_ci: "on",
	auto_update: "off",
	auto_concurrency: "on",
	runner_autostart: "on",
	notify_url: "",
	notify_secret_set: false,
	notify_events: "failure",
	toolset: "",
	notify_format: "kern",
	disk_alert_pct: "10",
	max_transient_retries: "2",
	min_runner_version: "",
	quarantine_dev_runners: "off",
	agent_webhook_url: "",
	agent_webhook_secret_set: false,
	agent_auto_token: "off",
	auto_connect_repos: "off",
};

function route(method: string, path: string, q: URLSearchParams, body: unknown): unknown {
	const seg = path.split("/").filter(Boolean);
	const project =
		seg[0] === "projects"
			? d.projects.find((p) => p.slug === seg[1] || p.id === seg[1])
			: undefined;
	if (method !== "GET") {
		if (path === "/auth/login") session = true;
		if (path === "/auth/logout") session = false;
		if (path === "/auth/me/prefs") prefs = (body as { prefs: Record<string, unknown> }).prefs;
		if (path === "/settings") {
			settings = { ...settings, ...(body as Record<string, unknown>) };
			return settings;
		}
		const run = seg[0] === "runs" && d.runs.find((r) => r.id === seg[1]);
		if (run && seg[2] === "approve") {
			d.restart(run, (j) => j.status === "waiting_approval");
			return { ok: true };
		}
		if (run && seg[2] === "cancel") {
			for (const j of d.jobsByRun[run.id]!)
				if (j.status !== "completed") {
					j.status = j.conclusion = "cancelled";
					j.completed_at = iso(Date.now());
				}
			run.status = run.conclusion = "cancelled";
			run.completed_at = iso(Date.now());
			return { ok: true };
		}
		if (run && seg[2] === "rerun") {
			const only = body as { failed?: boolean; jobs?: string[] } | undefined;
			d.restart(run, (j) =>
				only?.jobs ? only.jobs.includes(j.key) : only?.failed ? j.conclusion !== "success" : true,
			);
			return { run };
		}
		const held =
			seg[0] === "jobs" &&
			d.runs.find((r) => d.jobsByRun[r.id]?.some((j) => j.id === seg[1] && seg[2]));
		if (held && seg[2] === "approve") {
			d.restart(held, (j) => j.status === "waiting_approval");
			return { ok: true };
		}
		if (held && seg[2] === "reject") {
			const j = d.jobsByRun[held.id]!.find((x) => x.id === seg[1])!;
			Object.assign(j, {
				status: "completed",
				conclusion: "failure",
				completed_at: iso(Date.now()),
			});
			Object.assign(held, {
				status: "completed",
				conclusion: "failure",
				completed_at: iso(Date.now()),
			});
			return { ok: true };
		}
		if (project && path.endsWith("/runs")) return { run: d.startRun(project.slug) };
		return { ok: true };
	}
	switch (path) {
		case "/auth/me":
			return session ? { user: d.user, prefs } : undefined;
		case "/meta":
			return {
				name: "kern",
				version: "v1.0.0",
				env: "production",
				source_max_bytes: 5e7,
				previews: true,
				oidc_enabled: true,
				oidc_issuer: "https://id.example.dev",
				oidc_default_role: "member",
				oidc_jit: true,
				allow_org_create: true,
			};
		case "/orgs":
			return {
				orgs: ["Acme Engineering", "Acme Labs"].map((name, i) => ({
					id: i ? uid() : d.ORG,
					slug: name.toLowerCase().replace(" ", "-"),
					name,
					role: "owner",
					active: !i,
					created_at: iso(now - 200 * D),
				})),
			};
		case "/runs":
			return listRuns(q);
		case "/runs/jobs":
			return {
				jobs: Object.fromEntries(
					(q.get("ids") ?? "").split(",").map((id) => [
						id,
						// Like the API, the list leaves the steps out.
						(d.jobsByRun[id] ?? []).map((j) => ({ ...j, steps: undefined })),
					]),
				),
			};
		case "/runs/day-counts": {
			const n = Number(q.get("days") ?? 14);
			const out = new Map<
				string,
				{
					day: string;
					project: string;
					total: number;
					failed: number;
					cancelled: number;
					live: number;
				}
			>();
			for (const r of d.runs) {
				const key = r.created_at.slice(0, 10);
				if (key < day(n)) continue;
				const k = `${key}${r.project_slug}`;
				const c = out.get(k) ?? {
					day: key,
					project: r.project_slug,
					total: 0,
					failed: 0,
					cancelled: 0,
					live: 0,
				};
				c.total++;
				if (r.conclusion === "failure") c.failed++;
				if (r.conclusion === "cancelled") c.cancelled++;
				if (r.status === "in_progress") c.live++;
				out.set(k, c);
			}
			return { days: [...out.values()] };
		}
		case "/overview": {
			const fails = d.runs.filter((r) => r.conclusion === "failure");
			return {
				overview: {
					runs_total: d.runs.length,
					runs_success: d.runs.length - fails.length,
					runs_failure: fails.length,
					runs_active: 4,
					jobs_queued: d.queuedJobs().length,
					jobs_running: d.runners.reduce((n, r) => n + r.active_jobs, 0),
					runners_online: 4,
					runners_total: 5,
					avg_queue_seconds: 6,
					avg_run_seconds: 251,
					p95_queue_seconds: 31,
					last_run_at: d.runs[0]!.created_at,
				},
				series: usageDays.map((u) => ({ time: u.date, value: u.jobs })),
				failures: fails.slice(0, 5),
				cache: { entries: cache.length, bytes: 6.2e9 },
				webhooks: { failed_24h: 1, last_error: "compile error: unknown runner label gpu" },
				unmatched_queued: 0,
				storage: { free_bytes: 6.1e10, total_bytes: 1.2e11, min_free_percent: 15 },
			};
		}
		case "/jobs":
			return { jobs: d.queuedJobs() };
		case "/runners":
			return { runners: d.runners };
		case "/projects":
			return { projects: d.projects, summaries: d.summaries };
		case "/instance/map":
			return geoOff
				? {
						control: null,
						geo_enabled: false,
						geocode_enabled: false,
						runners: d.runners.map((r) => ({
							id: r.id,
							name: r.name,
							status: r.status,
							lat: null,
							lng: null,
							city: "",
							country: "",
							geo_source: "",
							jobs: r.active_job_list.map((j) => ({ runner_id: r.id, key: j.key, name: j.name })),
						})),
					}
				: {
						control: { lat: 50.08, lng: 14.43, city: "Prague", country: "CZ", source: "manual" },
						geo_enabled: true,
						geocode_enabled: true,
						runners: d.runners.map((r) => ({
							id: r.id,
							name: r.name,
							status: r.status,
							lat: r.geo_lat,
							lng: r.geo_lng,
							city: r.geo_city,
							country: r.geo_country,
							geo_source: "manual",
							jobs: r.active_job_list.map((j) => ({ runner_id: r.id, key: j.key, name: j.name })),
						})),
					};
		case "/instance/update":
			return {
				ok: true,
				current: "v1.0.0",
				latest: "v1.0.1",
				url: "https://github.com/Dvorinka/kern/releases",
				available: true,
				checked_at: iso(now),
				repo: "Dvorinka/kern",
				auto_update: "off",
				manifest_ok: true,
				updater: "idle",
			};
		case "/notifications": {
			const wait = d.runs.find((r) => r.status === "awaiting_approval");
			const list = [
				...(wait
					? [
							{
								id: "n1",
								kind: "run_approval",
								title: `${wait.project_slug} needs approval`,
								sub: `${wait.workflow_name} #${wait.run_number}`,
								href: `/runs/${wait.id}`,
								created_at: wait.created_at,
							},
						]
					: []),
				{
					id: "n2",
					kind: "run_failed",
					title: "auth-service CI failed on main",
					sub: "Go tests",
					href: `/runs/${d.failing.id}`,
					created_at: d.failing.completed_at,
				},
				{
					id: "n3",
					kind: "runner_offline",
					title: "win-01 is offline",
					sub: "Last seen 3h ago",
					href: "/runners",
					created_at: iso(now - 3 * H),
				},
			];
			return { notifications: list, count: list.length };
		}
		case "/usage": {
			const span = Number(q.get("days") ?? 30) / 30;
			const share = (n: number, i: number) => {
				const all = Array.from({ length: n }, (_, k) => 1 / (k + 1.6));
				return Math.round((412000 * span * all[i]!) / all.reduce((a, b) => a + b, 0));
			};
			return {
				usage: {
					totals: {
						runner_seconds: Math.round(412000 * span),
						billable_minutes: 6866,
						jobs: 1920,
						runs: d.runs.length,
						runs_success: d.runs.filter((r) => r.conclusion === "success").length,
						queue_median_seconds: 5,
						job_median_seconds: 92,
					},
					days: usageDays.slice(-Number(q.get("days") ?? 30)),
					projects: d.projects.map((p, i) => ({
						slug: p.slug,
						name: p.name,
						seconds: share(d.projects.length, i),
						runs: d.summaries[p.slug]!.total_runs,
					})),
					runners: d.runners.map((r, i) => ({
						name: r.name,
						seconds: share(d.runners.length, i),
						jobs: Math.round(800 / (i + 1)),
					})),
					failures: [
						{ kind: "script_failure", count: 14, fixable: 0 },
						{ kind: "network_flake", count: 5, fixable: 5 },
						{ kind: "out_of_memory", count: 2, fixable: 2 },
					],
				},
				days: 30,
				rate_usd_per_min: 0.008,
				hosted_equiv_usd: 54.93 * span,
			};
		}
		case "/artifacts":
			return {
				artifacts: d.artifacts,
				stats: {
					count: d.artifacts.length,
					bytes: d.artifacts.reduce((n, a) => n + a.size_bytes, 0),
				},
			};
		case "/releases":
			return { releases: [] };
		case "/cache":
			return {
				entries: cache,
				stats: {
					entries: cache.length,
					bytes: cache.reduce((n, c) => n + c.size_bytes, 0),
					hits: 1840,
					misses: 122,
				},
			};
		case "/secrets":
			return {
				secrets: [
					secret("REGISTRY_TOKEN", null),
					secret("SIGNING_KEY", null),
					secret("DEPLOY_KEY", d.projects[1]!.id, d.environments[0]!.id),
					secret("SEARCH_API_KEY", d.projects[1]!.id),
					secret("DATABASE_URL", d.projects[0]!.id),
				],
			};
		case "/vars":
			return {
				vars: [
					{
						id: uid(),
						project_id: d.projects[1]!.id,
						name: "PUBLIC_ORIGIN",
						value: "https://console.example.dev",
						created_at: iso(now),
						updated_at: iso(now),
					},
				],
			};
		case "/deployments":
			return {
				deployments: d
					.deployments()
					.filter((x) => !q.get("project") || x.project_slug === q.get("project")),
			};
		case "/webhooks/deliveries": {
			const st = q.get("status");
			const ev = q.get("event");
			const xs = deliveries.filter((x) => (!st || x.status === st) && (!ev || x.event === ev));
			const tally = (k: "status" | "event") =>
				deliveries.reduce<Record<string, number>>(
					(m, x) => ({ ...m, [x[k]]: (m[x[k]] ?? 0) + 1 }),
					{},
				);
			return {
				deliveries: page(xs, q),
				total: xs.length,
				counts: tally("status"),
				events: tally("event"),
			};
		}
		case "/members":
			return {
				members: ["maya", "jonas", "priya"].map((n, i) => ({
					id: i ? uid() : d.user.id,
					email: `${n}@example.dev`,
					name: n[0]!.toUpperCase() + n.slice(1),
					role: i ? "member" : "owner",
					created_at: iso(now - 90 * D),
				})),
			};
		case "/audit":
			return {
				events: [
					"run.dispatch",
					"secret.update",
					"runner.drain",
					"project.create",
					"token.create",
				].map((action, i) => ({
					id: uid(),
					org_id: d.ORG,
					action,
					target: d.projects[i]!.slug,
					actor: "maya@example.dev",
					metadata: {},
					created_at: iso(now - i * 5 * H),
				})),
			};
		case "/auth/tokens":
			return {
				tokens: [
					{
						id: uid(),
						name: "laptop",
						prefix: "kern_a81f",
						scopes: ["read", "write"],
						projects: [],
						labels: [],
						max_concurrent_jobs: 0,
						pull_request: 0,
						github_login: "",
						last_used_at: iso(now - H),
						expires_at: null,
						created_at: iso(now - 30 * D),
					},
				],
			};
		case "/auth/sessions":
			return {
				sessions: [
					{ id: "s1", created_at: iso(now - D), expires_at: iso(now + 20 * D), current: true },
				],
			};
		case "/settings":
			return settings;
		case "/github-app/status":
			return { env_app: null, apps: [] };
		case "/github-app/manifest":
			return { url: "https://github.com/settings/apps/new", manifest: {} };
		case "/notifications/deliveries":
			return { deliveries: [] };
	}
	if (seg[0] === "runs" && seg[1]) {
		const run = d.runs.find((r) => r.id === seg[1]);
		if (!run) return undefined;
		if (seg[2] === "diagnose") return { run, jobs: [], runners: {} };
		const jobs = d.jobsByRun[run.id];
		const green = d.runs.find(
			(r) =>
				r.id !== run.id &&
				r.workflow_id === run.workflow_id &&
				r.ref === run.ref &&
				r.conclusion === "success",
		);
		const failedJob = jobs.find((j) => j.conclusion === "failure");
		const similar = d.runs
			.filter(
				(r) =>
					r.id !== run.id &&
					r.project_slug === run.project_slug &&
					r.conclusion === "failure" &&
					r.classification === run.classification,
			)
			.slice(0, 3)
			.flatMap((r) => {
				const j = d.jobsByRun[r.id]?.find((x) => x.conclusion === "failure");
				if (!j) return [];
				return [
					{
						run_id: r.id,
						job_id: j.id,
						workflow_name: r.workflow_name,
						run_number: r.run_number,
						project_slug: r.project_slug,
						job_name: j.name,
						classification: j.classification || r.classification || "script_failure",
						failure_step: j.steps?.find((s) => s.conclusion === "failure")?.name ?? "",
						completed_at: r.completed_at,
					},
				];
			});
		return {
			run,
			jobs,
			plan: null,
			deployments: d.deployments().filter((x) => x.run_id === run.id),
			workflow: {
				id: run.workflow_id,
				path: run.workflow_path,
				name: run.workflow_name,
				commit_sha: run.sha,
			},
			baseline: green ? { run: green, jobs: d.jobsByRun[green.id] } : null,
			similar_failures: failedJob ? similar : [],
		};
	}
	if (seg[0] === "public") {
		const run = d.runs.find((r) => r.id === seg[2])!;
		return { run, jobs: d.jobsByRun[run.id] };
	}
	if (seg[0] === "jobs") return { previews: [] };
	if (seg[0] === "steps") {
		const failed =
			Object.values(d.jobsByRun)
				.flat()
				.flatMap((j) => j.steps ?? [])
				.find((s) => s.id === seg[1])?.conclusion === "failure";
		const text = seg[2] === "summary" ? "" : failed ? d.LOG_FAIL : d.LOG_OK;
		return { text, next_offset: text.length, size: text.length };
	}
	if (project) {
		if (!seg[2])
			return { project, workflows: d.workflows.filter((w) => w.project_id === project.id) };
		if (seg[2] === "workflows")
			return { workflows: d.workflows.filter((w) => w.project_id === project.id) };
		if (seg[2] === "environments")
			return { environments: d.environments.filter((e) => e.project_id === project.id) };
		if (seg[2] === "icons") return { icons: [], icon_path: "", source: "" };
		if (seg[2] === "invites") return { invites: [] };
		if (seg[2] === "settings")
			return {
				settings: {},
				self_heal: "on",
				fork_gate: "on",
				pr_trust: "off",
				flaky_quarantine: "off",
				auto_concurrency: "off",
				icon_path: "",
				notify_url: "",
				artifact_quota_mb: "",
				artifact_bytes: 4e8,
				max_concurrent_jobs: "",
				max_transient_retries: "",
				prime_workflow: "",
				prime_auto: "",
				on_pr_close: "",
			};
	}
	return undefined;
}

export function installMock() {
	const real = globalThis.fetch;
	globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
		const req = input instanceof Request ? input : new Request(input, init);
		const url = new URL(req.url);
		if (!url.pathname.startsWith("/api/v1")) return real(input, init);
		const text = req.method === "GET" ? "" : await req.text();
		d.tick();
		const out = route(
			req.method,
			decodeURIComponent(url.pathname.slice(7)),
			url.searchParams,
			text ? JSON.parse(text) : undefined,
		);
		if (out === undefined) console.warn("demo: no fixture for", req.method, url.pathname);
		return new Response(
			JSON.stringify(out ?? { error: { code: "not_found", message: "Not part of the demo" } }),
			{
				status: out === undefined ? (url.pathname.endsWith("/auth/me") ? 401 : 404) : 200,
				headers: { "Content-Type": "application/json" },
			},
		);
	};
	// Live step logs: replay the sample log a line at a time.
	globalThis.EventSource = class extends EventTarget {
		onerror = null;
		timer: ReturnType<typeof setInterval>;
		constructor() {
			super();
			const lines = d.LOG_OK.split("\n");
			let i = 0;
			let offset = 0;
			this.timer = setInterval(() => {
				if (i >= lines.length - 1) return clearInterval(this.timer);
				const text = `${lines[i++]}\n`;
				this.dispatchEvent(new MessageEvent("log", { data: JSON.stringify({ offset, text }) }));
				offset += text.length;
			}, 700);
		}
		close() {
			clearInterval(this.timer);
		}
	} as unknown as typeof EventSource;
}
