import type { Job, QueuedJob, Run, Runner } from "./types";

export type FanKind = "check" | "test" | "build" | "ship";
export type FanState = "live" | "queued" | "approval" | "done" | "failed" | "cancelled";
export type FanJobState = FanState | "blocked" | "skipped";

export interface PushGroup {
	id: string;
	project: string;
	projectName: string;
	title: string;
	ref: string;
	sha: string;
	actor: string;
	at: number;
	event: string;
	runs: Run[];
	jobsByRun: Map<string, Job[]>;
}

export function inferJobKind(jobKey: string, name: string): FanKind {
	const s = `${jobKey} ${name}`.toLowerCase();
	if (/(lint|fmt|format|vet|check|scan|audit|sec|hexu|trivy|gitleaks|semgrep|sast|type)/.test(s)) {
		return "check";
	}
	if (/(test|spec|e2e|unit|bench|verify|smoke|playwright|conformance|probe)/.test(s)) {
		return "test";
	}
	if (/(deploy|release|publish|ship|promote|image|docker|ghcr|push|upload|mirror)/.test(s)) {
		return "ship";
	}
	return "build";
}

export function isFanActive(s: FanState): boolean {
	return s === "live" || s === "queued";
}

// nodeState picks the status mark for a job; blocked and skipped jobs have no
// mark of their own.
export const nodeState = (s: FanJobState): FanState =>
	s === "blocked" ? "queued" : s === "skipped" ? "cancelled" : s;

export function jobFanState(job: Job): FanJobState {
	if (job.status === "in_progress") return "live";
	if (job.status === "waiting_approval") return "approval";
	if (job.status === "waiting") return "blocked";
	if (job.status === "queued") return "queued";
	if (job.status === "skipped" || job.conclusion === "skipped") return "skipped";
	if (job.status === "cancelled" || job.conclusion === "cancelled") return "cancelled";
	if (job.conclusion === "failure") return "failed";
	return "done";
}

export function runFanState(run: Run, jobs?: Job[]): FanState {
	if (run.status === "awaiting_approval") return "approval";
	if (jobs?.some((j) => j.status === "waiting_approval")) return "approval";
	if (run.status === "in_progress") return "live";
	if (run.status === "queued") return "queued";
	if (run.status === "cancelled" || run.conclusion === "cancelled") return "cancelled";
	if (run.conclusion === "failure") return "failed";
	return "done";
}

const STATE_PRIORITY: Record<FanState, number> = {
	failed: 6,
	approval: 5,
	live: 4,
	queued: 3,
	cancelled: 2,
	done: 1,
};

export function pushFanState(push: PushGroup): FanState {
	let best: FanState = "done";
	for (const r of push.runs) {
		const s = runFanState(r, push.jobsByRun.get(r.id));
		if (STATE_PRIORITY[s] > STATE_PRIORITY[best]) best = s;
	}
	return best;
}

export function groupRunsByPush(runs: Run[], jobsByRun?: Map<string, Job[]>): PushGroup[] {
	const groups = new Map<string, PushGroup>();
	const order: PushGroup[] = [];
	for (const run of runs) {
		const key = `${run.project_slug}:${run.sha || run.id}`;
		let g = groups.get(key);
		if (!g) {
			g = {
				id: key,
				project: run.project_slug,
				projectName: run.project_name || run.project_slug,
				title:
					run.commit_message?.split("\n")[0]?.trim() || `${run.workflow_name} #${run.run_number}`,
				ref: run.ref,
				sha: run.sha,
				actor: run.actor,
				at: Date.parse(run.created_at),
				event: run.event,
				runs: [],
				jobsByRun: new Map(),
			};
			groups.set(key, g);
			order.push(g);
		}
		g.runs.push(run);
		const jobs = jobsByRun?.get(run.id);
		if (jobs) g.jobsByRun.set(run.id, jobs);
		const ts = Date.parse(run.created_at);
		if (ts > g.at) g.at = ts;
	}
	return order;
}

export function runElapsedSeconds(run: Run, now = Date.now()): number {
	const start = Date.parse(run.started_at ?? run.created_at);
	const end = run.completed_at ? Date.parse(run.completed_at) : now;
	return Math.max(0, Math.round((end - start) / 1000));
}

export function jobElapsedSeconds(job: Job, now = Date.now()): number {
	if (!job.started_at) return 0;
	const start = Date.parse(job.started_at);
	const end = job.completed_at ? Date.parse(job.completed_at) : now;
	return Math.max(0, Math.round((end - start) / 1000));
}

export function fmtSecs(total: number): string {
	const s = Math.max(0, Math.round(total));
	if (s < 60) return `${s}s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m}m ${s % 60}s`;
	const h = Math.floor(m / 60);
	return `${h}h ${m % 60}m`;
}

export function runnerMatchesLabels(runner: Runner, runsOn: string[]): boolean {
	if (!runsOn.length) return true;
	const eff = new Set([...(runner.labels ?? []), "self-hosted", "kern", runner.name]);
	return runsOn.every((l) => eff.has(l));
}

export function waitingReason(queued: QueuedJob[], runners: Runner[]): string {
	const j = queued[0];
	if (!j) return "";
	const need = j.runs_on.length ? j.runs_on.join(", ") : "any runner";
	const matching = runners.filter((r) => runnerMatchesLabels(r, j.runs_on));
	if (!matching.length) {
		return `${j.name} needs [${need}]. No enrolled runner advertises those labels.`;
	}
	const online = matching.filter((r) => r.status === "online" && !r.draining);
	if (!online.length) {
		return matching.some((r) => r.draining || r.status === "draining")
			? `${j.name} needs [${need}]. Matching runners are draining.`
			: `${j.name} needs [${need}]. All matching runners are offline.`;
	}
	const ungated = online.filter((r) => !r.claims_paused);
	if (!ungated.length) {
		const reasons = [...new Set(online.map((r) => r.claims_paused).filter(Boolean))].join(", ");
		return `${j.name} is paused behind runner gates (${reasons}).`;
	}
	const free = ungated.some((r) => (r.active_jobs ?? 0) < Math.max(1, r.concurrency ?? 1));
	if (free) {
		return `${j.name} is ready for a matching slot on ${ungated[0]!.name}.`;
	}
	if (ungated.length === 1) {
		return `${j.name} is waiting for a free slot on ${ungated[0]!.name}.`;
	}
	return `${j.name} is waiting for a free slot across ${ungated.length} busy matching runners.`;
}

export function shortJobLabel(name: string): string {
	return name.replace(/\s*\([^)]*\)\s*$/, "").trim() || name;
}
