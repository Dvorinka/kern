// Deterministic sample data for the design demo. Typed against the generated
// OpenAPI schemas so the demo breaks at type-check time when the contract moves.
import type {
	Artifact,
	Deployment,
	Environment,
	Job,
	Project,
	ProjectSummary,
	QueuedJob,
	Run,
	Runner,
	Step,
	Workflow,
} from "../src/lib/types";

let seed = 7;
const rnd = () => {
	seed = (seed * 1664525 + 1013904223) >>> 0;
	return seed / 4294967296;
};
const pick = <T>(xs: readonly T[]): T => xs[Math.floor(rnd() * xs.length)]!;
const hex = (n: number) =>
	Array.from({ length: n }, () => Math.floor(rnd() * 16).toString(16)).join("");
let idn = 0;
const uid = () => `${(++idn).toString(16).padStart(8, "0")}-0000-4000-8000-000000000000`;

export const now = Date.now();
const S = 1000;
const M = 60 * S;
const H = 60 * M;
const D = 24 * H;
export const iso = (t: number) => new Date(t).toISOString();

export const ORG = uid();
export const user = {
	id: uid(),
	email: "maya@example.dev",
	name: "Maya Lind",
	role: "owner" as const,
	org_id: ORG,
	created_at: iso(now - 300 * D),
};
const PEOPLE = ["maya", "jonas", "priya", "teo", "renovate[bot]", "amara", "sofia"] as const;

type Spec = {
	key: string;
	name: string;
	secs: number;
	needs?: string[];
	steps: string[];
	on?: string[];
};
const CI: Spec[] = [
	{ key: "lint", name: "Lint", secs: 48, steps: ["Checkout", "Install", "Lint"] },
	{ key: "types", name: "Typecheck", secs: 62, steps: ["Checkout", "Install", "Typecheck"] },
	{ key: "unit", name: "Unit tests", secs: 134, steps: ["Checkout", "Install", "Run unit tests"] },
	{
		key: "build",
		name: "Build",
		secs: 171,
		needs: ["lint"],
		steps: ["Checkout", "Install", "Compile", "Upload bundle"],
	},
	{
		key: "e2e",
		name: "Browser tests",
		secs: 226,
		needs: ["build"],
		steps: ["Checkout", "Start services", "Run browser tests"],
	},
];
const GO: Spec[] = [
	{ key: "vet", name: "Vet", secs: 41, steps: ["Checkout", "Go vet"] },
	{ key: "unit", name: "Go tests", secs: 188, steps: ["Checkout", "Start Postgres", "Go test"] },
	{
		key: "build",
		name: "Build binaries",
		secs: 96,
		needs: ["vet"],
		steps: ["Checkout", "Compile", "Upload binaries"],
	},
	{
		key: "image",
		name: "Push image",
		secs: 74,
		needs: ["unit", "build"],
		steps: ["Checkout", "Build image", "Push image"],
	},
];
const DOCS: Spec[] = [
	{ key: "links", name: "Check links", secs: 33, steps: ["Checkout", "Check links"] },
	{ key: "build", name: "Build site", secs: 58, steps: ["Checkout", "Install", "Build site"] },
	{
		key: "publish",
		name: "Publish",
		secs: 22,
		needs: ["build"],
		steps: ["Download site", "Publish"],
	},
];
const RELEASE: Spec[] = [
	{ key: "build", name: "Build release", secs: 210, steps: ["Checkout", "Compile", "Sign"] },
	{
		key: "deploy",
		name: "Deploy production",
		secs: 64,
		needs: ["build"],
		steps: ["Download build", "Deploy", "Smoke check"],
	},
];
const NIGHTLY: Spec[] = [
	{ key: "fuzz", name: "Fuzz tests", secs: 540, steps: ["Checkout", "Fuzz"] },
	{ key: "scan", name: "Security scan", secs: 120, steps: ["Checkout", "Scan"] },
];

