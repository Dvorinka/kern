// What a person has to act on: what is broken, then what is waiting for a yes.
import { runFanState } from "./fan-adapter";
import { refName, relTime } from "./format";
import type { Job, Notification, Run, Runner } from "./types";

export interface AttentionItem {
	id: string;
	tone: "fail" | "hold" | "off";
	title: string;
	why: string;
	to: string;
	/** Set when the item is a run that can be shown on the timeline. */
	run?: Run;
	approve?: "run";
	fix?: Notification;
}

export function attentionItems(
	runs: Run[],
	jobsByRun: Map<string, Job[]>,
	runners: Runner[],
	notifications: Notification[],
	webhooks?: { failed_24h: number; last_error?: string },
): AttentionItem[] {
	const out: AttentionItem[] = [];
	// The newest finished run of each default-branch workflow decides.
	const seen = new Set<string>();
	for (const r of runs) {
		const branch = refName(r.ref);
		if (branch !== "main" && branch !== "master") continue;
		const key = `${r.project_slug}/${r.workflow_name}`;
		if (seen.has(key)) continue;
		const st = runFanState(r, jobsByRun.get(r.id));
		if (st === "live" || st === "queued" || st === "cancelled") continue;
		seen.add(key);
		if (st !== "failed") continue;
		const failed = jobsByRun.get(r.id)?.find((j) => j.conclusion === "failure");
		out.push({
			id: `fail-${r.id}`,
			tone: "fail",
			title: `${r.project_slug} is failing on ${branch}`,
			why: `${failed ? `${failed.name} in ` : ""}${r.workflow_name} #${r.run_number}, ${relTime(r.completed_at ?? r.created_at)}`,
			to: `/runs/${r.id}`,
			run: r,
		});
	}
	for (const r of runs) {
		if (r.status !== "awaiting_approval") continue;
		out.push({
			id: `appr-${r.id}`,
			tone: "hold",
			title: `Approve ${r.project_slug}?`,
			why: `${r.workflow_name} #${r.run_number} on ${refName(r.ref)}, ${relTime(r.created_at)}`,
			to: `/runs/${r.id}`,
			run: r,
			approve: "run",
		});
	}
	for (const n of notifications) {
		if (n.kind === "remediation" && n.job_id) {
			out.push({
				id: n.id,
				tone: "hold",
				title: n.title,
				why: `${n.sub || "Suggested fix ready"}, ${relTime(n.created_at)}`,
				to: n.href,
				fix: n,
			});
		} else if (n.kind === "webhook_failed") {
			out.push({
				id: n.id,
				tone: "fail",
				title: n.title,
				why: `${n.sub || "Inbound delivery failed"}, ${relTime(n.created_at)}`,
				to: "/deliveries",
			});
		}
	}
	const offline = runners.filter((r) => r.status === "offline");
	if (offline.length > 2) {
		out.push({
			id: "off-many",
			tone: "off",
			title: `${offline.length} machines are offline`,
			why: offline.map((r) => r.name).join(", "),
			to: "/runners",
		});
	}
	for (const r of runners) {
		if (r.status === "offline") {
			if (offline.length > 2) continue;
			out.push({
				id: `off-${r.id}`,
				tone: "off",
				title: `${r.name} is offline`,
				why: `Last seen ${relTime(r.last_heartbeat_at)}`,
				to: `/runners?runner=${r.id}`,
			});
		} else if (r.claims_paused) {
			out.push({
				id: `gate-${r.id}`,
				tone: "hold",
				title: `${r.name} stopped taking jobs`,
				why: r.claims_paused,
				to: `/runners?runner=${r.id}`,
			});
		}
	}
	const failed = webhooks?.failed_24h ?? 0;
	if (failed > 0 && !out.some((x) => x.to === "/deliveries")) {
		out.push({
			id: "wh-fail",
			tone: "fail",
			title: `${failed} ${failed === 1 ? "webhook" : "webhooks"} failed today`,
			why: webhooks?.last_error || "Open the delivery for details",
			to: "/deliveries",
		});
	}
	return out;
}
