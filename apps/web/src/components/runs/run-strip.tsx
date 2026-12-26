import type { CSSProperties } from "react";
import {
	jobElapsedSeconds,
	jobFanState,
	runFanState,
	type FanJobState,
} from "../../lib/fan-adapter";
import type { Job, Run } from "../../lib/types";

const IDLE: FanJobState[] = ["blocked", "queued", "skipped", "cancelled"];

// Widths follow the square root of job time: long jobs read longer without
// squeezing a ten second lint down to nothing.
const weight = (job: Job) => Math.sqrt(Math.max(12, jobElapsedSeconds(job) || 40));

/** One run: a segment per job, in order, coloured by how the job is doing. */
export function RunStrip({ run, jobs }: { run: Run; jobs?: Job[] }) {
	const state = runFanState(run, jobs);
	const list = (jobs ?? []).slice(0, 8);
	return (
		<span className={`runstrip ${state}`} aria-hidden="true">
			{list.length === 0 ? (
				<i className={`strip ${state}${IDLE.includes(state) ? " idle" : ""}`} />
			) : (
				list.map((j) => {
					const s = jobFanState(j);
					return (
						<i
							key={j.id}
							className={`strip ${s}${IDLE.includes(s) ? " idle" : ""}`}
							style={{ flexGrow: weight(j) } as CSSProperties}
						/>
					);
				})
			)}
		</span>
	);
}