const DEFS: {
	slug: string;
	name: string;
	repo: string;
	flows: [string, Spec[]][];
	n: number;
	fail: number;
}[] = [
	{
		slug: "payments-api",
		name: "Payments API",
		repo: "acme/payments-api",
		flows: [
			["CI", GO],
			["Release", RELEASE],
		],
		n: 44,
		fail: 0.1,
	},
	{
		slug: "web-console",
		name: "Web Console",
		repo: "acme/web-console",
		flows: [
			["CI", CI],
			["Release", RELEASE],
		],
		n: 48,
		fail: 0.16,
	},
	{
		slug: "design-system",
		name: "Design System",
		repo: "acme/design-system",
		flows: [["CI", CI]],
		n: 30,
		fail: 0.05,
	},
	{
		slug: "customer-docs",
		name: "Customer Docs",
		repo: "acme/customer-docs",
		flows: [["Site", DOCS]],
		n: 27,
		fail: 0.04,
	},
	{
		slug: "auth-service",
		name: "Auth Service",
		repo: "acme/auth-service",
		flows: [
			["CI", GO],
			["Nightly", NIGHTLY],
		],
		n: 34,
		fail: 0.2,
	},
	{
		slug: "event-pipeline",
		name: "Event Pipeline",
		repo: "acme/event-pipeline",
		flows: [["CI", GO]],
		n: 20,
		fail: 0.06,
	},
	{
		slug: "mobile-app",
		name: "Mobile App",
		repo: "acme/mobile-app",
		flows: [["CI", CI]],
		n: 16,
		fail: 0.12,
	},
];
const MESSAGES = [
	"Stream upload progress to the client",
	"Fix race in session refresh",
	"Bump pgx to 5.9.1",
	"Add keyboard navigation to the data grid",
	"Cache compiled templates between requests",
	"Correct the install steps for Fedora",
	"Drop support for the v1 export format",
	"Return 404 for sessions outside the caller's org",
	"Retry webhook delivery after a timeout",
	"Reduce bundle size of the report view",
	"Document the plugin interface",
	"Handle empty search results",
	"Pin the browser version used in tests",
	"Split the importer into its own package",
	"Speed up cold start by loading locales lazily",
	"Escape file names in archive listings",
] as const;

export const projects: Project[] = DEFS.map((d) => ({
	id: uid(),
	org_id: ORG,
	slug: d.slug,
	name: d.name,
	provider: "github",
	repo_full_name: d.repo,
	repo_url: `https://github.com/${d.repo}`,
	default_branch: "main",
	local_path: "",
	created_at: iso(now - 200 * D),
	updated_at: iso(now - 2 * H),
}));
const RUNNER_DEFS = [
	{
		name: "linux-01",
		os: "linux",
		arch: "amd64",
		cpus: 16,
		mem: 64,
		conc: 4,
		city: "Prague",
		cc: "CZ",
		lat: 50.08,
		lng: 14.43,
		labels: ["linux", "docker"],
		ex: "docker",
	},
	{
		name: "linux-02",
		os: "linux",
		arch: "amd64",
		cpus: 16,
		mem: 64,
		conc: 4,
		city: "Prague",
		cc: "CZ",
		lat: 50.08,
		lng: 14.43,
		labels: ["linux", "docker"],
		ex: "docker",
	},
	{
		name: "linux-arm-01",
		os: "linux",
		arch: "arm64",
		cpus: 4,
		mem: 24,
		conc: 2,
		city: "Frankfurt",
		cc: "DE",
		lat: 50.11,
		lng: 8.68,
		labels: ["linux", "arm64"],
		ex: "docker",
	},
	{
		name: "mac-01",
		os: "darwin",
		arch: "arm64",
		cpus: 10,
		mem: 32,
		conc: 2,
		city: "Lisbon",
		cc: "PT",
		lat: 38.72,
		lng: -9.14,
		labels: ["macos", "xcode"],
		ex: "host",
	},
	{
		name: "win-01",
		os: "windows",
		arch: "amd64",
		cpus: 12,
		mem: 32,
		conc: 1,
		city: "Toronto",
		cc: "CA",
		lat: 43.65,
		lng: -79.38,
		labels: ["windows"],
		ex: "host",
	},
] as const;
const runnerIds = RUNNER_DEFS.map(() => uid());

