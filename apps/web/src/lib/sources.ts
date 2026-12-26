// The left side of the overview: one row per project, worst first.
import type { AttentionItem } from "./attention";
import { runFanState, type FanState } from "./fan-adapter";
import { refName, relTime } from "./format";
import type { Job, Project, ProjectSummary, Run } from "./types";

export interface Source {
	id: string;
	name: string;
	state: FanState | "none";
	/** The short line next to the name while the row is closed. */
	note: string;
	project?: Project;
	/** The run this row is about. */
	run?: Run;
	items: AttentionItem[];
}

const RANK: Record<Source["state"], number> = {
	failed: 0,
	approval: 1,
	live: 2,
	queued: 3,
	done: 4,
	cancelled: 5,
	none: 6,
};

const title = (r: Run) => r.commit_message?.split("\n")[0]?.trim() || r.workflow_name;

export function projectSources(
	projects: Project[],
	summaries: Record<string, ProjectSummary>,
	runs: Run[],
	jobsByRun: Map<string, Job[]>,
	items: AttentionItem[],
): Source[] {
	const runOf = (i: AttentionItem) => i.run ?? runs.find((r) => i.to.includes(r.id));
	const out: Source[] = projects.map((project) => {
		const mine = items.filter((i) => runOf(i)?.project_slug === project.slug);
		const all = runs.filter((r) => r.project_slug === project.slug);
		const recent = all.length ? all : (summaries[project.slug]?.recent_runs ?? []);
		const base = { id: project.slug, name: project.name, project, items: mine };
		const first = mine[0];
		if (first) {
			const run = runOf(first)!;
			const no = `${run.workflow_name} #${run.run_number}`;
			return first.tone === "fail"
				? {
						...base,
						state: "failed",
						run,
						note: `${no} failed ${relTime(run.completed_at ?? run.created_at)}`,
					}
				: {
						...base,
						state: "approval",
						run,
						note: first.fix ? "A fix is ready" : `${no} needs approval`,
					};
		}
		const live = recent.find((r) => runFanState(r, jobsByRun.get(r.id)) === "live");
		if (live) return { ...base, state: "live", run: live, note: title(live) };
		const queued = recent.find((r) => runFanState(r, jobsByRun.get(r.id)) === "queued");
		if (queued) return { ...base, state: "queued", run: queued, note: "Waiting for a machine" };
		const last = recent[0];
		if (!last) return { ...base, state: "none", note: "No runs yet" };
		const state = runFanState(last, jobsByRun.get(last.id));
		const when = relTime(last.completed_at ?? last.created_at);
		// main is fine, or it would be in the attention list; a branch may still be red.
		const note =
			state === "failed"
				? `${refName(last.ref)} failed ${when}, main is fine`
				: state === "cancelled"
					? `Cancelled ${when}`
					: `Passed ${when}`;
		return { ...base, state: state === "failed" ? "done" : state, run: last, note };
	});
	const claimed = new Set(out.flatMap((s) => s.items));
	for (const i of items) {
		// Runners show their own trouble on the other side of the hub.
		if (claimed.has(i) || i.to.startsWith("/runners")) continue;
		out.push({
			id: i.id,
			name: i.to === "/deliveries" ? "Webhooks" : i.title,
			state: i.tone === "fail" ? "failed" : "approval",
			note: i.title,
			items: [i],
		});
	}
	const at = (s: Source) => s.run?.created_at ?? "";
	return out.sort((a, b) => RANK[a.state] - RANK[b.state] || at(b).localeCompare(at(a)));
}

/** Median seconds each job took when it passed, by project and job name. */
export function typicalSeconds(runs: Run[], jobsByRun: Map<string, Job[]>): Map<string, number> {
	const seen = new Map<string, number[]>();
	for (const r of runs)
		for (const j of jobsByRun.get(r.id) ?? []) {
			if (j.conclusion !== "success" || !j.started_at || !j.completed_at) continue;
			const secs = (Date.parse(j.completed_at) - Date.parse(j.started_at)) / 1000;
			const key = `${r.project_slug}/${j.name}`;
			seen.set(key, [...(seen.get(key) ?? []), secs]);
		}
	const out = new Map<string, number>();
	for (const [k, v] of seen) out.set(k, [...v].sort((a, b) => a - b)[Math.floor(v.length / 2)]!);
	return out;
}
