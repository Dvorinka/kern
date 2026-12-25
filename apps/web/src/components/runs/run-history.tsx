import { useMemo, useRef, useState, type KeyboardEvent } from "react";
import { Link } from "react-router-dom";
import {
	fmtSecs,
	inferJobKind,
	jobElapsedSeconds,
	jobFanState,
	runElapsedSeconds,
	runFanState,
	type FanJobState,
} from "../../lib/fan-adapter";
import { refName, relTime } from "../../lib/format";
import type { Job, Project, Run } from "../../lib/types";
import { KINDS, ProjectTile, STATE_WORD, useWidth } from "../fan/marks";
import { RunStrip } from "./run-strip";

const ROWS = 8;
const JOB_WORD: Record<FanJobState, string> = {
	...STATE_WORD,
	blocked: "Waiting",
	skipped: "Skipped",
};

export interface HistoryRow {
	project: Project;
	icon?: string | null;
	/** The newest run on the default branch failed. */
	failing: boolean;
	/** Newest first. */
	runs: Run[];
}

/** The overview's centrepiece: a row per project, a cell per run, newest on the right. */
export function RunHistory({
	rows,
	jobsByRun,
}: {
	rows: HistoryRow[];
	jobsByRun: Map<string, Job[]>;
}) {
	const [ref, width] = useWidth<HTMLDivElement>();
	const [all, setAll] = useState(false);
	const [at, setAt] = useState<{ row: number; col: number } | null>(null);
	const [focus, setFocus] = useState({ row: 0, col: 0 });
	const grid = useRef<HTMLDivElement>(null);
	const narrow = width > 0 && width < 640;
	const cols = narrow ? 8 : Math.max(8, Math.min(14, Math.floor((width - 230) / 60)));
	const shown = all ? rows : rows.slice(0, ROWS);

	const cells = useMemo(() => shown.map((r) => r.runs.slice(0, cols).reverse()), [shown, cols]);
	const picked = at ? cells[at.row]?.[at.col] : undefined;

	const move = (e: KeyboardEvent) => {
		const step = { ArrowLeft: [0, -1], ArrowRight: [0, 1], ArrowUp: [-1, 0], ArrowDown: [1, 0] }[
			e.key
		];
		if (!step) return;
		e.preventDefault();
		const row = Math.max(0, Math.min(cells.length - 1, focus.row + step[0]!));
		// Rows line up on their right edge, so move by distance from the newest run.
		const fromEnd = cells[focus.row]!.length - focus.col - step[1]!;
		const len = cells[row]!.length;
		const col = Math.max(0, Math.min(len - 1, len - fromEnd));
		setFocus({ row, col });
		grid.current?.querySelector<HTMLElement>(`[data-cell="${row}:${col}"]`)?.focus();
	};

	return (
		<section className="hist" aria-labelledby="hist-title" ref={ref}>
			<header className="hist-head">
				<h2 id="hist-title">Recent runs</h2>
				<ul className="hist-key" aria-label="What the shades mean">
					{KINDS.map((k) => (
						<li key={k.kind}>
							<i className={`strip ${k.kind}`} aria-hidden="true" />
							{k.label}
						</li>
					))}
					<li>
						<i className="strip check failed" aria-hidden="true" />
						Failed
					</li>
					<li>
						<i className="strip check approval" aria-hidden="true" />
						Needs approval
					</li>
				</ul>
			</header>
			<div
				className="hist-grid"
				ref={grid}
				style={{
					gridTemplateColumns: narrow
						? `repeat(${cols}, 1fr)`
						: `210px repeat(${cols}, minmax(0, 1fr))`,
				}}
				onKeyDown={move}
				onMouseLeave={() => setAt(null)}
				onBlur={(e) => {
					if (!e.currentTarget.contains(e.relatedTarget)) setAt(null);
				}}
			>
				{shown.map((r, row) => {
					const list = cells[row]!;
					const pad = cols - list.length;
					return (
						<div className="hist-row" key={r.project.id} role="group" aria-label={r.project.name}>
							<Link to={`/projects/${r.project.slug}`} className="hist-name">
								<ProjectTile
									slug={r.project.slug}
									size={28}
									iconPath={r.icon}
									repoFullName={r.project.repo_full_name}
									defaultBranch={r.project.default_branch}
									localPath={r.project.local_path}
								/>
								<span className="hist-id">
									<b>{r.project.name}</b>
									<small>
										{r.failing && <em>Failing</em>}
										{r.runs[0] ? relTime(r.runs[0].created_at) : "No runs yet"}
									</small>
								</span>
							</Link>
							{pad > 0 && <span className="hist-pad" style={{ gridColumn: `span ${pad}` }} />}
							{list.map((run, col) => {
								const jobs = jobsByRun.get(run.id);
								const title = run.commit_message.split("\n")[0] || run.workflow_name;
								const on = focus.row === row && focus.col === col;
								return (
									<Link
										key={run.id}
										to={`/runs/${run.id}`}
										className="hist-cell"
										data-cell={`${row}:${col}`}
										tabIndex={on ? 0 : -1}
										aria-label={`${title}, ${run.workflow_name} #${run.run_number}, ${STATE_WORD[runFanState(run, jobs)]}`}
										onMouseEnter={() => setAt({ row, col })}
										onFocus={() => {
											setFocus({ row, col });
											setAt({ row, col });
										}}
									>
										<RunStrip run={run} jobs={jobs} />
									</Link>
								);
							})}
						</div>
					);
				})}
				{at && picked && (
					<RunCard
						run={picked}
						jobs={jobsByRun.get(picked.id) ?? []}
						grid={grid.current}
						cell={`${at.row}:${at.col}`}
					/>
				)}
			</div>
			{rows.length > ROWS && (
				<button type="button" className="btn hist-more" onClick={() => setAll((v) => !v)}>
					{all ? "Show fewer projects" : `Show all ${rows.length} projects`}
				</button>
			)}
		</section>
	);
}

function RunCard({
	run,
	jobs,
	grid,
	cell,
}: {
	run: Run;
	jobs: Job[];
	grid: HTMLElement | null;
	cell: string;
}) {
	const el = grid?.querySelector<HTMLElement>(`[data-cell="${cell}"]`);
	if (!grid || !el) return null;
	const w = 300;
	const mid = el.offsetLeft + el.offsetWidth / 2;
	const left = Math.max(0, Math.min(grid.clientWidth - w, mid - w / 2));
	const state = runFanState(run, jobs);
	return (
		<div
			className="hist-card"
			style={{ left, top: el.offsetTop + el.offsetHeight + 8, width: w }}
			aria-hidden="true"
		>
			<b>{run.commit_message.split("\n")[0] || run.workflow_name}</b>
			<p>
				<span className={`state-word ${state}`}>{STATE_WORD[state]}</span>
				<span>{refName(run.ref)}</span>
				<span>{fmtSecs(runElapsedSeconds(run))}</span>
			</p>
			<ul>
				{jobs.slice(0, 8).map((j) => {
					const s = jobFanState(j);
					return (
						<li key={j.id} className={s}>
							<i className={`strip ${inferJobKind(j.job_key, j.name)} ${s}`} />
							<span>{j.name}</span>
							<small>{j.started_at ? fmtSecs(jobElapsedSeconds(j)) : JOB_WORD[s]}</small>
						</li>
					);
				})}
			</ul>
		</div>
	);
}