export const workflows: Workflow[] = [];
export const runs: Run[] = [];
export const jobsByRun: Record<string, Job[]> = {};

function step(
	jobId: string,
	n: number,
	name: string,
	from: number | null,
	to: number | null,
	status: string,
	conclusion: string,
): Step {
	return {
		id: uid(),
		job_id: jobId,
		number: n,
		key: `s${n}`,
		name,
		status,
		conclusion,
		exit_code: conclusion === "failure" ? 1 : conclusion === "success" ? 0 : null,
		started_at: from ? iso(from) : null,
		completed_at: to ? iso(to) : null,
		spec: { number: n, name, run: name === "Checkout" ? undefined : "just ci" },
		log_bytes: from ? 1800 : 0,
		has_summary: false,
		annotations: [],
	};
}

// When each job of a live run starts and ends, so tick() can move it along.
const plan = new Map<string, { start: number; end: number }>();
type Mode = "done" | "live" | "queued" | "approval" | "cancelled";
function addRun(
	p: Project,
	wf: Workflow,
	specs: Spec[],
	num: number,
	at: number,
	mode: Mode,
	failKey: string | null,
	msg: string,
	branch: string,
	event = "push",
) {
	const id = uid();
	const jobs: Job[] = [];
	const endOf = new Map<string, number>();
	const broken = new Set<string>();
	for (const s of specs) {
		const deps = s.needs ?? [];
		const ready = Math.max(at + 4 * S, ...deps.map((d) => endOf.get(d) ?? 0));
		const secs = s.secs * (0.75 + rnd() * 0.6);
		const start = ready + rnd() * 9 * S;
		const end = start + secs * S;
		endOf.set(s.key, end);
		plan.set(`${id}/${s.key}`, { start, end });
		let status = "completed";
		let conclusion = "success";
		if (deps.some((d) => broken.has(d))) {
			broken.add(s.key);
			status = conclusion = "skipped";
		} else if (mode === "queued") {
			status = deps.length ? "waiting" : "queued";
			conclusion = "";
		} else if (mode === "live" && start > now) {
			status = deps.length ? "waiting" : "queued";
			conclusion = "";
		} else if (mode === "live" && end > now) {
			status = "in_progress";
			conclusion = "";
		} else if (mode === "approval" && s.key === "deploy") {
			status = "waiting_approval";
			conclusion = "";
		} else if (mode === "cancelled" && deps.length) {
			status = conclusion = "cancelled";
		} else if (s.key === failKey) {
			broken.add(s.key);
			conclusion = "failure";
		}
		const started = status === "completed" || status === "in_progress";
		const finished = status === "completed";
		const ri = Math.floor(rnd() * 3);
		const jobId = uid();
		const slice = (end - start) / s.steps.length;
		jobs.push({
			id: jobId,
			run_id: id,
			job_key: s.key,
			key: s.key,
			name: s.name,
			status,
			conclusion,
			needs: deps,
			runs_on: ["self-hosted", "linux"],
			image: "node:24-bookworm",
			matrix: null,
			env: null,
			if_condition: "",
			timeout_seconds: 3600,
			continue_on_error: false,
			fail_fast: true,
			priority: 0,
			attempt: 1,
			runner_id: started ? runnerIds[ri]! : null,
			runner_name: started ? RUNNER_DEFS[ri]!.name : "",
			runner_version: started ? "v1.0.0" : "",
			queued_at: iso(ready),
			started_at: started ? iso(start) : null,
			completed_at: finished ? iso(end) : null,
			lease_expires_at: null,
			error: "",
			outputs: null,
			outputs_spec: {},
			inputs: {},
			services: [],
			permissions: {},
			environment: s.key === "deploy" ? "production" : "",
			environment_url: "",
			metrics: started
				? { cpu_pct_peak: 60 + rnd() * 35, mem_bytes_peak: 1.4e9 + rnd() * 2e9, egress_bytes: 4e7 }
				: null,
			classification: conclusion === "failure" ? "script_failure" : "",
			steps: s.steps.map((nm, i) => {
				const a = start + slice * i;
				const b = a + slice;
				const last = i === s.steps.length - 1;
				if (!started)
					return step(
						jobId,
						i + 1,
						nm,
						null,
						null,
						status === "skipped" ? "skipped" : "queued",
						status === "skipped" ? "skipped" : "",
					);
				if (finished || b < now)
					return step(
						jobId,
						i + 1,
						nm,
						a,
						b,
						"completed",
						last && conclusion === "failure" ? "failure" : "success",
					);
				if (a < now) return step(jobId, i + 1, nm, a, null, "in_progress", "");
				return step(jobId, i + 1, nm, null, null, "queued", "");
			}),
		});
	}
	const failed = jobs.some((j) => j.conclusion === "failure");
	for (const j of jobs) {
		if (!j.started_at && (j.status === "queued" || j.status === "waiting")) {
			j.queue_reason =
				p.slug === "mobile-app"
					? `no online machine matches runs-on labels (${j.runs_on.join(", ")})`
					: j.key === "deploy"
						? "waiting for environment approval"
						: "every matching machine is busy with other jobs";
		}
	}
	const lastEnd = Math.max(
		...jobs.map((j) => (j.completed_at ? Date.parse(j.completed_at) : at + 5 * S)),
	);
	const status =
		mode === "live"
			? "in_progress"
			: mode === "queued"
				? "queued"
				: mode === "approval"
					? "awaiting_approval"
					: mode === "cancelled"
						? "cancelled"
						: "completed";
	const run: Run = {
		id,
		project_id: p.id,
		workflow_id: wf.id,
		workflow_version_id: wf.id,
		run_number: num,
		event,
		ref: `refs/heads/${branch}`,
		sha: hex(40),
		commit_message: msg,
		actor: pick(PEOPLE),
		status,
		conclusion:
			mode === "done" ? (failed ? "failure" : "success") : mode === "cancelled" ? "cancelled" : "",
		trust_level: event === "pull_request" ? "pull_request" : "trusted",
		concurrency_group: "",
		started_at: mode === "queued" ? null : iso(at + 4 * S),
		completed_at: mode === "done" || mode === "cancelled" ? iso(lastEnd) : null,
		created_at: iso(at),
		classification: failed ? "script_failure" : "",
		workflow_name: wf.name,
		workflow_path: wf.path,
		project_slug: p.slug,
		project_name: p.name,
	};
	runs.push(run);
	jobsByRun[id] = jobs;
	return run;
}

