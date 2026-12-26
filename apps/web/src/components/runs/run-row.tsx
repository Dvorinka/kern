import { Link } from "react-router-dom";
import { fmtSecs, runElapsedSeconds, runFanState } from "../../lib/fan-adapter";
import { refName, relTime } from "../../lib/format";
import type { Job, Run } from "../../lib/types";
import { JobGraph, Ribbon } from "../fan/graph";
import { StateNode, STATE_WORD } from "../fan/marks";
import type { Point, Stroke } from "../fan/wires";
import { RunAction } from "./run-action";

/** main is the trunk; other branches leave it and come back. */
export function drawTrunk(at: (el: Element) => Point, box: HTMLElement): Stroke[] {
	const nodes = [...box.querySelectorAll<HTMLElement>("[data-node]")];
	const first = nodes[0];
	const last = nodes.at(-1);
	if (!first || !last) return [];
	const left = box.querySelector("[data-trunk]");
	const x = left ? at(left)[0] : at(first)[0];
	const out: Stroke[] = [
		{ key: "trunk", d: `M${x} ${at(first)[1]}V${Math.max(at(first)[1] + 1, at(last)[1])}` },
	];
	for (const n of nodes) {
		const [nx, y] = at(n);
		if (nx - x < 8) continue;
		const tone = n.dataset.node;
		out.push({
			key: n.dataset.id!,
			d: `M${x} ${y + 34}C${x} ${y + 10} ${x + 14} ${y} ${nx} ${y}`,
			tone: tone === "live" || tone === "failed" || tone === "approval" ? tone : undefined,
		});
	}
	return out;
}

/** One run on the trunk. It opens in place to show how its jobs fanned out. */
export function RunRow({
	run,
	jobs,
	search = "",
	open,
	onToggle,
	inProject = false,
}: {
	run: Run;
	jobs?: Job[];
	search?: string;
	open: boolean;
	onToggle: () => void;
	inProject?: boolean;
}) {
	const state = runFanState(run, jobs);
	const branch = refName(run.ref);
	const trunk = branch === "main" || branch === "master" || run.ref.startsWith("refs/tags/");
	const failed = jobs?.find((j) => j.conclusion === "failure");
	const title = run.commit_message?.split("\n")[0] || run.workflow_name;
	return (
		<li className={`rn${trunk ? "" : " side"}${open ? " open" : ""}`} data-run={run.id} data-wire>
			<span className="rn-node" data-node={state} data-id={run.id}>
				<StateNode state={state} size={32} />
			</span>
			<button type="button" className="rn-head" aria-expanded={open} onClick={onToggle}>
				<span>
					<b>{title}</b>
					<small>
						{inProject ? "" : `${run.project_name || run.project_slug} `}
						{run.workflow_name} #{run.run_number} on {branch} by {run.actor}
					</small>
				</span>
				{jobs && jobs.length > 0 ? <Ribbon jobs={jobs} /> : <i />}
				<span className="rn-end">
					<b className={state}>
						{state === "live" || state === "done"
							? fmtSecs(runElapsedSeconds(run))
							: state === "failed" && failed
								? `${failed.name} failed`
								: STATE_WORD[state]}
					</b>
					<small>{relTime(run.created_at)}</small>
				</span>
			</button>
			{open && (
				<div className="rn-more">
					{jobs && jobs.length > 0 && (
						<JobGraph
							jobs={jobs}
							to={(j) => `/runs/${run.id}?job=${encodeURIComponent(j.job_key)}`}
						/>
					)}
					<div className="acts">
						<Link className="btn solid" to={{ pathname: `/runs/${run.id}`, search }}>
							Open run
						</Link>
						<RunAction run={run} />
					</div>
				</div>
			)}
		</li>
	);
}
