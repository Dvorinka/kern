import type { Job, QueuedJob, Run, Runner } from "./types";

export type FanKind = "check" | "test" | "build" | "ship";
export type FanState = "live" | "queued" | "approval" | "done" | "failed" | "cancelled";
export type FanJobState = FanState | "blocked" | "skipped";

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

export function jobFanState(job: Pick<Job, "status" | "conclusion">): FanJobState {
	if (job.status === "in_progress") return "live";
	if (job.status === "waiting_approval") return "approval";
	if (job.status === "waiting") return "blocked";
	if (job.status === "queued") return "queued";
	if (job.status === "skipped" || job.conclusion === "skipped") return "skipped";
	if (job.status === "cancelled" || job.conclusion === "cancelled") return "cancelled";
	if (job.conclusion === "failure") return "failed";
	return "done";
}

export function runFanState(run: Pick<Run, "status" | "conclusion">, jobs?: Job[]): FanState {
	if (run.status === "awaiting_approval") return "approval";
	if (jobs?.some((j) => j.status === "waiting_approval")) return "approval";
	if (run.status === "in_progress") return "live";
	if (run.status === "queued") return "queued";
	if (run.status === "cancelled" || run.conclusion === "cancelled") return "cancelled";
	if (run.conclusion === "failure") return "failed";
	return "done";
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
	const need = j.runs_on.length ? j.runs_on.join(", ") : "any machine";
	const matching = runners.filter((r) => runnerMatchesLabels(r, j.runs_on));
	if (!matching.length) {
		return `${j.name} needs [${need}]. No machine has those labels.`;
	}
	const online = matching.filter((r) => r.status === "online" && !r.draining);
	if (!online.length) {
		return matching.some((r) => r.draining || r.status === "draining")
			? `${j.name} needs [${need}]. Every matching machine has stopped taking jobs.`
			: `${j.name} needs [${need}]. Every matching machine is offline.`;
	}
	const ungated = online.filter((r) => !r.claims_paused);
	if (!ungated.length) {
		const reasons = [...new Set(online.map((r) => r.claims_paused).filter(Boolean))].join(", ");
		return `${j.name} is waiting because every matching machine is holding jobs back (${reasons}).`;
	}
	const free = ungated.some((r) => (r.active_jobs ?? 0) < Math.max(1, r.concurrency ?? 1));
	if (free) {
		return `${j.name} is about to start on ${ungated[0]!.name}.`;
	}
	if (ungated.length === 1) {
		return `${j.name} is waiting for a free slot on ${ungated[0]!.name}.`;
	}
	return `${j.name} is waiting for a free slot across ${ungated.length} busy machines.`;
}