DEFS.forEach((d, pi) => {
	const p = projects[pi]!;
	const flows = d.flows.map(([name, specs]) => {
		const wf: Workflow = {
			id: uid(),
			project_id: p.id,
			path: `.github/workflows/${name.toLowerCase()}.yml`,
			name,
			created_at: p.created_at,
			updated_at: iso(now - 3 * D),
			disabled: false,
			diagnostics: [],
		};
		workflows.push(wf);
		return { wf, specs, num: 60 + Math.floor(rnd() * 300) };
	});
	for (let i = 0; i < d.n; i++) {
		const back = d.n - i;
		const at = now - (back / d.n) ** 1.7 * 13 * D - 14 * M - rnd() * 40 * M;
		const f = i % 7 === 5 && flows[1] ? flows[1] : flows[0]!;
		const pr = rnd() < 0.45;
		const failKey = rnd() < d.fail ? pick(f.specs).key : null;
		const mode: Mode = rnd() < 0.03 ? "cancelled" : "done";
		addRun(
			p,
			f.wf,
			f.specs,
			++f.num,
			at,
			mode,
			i > d.n - 4 ? null : failKey,
			pick(MESSAGES),
			pr ? pick(["feat/data-grid", "fix/session", "deps/pgx", "teo/search"]) : "main",
			pr ? "pull_request" : f.wf.name === "Nightly" ? "schedule" : "push",
		);
	}
	const [a, b] = flows;
	if (d.slug === "web-console") {
		addRun(
			p,
			b!.wf,
			b!.specs,
			++b!.num,
			now - 13 * M,
			"approval",
			null,
			"Release 4.2.0",
			"main",
			"release",
		);
		addRun(
			p,
			a!.wf,
			a!.specs,
			++a!.num,
			now - 262 * S,
			"live",
			null,
			"Add keyboard navigation to the data grid",
			"feat/data-grid",
			"pull_request",
		);
	}
	if (d.slug === "payments-api")
		addRun(
			p,
			a!.wf,
			a!.specs,
			++a!.num,
			now - 124 * S,
			"live",
			null,
			"Stream upload progress to the client",
			"main",
		);
	if (d.slug === "design-system")
		addRun(
			p,
			a!.wf,
			a!.specs,
			++a!.num,
			now - 58 * S,
			"live",
			null,
			"Reduce bundle size of the report view",
			"main",
		);
	if (d.slug === "mobile-app")
		addRun(
			p,
			a!.wf,
			a!.specs,
			++a!.num,
			now - 71 * S,
			"queued",
			null,
			"Pin the browser version used in tests",
			"main",
		);
	if (d.slug === "auth-service")
		addRun(
			p,
			a!.wf,
			a!.specs,
			++a!.num,
			now - 26 * M,
			"done",
			"unit",
			"Return 404 for sessions outside the caller's org",
			"main",
		);
});
// A working morning: enough recent traffic for the timeline to be worth reading.
for (let i = 0; i < 46; i++) {
	const d = DEFS[Math.floor(rnd() * DEFS.length)]!;
	const p = projects.find((x) => x.slug === d.slug)!;
	const wf = workflows.find((w) => w.project_id === p.id)!;
	const num = Math.max(...runs.filter((r) => r.workflow_id === wf.id).map((r) => r.run_number));
	const branch = rnd() < 0.6 ? pick(["feat/data-grid", "fix/session", "deps/pgx"]) : "main";
	addRun(
		p,
		wf,
		d.flows[0]![1],
		num + 1,
		now - (9 + rnd() * 170) * M,
		"done",
		branch !== "main" && rnd() < 0.16 ? pick(d.flows[0]![1]).key : null,
		pick(MESSAGES),
		branch,
		branch === "main" ? "push" : "pull_request",
	);
}
runs.sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));

