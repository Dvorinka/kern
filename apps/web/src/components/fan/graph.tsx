import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import {
	fmtSecs,
	jobElapsedSeconds,
	jobFanState,
	nodeState,
	type FanJobState,
} from "../../lib/fan-adapter";
import { stages } from "../../lib/stages";
import type { Job } from "../../lib/types";
import { StateNode } from "./marks";
import { useWires, Wires, type Stroke, type Tone } from "./wires";

const TONE: Partial<Record<FanJobState, Tone>> = {
	live: "live",
	failed: "failed",
	approval: "approval",
};

export const jobNote = (j: Job, state: FanJobState): string => {
	if (state === "skipped") return "Skipped";
	if (state === "blocked") return "Waits for other jobs";
	if (state === "queued") return j.queue_reason || "Waiting for a machine";
	if (state === "approval") return j.environment ? `Approve ${j.environment}` : "Needs approval";
	const time = j.started_at ? fmtSecs(jobElapsedSeconds(j)) : "";
	return [time, j.runner_name && `on ${j.runner_name}`].filter(Boolean).join(" ");
};

/** The run as it fanned out: jobs in the order they depended on each other. */
export function JobGraph({
	jobs,
	selected,
	onPick,
	to,
	hub,
}: {
	jobs: Job[];
	selected?: string;
	onPick?: (job: Job) => void;
	/** Used instead of onPick when the graph sits in a list. */
	to?: (job: Job) => string;
	hub?: ReactNode;
}) {
	const columns = stages(jobs);
	const tallest = Math.max(1, ...columns.map((c) => c.length));
	const column = new Map(columns.flatMap((c, i) => c.map((j) => [j.id, i] as const)));
	const [ref, strokes] = useWires<HTMLDivElement>((at, box) => {
		const pill = (id: string) => box.querySelector(`[data-wire="${id}"]`);
		const out: Stroke[] = [];
		const from = box.querySelector("[data-wire=hub]");
		for (const j of jobs) {
			const el = pill(j.id);
			if (!el) continue;
			const [cx, cy, half] = at(el);
			const x = cx - half + 20;
			const state = jobFanState(j);
			const needs = jobs.filter((o) => j.needs?.includes(o.job_key));
			const link = (key: string, ax: number, ay: number, broken: boolean, far = false) => {
				// A wire that skips a column stays level until it is past it.
				const turn = far ? Math.max(ax, x - 110) : ax;
				const bend = Math.max(24, (x - turn) * 0.5);
				out.push({
					key,
					d: `M${ax} ${ay}H${turn}C${turn + bend} ${ay} ${x - bend} ${cy} ${x} ${cy}`,
					tone: broken ? "failed" : TONE[state],
					part: broken ? 0.42 : state === "approval" ? 0.5 : undefined,
					moving: !broken && state === "live",
				});
			};
			if (needs.length === 0 && from) {
				const [hx, hy] = at(from);
				link(`hub-${j.id}`, hx, hy, false);
			}
			for (const n of needs) {
				const e = pill(n.id);
				if (!e) continue;
				const [nx, ny, nr] = at(e);
				const far = column.get(j.id)! - column.get(n.id)! > 1;
				link(`${n.id}-${j.id}`, nx + nr - 16, ny, jobFanState(n) === "failed", far);
			}
		}
		return out;
	});
	return (
		<div className={`graph${tallest > 6 ? " tight" : ""}`}>
			<div className="graph-in" ref={ref}>
				<Wires strokes={strokes} />
				{hub && (
					<span className="graph-hub" data-wire="hub">
						{hub}
					</span>
				)}
				{columns.map((c, i) => (
					<div className="graph-col" key={i}>
						{c.map((j) => {
							const state = jobFanState(j);
							const inner = (
								<>
									<StateNode state={nodeState(state)} size={hub ? 36 : 28} />
									<span>
										<b>{j.name}</b>
										{hub && <small>{jobNote(j, state)}</small>}
									</span>
								</>
							);
							const cls = `pill ${state}${j.id === selected ? " sel" : ""}`;
							return onPick ? (
								<button
									key={j.id}
									type="button"
									className={cls}
									data-wire={j.id}
									aria-pressed={j.id === selected}
									title={j.name}
									onClick={() => onPick(j)}
								>
									{inner}
								</button>
							) : (
								<Link key={j.id} className={cls} data-wire={j.id} to={to?.(j) ?? ""} title={j.name}>
									{inner}
								</Link>
							);
						})}
					</div>
				))}
			</div>
		</div>
	);
}

/** The same shape at the height of a line of text. */
export function Ribbon({ jobs, width = 240 }: { jobs: Job[]; width?: number }) {
	const columns = stages(jobs);
	const H = 40;
	const cw = width / Math.max(1, columns.length);
	const len = Math.max(6, cw - 34);
	const pos = new Map<string, [number, number]>();
	columns.forEach((c, i) => {
		const pitch = Math.min(13, 34 / Math.max(1, c.length - 1));
		c.forEach((j, k) => pos.set(j.id, [i * cw + 8, H / 2 + (k - (c.length - 1) / 2) * pitch]));
	});
	const thick = Math.max(...columns.map((c) => c.length), 1) > 3 ? 6 : 11;
	return (
		<svg className="ribbon" width={width} height={H} aria-hidden="true">
			{jobs.flatMap((j) =>
				jobs
					.filter((o) => j.needs?.includes(o.job_key))
					.map((o) => {
						const [x, y] = pos.get(j.id)!;
						const [ox, oy] = pos.get(o.id)!;
						const a = ox + len;
						return (
							<path
								key={`${o.id}-${j.id}`}
								d={`M${a} ${oy}C${a + 14} ${oy} ${x - 14} ${y} ${x} ${y}`}
							/>
						);
					}),
			)}
			{jobs.map((j) => {
				const [x, y] = pos.get(j.id)!;
				return (
					<path
						key={j.id}
						className={`k ${jobFanState(j)}`}
						strokeWidth={thick}
						d={`M${x} ${y}H${x + len}`}
					/>
				);
			})}
		</svg>
	);
}
