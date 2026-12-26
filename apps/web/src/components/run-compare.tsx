import { Link } from "react-router-dom";
import type { Job, Run } from "../lib/types";

interface Baseline {
	run: Run;
	jobs: Job[];
}

function jobMs(job: Job | undefined): number {
	if (!job?.started_at) return 0;
	const start = Date.parse(job.started_at);
	const end = job.completed_at ? Date.parse(job.completed_at) : Date.now();
	return Number.isFinite(start) && Number.isFinite(end) ? Math.max(0, end - start) : 0;
}

function runMs(run: Run): number {
	const start = Date.parse(run.started_at ?? run.created_at);
	const end = run.completed_at ? Date.parse(run.completed_at) : Date.now();
	return Number.isFinite(start) && Number.isFinite(end) ? Math.max(0, end - start) : 0;
}

function fmtMs(ms: number): string {
	const abs = Math.abs(Math.round(ms));
	if (abs < 1000) return `${abs}ms`;
	const s = Math.floor(abs / 1000);
	if (s < 60) return `${s}s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m}m ${s % 60}s`;
	return `${Math.floor(m / 60)}h ${m % 60}m`;
}

function signedMs(ms: number): string {
	if (Math.abs(ms) < 1000) return `${ms >= 0 ? "+" : "-"}${Math.abs(Math.round(ms))}ms`;
	return `${ms >= 0 ? "+" : "-"}${fmtMs(ms)}`;
}

interface Row {
	name: string;
	current: Job | undefined;
	base: Job | undefined;
	delta: number;
	changed: string;
}

// RunCompare compares the current run's job timings and outcomes with the
// previous successful run of the same workflow and ref.
export function RunCompare({
	baseline,
	run,
	jobs,
}: {
	baseline: Baseline | null | undefined;
	run: Run;
	jobs: Job[];
}) {
	if (!baseline?.run) return null;
	const baseBy = new Map<string, Job>();
	for (const j of baseline.jobs ?? []) baseBy.set(j.name, j);
	const curBy = new Map<string, Job>();
	for (const j of jobs) curBy.set(j.name, j);
	const names = new Set([...baseBy.keys(), ...curBy.keys()]);
	const rows: Row[] = [];
	for (const name of names) {
		const current = curBy.get(name);
		const base = baseBy.get(name);
		const delta = jobMs(current) - jobMs(base);
		let changed = "";
		if (!base) changed = "new job";
		else if (!current) changed = "removed";
		else if (base.conclusion && current.conclusion && base.conclusion !== current.conclusion)
			changed = `${base.conclusion} → ${current.conclusion}`;
		if (changed || Math.abs(delta) >= 1000) rows.push({ name, current, base, delta, changed });
	}
	// Outcome changes (especially a failure) are always worth surfacing before
	// a pure duration delta or an expected skipped job.
	const rank = (r: Row) => {
		if (r.changed.includes("failure")) return 3;
		if (r.changed) return 2;
		return 0;
	};
	rows.sort((a, b) => rank(b) - rank(a) || Math.abs(b.delta) - Math.abs(a.delta));
	const totalDelta = runMs(run) - runMs(baseline.run);
	const top = rows.slice(0, 6);
	return (
		<section className="panel pad compare-sheet" aria-label="Compared with last green run">
			<div className="compare-head">
				<h2>Compared with last green</h2>
				<Link to={`/runs/${baseline.run.id}`}>
					{baseline.run.workflow_name} #{baseline.run.run_number}
				</Link>
				<span className="compare-summary">
					{fmtMs(runMs(run))} vs {fmtMs(runMs(baseline.run))} ({signedMs(totalDelta)})
				</span>
			</div>
			{top.length === 0 ? (
				<p className="compare-empty">Same jobs and timings as the last green run.</p>
			) : (
				<ul className="compare-list">
					{top.map((r) => (
						<li key={r.name} className="compare-row">
							<b>{r.name}</b>
							<span className="compare-dur">
								{r.current ? fmtMs(jobMs(r.current)) : "-"} vs {r.base ? fmtMs(jobMs(r.base)) : "-"}
							</span>
							<span className="compare-tags">
								{r.changed && <em className="compare-tag">{r.changed}</em>}
								{Math.abs(r.delta) >= 1000 && (
									<em className={r.delta > 0 ? "compare-tag slow" : "compare-tag fast"}>
										{signedMs(r.delta)}
									</em>
								)}
							</span>
						</li>
					))}
				</ul>
			)}
		</section>
	);
}