// The broken auth-service run carries a real-looking diagnosis.
export const failing = runs.find(
	(r) => r.project_slug === "auth-service" && r.conclusion === "failure" && r.ref.endsWith("main"),
)!;
const failJob = jobsByRun[failing.id]!.find((j) => j.conclusion === "failure")!;
const failStep = failJob.steps!.at(-1)!;
failStep.annotations = [
	{
		level: "error",
		message: "TestForeignSession: got status 200, want 404",
		file: "internal/sessions/handler_test.go",
		line: 88,
	},
	{ level: "warning", message: "Go cache restored from an older key", file: "", line: 0 },
];
failStep.diagnosis = {
	kind: "script_failure",
	summary: "TestForeignSession got status 200, want 404",
	suggestion:
		"Filter the session lookup by org before returning it. The handler loads the session by ID only.",
	agent_prompt: "Fix TestForeignSession in internal/sessions.",
	fixable: false,
};

/** Moves live runs forward to the present: jobs start, steps pass, runs finish. */
export function tick() {
	const t = Date.now();
	for (const run of runs) {
		if (run.status !== "in_progress") continue;
		const jobs = jobsByRun[run.id]!;
		for (const j of jobs) {
			const p = plan.get(`${run.id}/${j.key}`);
			if (!p || j.status === "completed" || j.status === "waiting_approval") continue;
			if (j.status !== "in_progress") {
				const ready = j.needs.every((n) => jobs.find((x) => x.key === n)?.conclusion === "success");
				if (!ready || t < p.start) continue;
				j.status = "in_progress";
				j.started_at = iso(p.start);
				const free = runners
					.slice(0, 3)
					.sort((a, b) => a.active_jobs / a.concurrency - b.active_jobs / b.concurrency)[0]!;
				j.runner_id = free.id;
				j.runner_name = free.name;
			}
			const steps = j.steps!;
			const slice = (p.end - p.start) / steps.length;
			steps.forEach((s, i) => {
				const a = p.start + slice * i;
				if (t < a) return;
				s.started_at = iso(a);
				s.log_bytes = 1800;
				const over = t >= a + slice;
				s.status = over ? "completed" : "in_progress";
				s.conclusion = over ? "success" : "";
				s.exit_code = over ? 0 : null;
				s.completed_at = over ? iso(a + slice) : null;
			});
			if (t >= p.end) {
				j.status = "completed";
				j.conclusion = "success";
				j.completed_at = iso(p.end);
			}
		}
		if (jobs.every((j) => j.status === "completed")) {
			run.status = "completed";
			run.conclusion = "success";
			run.completed_at = iso(Math.max(...jobs.map((j) => Date.parse(j.completed_at!))));
			const sum = summaries[run.project_slug]!;
			sum.active_runs = Math.max(0, sum.active_runs - 1);
			sum.success_runs++;
			if (run.ref.endsWith("/main")) sum.main_run = run;
		}
	}
	for (const r of runners) {
		const mine = runs
			.filter((x) => x.status === "in_progress")
			.flatMap((x) =>
				jobsByRun[x.id]!.filter((j) => j.status === "in_progress" && j.runner_id === r.id).map(
					(j) => ({ x, j }),
				),
			);
		r.active_jobs = mine.length;
		r.active_job_list = mine.map(({ x, j }) => activeJob(x, j));
		if (r.status === "online") r.last_heartbeat_at = iso(t);
	}
}

/** Puts jobs back to work from now on. */
export function restart(run: Run, which: (j: Job) => boolean) {
	const t = Date.now();
	const ends = new Map<string, number>();
	for (const j of jobsByRun[run.id]!) {
		if (!which(j)) continue;
		const from = Math.max(t + 1500, ...j.needs.map((n) => ends.get(n) ?? 0));
		const end = from + (18 + rnd() * 20) * S;
		ends.set(j.key, end);
		plan.set(`${run.id}/${j.key}`, { start: from, end });
		Object.assign(j, {
			status: j.needs.some((n) => ends.has(n)) ? "waiting" : "queued",
			conclusion: "",
			classification: "",
			started_at: null,
			completed_at: null,
			runner_name: "",
			runner_id: null,
			queued_at: iso(t),
			attempt: j.attempt + 1,
		});
		for (const s of j.steps!) {
			Object.assign(s, { status: "queued", conclusion: "", started_at: null, completed_at: null });
			delete s.diagnosis;
			s.annotations = [];
		}
	}
	run.status = "in_progress";
	run.conclusion = "";
	run.started_at = iso(t);
	run.completed_at = null;
	summaries[run.project_slug]!.active_runs++;
}

/** A fresh run of a project's main workflow. */
export function startRun(slug: string): Run {
	const d = DEFS.find((x) => x.slug === slug) ?? DEFS[0]!;
	const p = projects.find((x) => x.slug === d.slug)!;
	const wf = workflows.find((w) => w.project_id === p.id)!;
	const num = Math.max(...runs.filter((r) => r.workflow_id === wf.id).map((r) => r.run_number));
	const specs = d.flows[0]![1].map((s) => ({ ...s, secs: s.secs / 5 }));
	const run = addRun(p, wf, specs, num + 1, Date.now(), "live", null, pick(MESSAGES), "main");
	runs.pop();
	runs.unshift(run);
	const sum = summaries[d.slug]!;
	sum.active_runs++;
	sum.total_runs++;
	sum.recent_runs = [run, ...sum.recent_runs].slice(0, 10);
	return run;
}

export const LOG_FAIL = `##[group]Start Postgres
postgres:16-alpine is healthy
##[endgroup]
##[group]go test -race ./...
ok  	auth-service/internal/auth	1.204s
ok  	auth-service/internal/queue	3.871s
=== RUN   TestForeignSession
    handler_test.go:88: got status 200, want 404
--- FAIL: TestForeignSession (0.04s)
=== RUN   TestSessionListing
--- PASS: TestSessionListing (0.02s)
FAIL
FAIL	auth-service/internal/sessions	0.612s
ok  	auth-service/internal/webhook	0.944s
##[endgroup]
##[warning]Go cache restored from an older key
##[error]Process completed with exit code 1.
`;
export const LOG_OK = `##[group]just ci
$ pnpm install --frozen-lockfile
Lockfile is up to date
$ pnpm test
 ✓ src/grid.test.ts (24 tests) 311ms
 ✓ src/session.test.ts (11 tests) 120ms
 ✓ src/export.test.ts (8 tests) 96ms
Test Files  3 passed (3)
     Tests  43 passed (43)
##[endgroup]
Done in 41.2s
`;

const live = runs.flatMap((r) =>
	jobsByRun[r.id]!.filter((j) => j.status === "in_progress").map((j) => ({ r, j })),
);
live.forEach(({ j }, i) => {
	const ri = [0, 1, 0, 2, 1][i % 5]!;
	j.runner_id = runnerIds[ri]!;
	j.runner_name = RUNNER_DEFS[ri]!.name;
});
const activeJob = (r: Run, j: Job) => ({
	id: j.id,
	run_id: r.id,
	job_key: j.job_key,
	key: j.key,
	name: j.name,
	project_slug: r.project_slug,
	workflow_name: r.workflow_name,
	started_at: j.started_at,
	queued_at: j.queued_at,
	status: j.status,
	environment: j.environment,
});
export const runners: Runner[] = RUNNER_DEFS.map((d, i) => {
	const mine = live.filter(({ j }) => j.runner_id === runnerIds[i]);
	const off = d.name === "win-01";
	return {
		id: runnerIds[i]!,
		org_id: ORG,
		name: d.name,
		hostname: `${d.name}.local`,
		os: d.os,
		arch: d.arch,
		cpus: d.cpus,
		memory_bytes: d.mem * 1024 ** 3,
		disk_bytes: 500 * 1024 ** 3,
		labels: [...d.labels],
		version: "v1.0.0",
		status: off ? "offline" : "online",
		draining: false,
		auto_update: true,
		wake_on_demand: false,
		claims_paused: "",
		concurrency: d.conc,
		ephemeral: false,
		last_heartbeat_at: iso(off ? now - 3 * H : now - 4 * S),
		cpu_percent: off ? null : [64, 38, 71, 6][i]!,
		mem_used_bytes: off ? null : d.mem * 1024 ** 3 * [0.58, 0.41, 0.66, 0.22][i]!,
		disk_free_bytes: off ? null : 210 * 1024 ** 3,
		metrics_at: iso(now - 4 * S),
		geo_lat: d.lat,
		geo_lng: d.lng,
		geo_city: d.city,
		geo_country: d.cc,
		geo_source: "manual",
		geo_ip: "",
		geo_updated_at: iso(now - D),
		executor: d.ex,
		missing_tools: [],
		icon: "",
		env: {},
		disk_alerted: false,
		created_at: iso(now - 90 * D),
		active_jobs: mine.length,
		active_job_list: mine.map(({ r, j }) => activeJob(r, j)),
		egress_24h_bytes: 3.2e9,
		update_state: "",
		update_target_version: "",
		update_started_at: null,
		update_error: "",
	};
});

export const queuedJobs = (): QueuedJob[] =>
	runs.flatMap((r) =>
		jobsByRun[r.id]!.filter((j) => j.status === "queued").map((j) => ({
			id: j.id,
			run_id: r.id,
			run_number: r.run_number,
			project_slug: r.project_slug,
			job_key: j.job_key,
			name: j.name,
			status: j.status,
			needs: j.needs,
			runs_on: r.project_slug === "mobile-app" ? ["self-hosted", "macos"] : j.runs_on,
			priority: 0,
			queued_at: j.queued_at,
			queue_reason:
				j.queue_reason ??
				(r.project_slug === "mobile-app"
					? "no online machine matches runs-on labels (self-hosted, macos)"
					: "every matching machine is busy with other jobs"),
		})),
	);

export const summaries: Record<string, ProjectSummary> = Object.fromEntries(
	projects.map((p) => {
		const rs = runs.filter((r) => r.project_id === p.id);
		const main = rs.find((r) => r.ref.endsWith("/main") && r.status === "completed") ?? null;
		return [
			p.slug,
			{
				total_runs: rs.length,
				completed_runs: rs.filter((r) => r.completed_at).length,
				success_runs: rs.filter((r) => r.conclusion === "success").length,
				failed_runs: rs.filter((r) => r.conclusion === "failure").length,
				active_runs: rs.filter((r) => r.status === "in_progress" || r.status === "queued").length,
				workflow_count: workflows.filter((w) => w.project_id === p.id).length,
				recent_runs: rs.slice(0, 10),
				main_run: main,
				main_jobs: main ? jobsByRun[main.id]! : [],
			},
		];
	}),
);

const web = projects[1]!;
const environment = (p: Project, name: string, prot: boolean): Environment => ({
	id: uid(),
	project_id: p.id,
	name,
	protected: prot,
	required_approvals: prot ? 1 : 0,
	reviewers: [],
	reviewer_emails: prot ? ["maya@example.dev"] : [],
	wait_minutes: 0,
	branch_policy: prot ? "selected" : "all",
	branch_patterns: prot ? ["main"] : [],
	created_at: iso(now - 60 * D),
});
export const environments = [
	environment(web, "production", true),
	environment(web, "staging", false),
];
const releases = runs.filter((r) => r.project_id === web.id && r.workflow_name === "Release");
const deployIds = new Map(releases.map((r) => [r.id, [uid(), uid()]]));
/** Read from the jobs each time, so an approval in the demo moves the deployment on. */
export const deployments = (): Deployment[] =>
	releases.flatMap((r) => {
		const j = jobsByRun[r.id]!.find((x) => x.key === "deploy")!;
		const row = (staging: boolean): Deployment => {
			const env = environments[staging ? 1 : 0]!;
			const status = staging
				? "success"
				: j.status === "completed"
					? j.conclusion === "success"
						? "success"
						: "failure"
					: j.status === "in_progress"
						? "in_progress"
						: "queued";
			return {
				id: deployIds.get(r.id)![staging ? 1 : 0]!,
				project_id: web.id,
				environment_id: env.id,
				environment_name: env.name,
				run_id: r.id,
				job_id: j.id,
				ref: r.ref,
				sha: r.sha,
				status,
				url: "https://console.example.dev",
				approvals: [],
				required_approvals: j.status === "waiting_approval" ? env.required_approvals : 0,
				reviewer_emails: env.reviewer_emails,
				wait_until: null,
				run_number: r.run_number,
				project_slug: r.project_slug,
				job_name: j.name,
				created_at: r.created_at,
				completed_at: staging ? r.created_at : j.completed_at,
				promoted_from_env: staging ? "" : "staging",
				health_status: status === "success" ? "healthy" : "",
			};
		};
		return [row(false), row(true)];
	});
export const artifacts: Artifact[] = runs
	.filter((r) => r.conclusion === "success")
	.slice(0, 24)
	.map((r, i) => ({
		id: uid(),
		run_id: r.id,
		job_id: null,
		name: ["web-bundle", "binaries-linux-amd64", "coverage", "site"][i % 4]!,
		size_bytes: Math.round(2e6 + rnd() * 9e7),
		sha256: hex(64),
		created_at: r.completed_at!,
		expires_at: iso(now + 20 * D),
		run_number: r.run_number,
		project_slug: r.project_slug,
	}));
export { D, H, M, S, hex, rnd, uid };
