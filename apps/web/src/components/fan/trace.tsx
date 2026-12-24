import { useMemo, useState, type MouseEvent } from "react";
import { inferJobKind, jobFanState, fmtSecs } from "../../lib/fan-adapter";
import type { Job, Run } from "../../lib/types";
import { texture, useWidth } from "./marks";

const LANE = 58;
const TOP = 40;
const BAR = 26;

const tickStep = (total: number, marks: number) =>
	[10, 15, 30, 60, 120, 300, 600, 1200].find((s) => total / s <= marks) ?? 1800;

const clock = (s: number) => {
	const v = Math.max(0, Math.floor(s));
	return `${Math.floor(v / 60)}:${String(v % 60).padStart(2, "0")}`;
};

export function FanTrace({
	run,
	jobs,
	selectedJob,
	runners,
	pickTime,
	onPick,
}: {
	run: Run;
	jobs: Job[];
	selectedJob: Job;
	runners: Map<string, string>;
	pickTime: number | null;
	onPick: (job: Job, share: number | null, stepNumber?: number | null) => void;
}) {
	const [ref, W] = useWidth<HTMLDivElement>();
	const [cursor, setCursor] = useState<{ x: number; lane: number } | null>(null);
	const now = Date.now();
	const narrow = W > 0 && W < 640;
	const labelW = narrow ? 86 : 118;
	const fan = narrow ? 28 : 50;
	const endW = narrow ? 12 : 66;
	const x0 = labelW + fan;

	const t0 = useMemo(() => {
		const vals = [Date.parse(run.started_at ?? run.created_at)];
		for (const j of jobs) {
			if (j.queued_at) vals.push(Date.parse(j.queued_at));
			if (j.started_at) vals.push(Date.parse(j.started_at));
		}
		return Math.min(...vals.filter(Number.isFinite));
	}, [run, jobs]);

	const bounds = useMemo(() => {
		const map = new Map<string, { q: number; a: number; b: number; dur: number }>();
		for (const j of jobs) {
			const q = j.queued_at ? Date.parse(j.queued_at) : t0;
			const a = j.started_at ? Date.parse(j.started_at) : q;
			const b = j.completed_at
				? Date.parse(j.completed_at)
				: j.status === "in_progress"
					? now
					: a + 1000;
			map.set(j.id, {
				q,
				a,
				b: Math.max(a + 1000, b),
				dur: Math.max(1, (Math.max(a + 1000, b) - a) / 1000),
			});
		}
		return map;
	}, [jobs, t0, now]);

	const total = useMemo(() => {
		let end = t0 + 20_000;
		for (const b of bounds.values()) end = Math.max(end, b.b);
		return Math.max(20_000, end - t0);
	}, [bounds, t0]);

	const x = (t: number) => x0 + ((t - t0) / total) * Math.max(1, W - x0 - endW);
	const y = (i: number) => TOP + i * LANE + LANE / 2;
	const H = TOP + Math.max(1, jobs.length) * LANE + 14;
	const live = run.status === "in_progress" || run.status === "queued";
	const step = tickStep(total / 1000, narrow ? 3 : 6);

	const byKey = useMemo(() => {
		const m = new Map<string, Job[]>();
		for (const j of jobs) {
			const list = m.get(j.job_key) ?? [];
			list.push(j);
			m.set(j.job_key, list);
		}
		return m;
	}, [jobs]);

	// Highlight both upstream dependencies and downstream dependents of selectedJob.
	const related = useMemo(() => {
		const set = new Set<string>();
		const walkUp = (j: Job) => {
			if (set.has(j.id)) return;
			set.add(j.id);
			for (const n of j.needs ?? []) {
				for (const d of byKey.get(n) ?? []) walkUp(d);
			}
		};
		const walkDown = (j: Job) => {
			for (const candidate of jobs) {
				if ((candidate.needs ?? []).includes(j.job_key) && !set.has(candidate.id)) {
					set.add(candidate.id);
					walkDown(candidate);
				}
			}
		};
		walkUp(selectedJob);
		walkDown(selectedJob);
		return set;
	}, [jobs, byKey, selectedJob]);

	const roots = jobs.flatMap((j, i) => ((j.needs ?? []).length ? [] : [i]));
	const hubY = roots.length ? roots.reduce((s, i) => s + y(i), 0) / roots.length : y(0);

	const locate = (e: MouseEvent<HTMLDivElement>) => {
		const box = e.currentTarget.getBoundingClientRect();
		const px = e.clientX - box.left;
		const lane = Math.floor((e.clientY - box.top - TOP) / LANE);
		if (px < x0 || px > W - endW || lane < 0 || lane >= jobs.length) return null;
		return { x: px, lane };
	};
	const timeAt = (px: number) => t0 + ((px - x0) / Math.max(1, W - x0 - endW)) * total;
	const shareOf = (j: Job, atMs: number) => {
		const b = bounds.get(j.id);
		if (!b || !j.started_at || atMs < b.a || atMs > b.b) return null;
		return Math.min(1, Math.max(0, (atMs - b.a) / (b.b - b.a)));
	};
	const stepAtTime = (j: Job, atMs: number) => {
		for (const st of j.steps ?? []) {
			if (!st.started_at) continue;
			const s = Date.parse(st.started_at);
			const e = st.completed_at ? Date.parse(st.completed_at) : now;
			if (atMs >= s && atMs <= e) return st;
		}
		return undefined;
	};

	const at = cursor ? timeAt(cursor.x) : 0;
	const under = cursor ? (jobs[cursor.lane] ?? null) : null;
	const underStep = under ? stepAtTime(under, at) : undefined;
	const selBounds = bounds.get(selectedJob.id);
	const playhead =
		selectedJob.started_at && pickTime != null && selBounds
			? x(selBounds.a + (selBounds.b - selBounds.a) * pickTime)
			: null;
	const elapsed = selectedJob.started_at && selBounds ? Math.floor(selBounds.dur) : 0;
	const seek = Math.min(elapsed, Math.round((pickTime ?? 0) * elapsed));

	return (
		<>
			<div
				className="trace"
				ref={ref}
				style={{ height: H }}
				onPointerMove={(e) => setCursor(locate(e))}
				onPointerLeave={() => setCursor(null)}
				onClick={(e) => {
					const hit = locate(e);
					const j = hit && jobs[hit.lane];
					if (!j) return;
					const atMs = timeAt(hit.x);
					const st = stepAtTime(j, atMs);
					onPick(j, shareOf(j, atMs), st?.number ?? null);
				}}
			>
				{W > 0 && (
					<svg width={W} height={H} aria-hidden="true">
						<defs>
							{jobs.map((j, i) => {
								const b = bounds.get(j.id)!;
								return (
									<clipPath key={j.id} id={`clip-job-${j.id}`}>
										<rect
											x={x(b.a)}
											y={y(i) - BAR / 2}
											width={Math.max(BAR, x(b.b) - x(b.a))}
											height={BAR}
											rx={BAR / 2}
										/>
									</clipPath>
								);
							})}
						</defs>
						{Array.from({ length: Math.floor(total / 1000 / step) + 1 }, (_, i) => i * step).map(
							(s) => (
								<g key={s} className="grid">
									<line x1={x(t0 + s * 1000)} x2={x(t0 + s * 1000)} y1={TOP - 6} y2={H - 8} />
									<text x={x(t0 + s * 1000)} y={20} textAnchor={s ? "middle" : "start"}>
										{clock(s)}
									</text>
								</g>
							),
						)}
						{jobs.map((j, i) => (
							<rect
								key={j.id}
								className={j.id === selectedJob.id ? "lane-track selected" : "lane-track"}
								x="0"
								y={y(i) - LANE / 2 + 3}
								width={W}
								height={LANE - 6}
								rx="6"
							/>
						))}
						{jobs.map((j, i) => {
							const b = bounds.get(j.id)!;
							const started = j.started_at != null;
							const rel = related.has(j.id);
							if (!(j.needs ?? []).length) {
								const m = labelW + 14 + (x0 - labelW) / 2;
								return (
									<path
										key={j.id}
										className={`link ${started ? "" : "off"} ${rel ? "related" : ""}`}
										d={`M${labelW + 12} ${hubY}C${m} ${hubY} ${m - 8} ${y(i)} ${x0} ${y(i)}H${x(b.a) + 4}`}
									/>
								);
							}
							const depJobs = (j.needs ?? []).flatMap((n) => byKey.get(n) ?? []);
							return depJobs.map((dep) => {
								const di = jobs.indexOf(dep);
								if (di < 0) return null;
								const db = bounds.get(dep.id)!;
								const xe = x(db.b);
								const xs = x(b.a);
								const bend = Math.max(14, Math.min(34, Math.abs(xs - xe) / 2));
								return (
									<path
										key={`${j.id}-${dep.id}`}
										className={`link ${started ? "" : "off"} ${rel ? "related" : ""}`}
										d={`M${xe - 4} ${y(di)}C${xe + bend} ${y(di)} ${xe - 6} ${y(i)} ${Math.max(xe + 8, Math.min(xs, xe + bend))} ${y(i)}H${xs + 4}`}
									/>
								);
							});
						})}
						<circle className="hub" cx={labelW + 12} cy={hubY} r="10" />
						{jobs.map((j, i) => {
							const b = bounds.get(j.id)!;
							const st = jobFanState(j);
							const top = y(i) - BAR / 2;
							const w = Math.max(BAR, x(b.b) - x(b.a));
							const waitLine = j.started_at && b.q < b.a;
							if (!j.started_at) {
								return (
									<rect
										key={j.id}
										className={`ghost ${st}`}
										x={x(b.q)}
										y={top + 4}
										width={Math.max(BAR, x(b.b) - x(b.q))}
										height={BAR - 8}
										rx={(BAR - 8) / 2}
									/>
								);
							}
							const tone = st === "failed" ? "stage-fail" : st === "live" ? "stage-live" : "stage";
							const kind = inferJobKind(j.job_key, j.name);
							return (
								<g key={j.id} className={`bar ${st} ${j.id === selectedJob.id ? "sel" : ""}`}>
									{waitLine && (
										<line className="queue-cord" x1={x(b.q)} x2={x(b.a)} y1={y(i)} y2={y(i)} />
									)}
									{j.id === selectedJob.id && (
										<rect
											className="ring"
											x={x(b.a) - 5}
											y={top - 5}
											width={w + 10}
											height={BAR + 10}
											rx={BAR / 2 + 5}
										/>
									)}
									<g clipPath={`url(#clip-job-${j.id})`}>
										<rect
											x={x(b.a)}
											y={top}
											width={w}
											height={BAR}
											style={{ fill: texture(kind, tone) }}
										/>
										{(j.steps ?? []).slice(1).map((s) => {
											if (!s.started_at) return null;
											const sx = x(Date.parse(s.started_at));
											return sx > x(b.a) + 3 && sx < x(b.b) - 3 ? (
												<rect
													key={s.id}
													className="kern"
													x={sx - 1}
													y={top}
													width="2"
													height={BAR}
												/>
											) : null;
										})}
									</g>
									<rect
										className="edge"
										x={x(b.a) + 1}
										y={top + 1}
										width={w - 2}
										height={BAR - 2}
										rx={BAR / 2 - 1}
									/>
									{st === "failed" && (
										<g className="cross">
											<circle cx={x(b.a) + w - 2} cy={y(i)} r="12" />
											<path d={`M${x(b.a) + w - 6} ${y(i) - 4}l8 8m0 -8l-8 8`} />
										</g>
									)}
								</g>
							);
						})}
						{live && <line className="nowline" x1={x(now)} x2={x(now)} y1={TOP - 6} y2={H - 8} />}
						{playhead != null && (
							<line className="playhead" x1={playhead} x2={playhead} y1={TOP - 6} y2={H - 8} />
						)}
						{cursor && (
							<line className="scrub" x1={cursor.x} x2={cursor.x} y1={TOP - 6} y2={H - 8} />
						)}
					</svg>
				)}
				{jobs.map((j, i) => {
					const b = bounds.get(j.id)!;
					const st = jobFanState(j);
					const runnerLabel = (j.runner_id && runners.get(j.runner_id)) || j.runner_name;
					return (
						<div key={j.id}>
							<button
								type="button"
								className={`lane ${j.id === selectedJob.id ? "sel" : ""}`}
								aria-pressed={j.id === selectedJob.id}
								style={{ top: y(i) - LANE / 2, width: labelW - 6, height: LANE }}
								onClick={(e) => {
									e.stopPropagation();
									onPick(j, null, null);
								}}
							>
								<b>{j.name}</b>
								<small>{runnerLabel || st}</small>
							</button>
							{!narrow && (
								<span className={`laneend ${st}`} style={{ top: y(i) - 10 }}>
									{j.started_at ? fmtSecs(b.dur) : ""}
								</span>
							)}
						</div>
					);
				})}
				{cursor && under && (
					<div
						className="scrubtip"
						style={{
							left: Math.min(Math.max(cursor.x, 96), W - 96),
							top: Math.max(0, y(cursor.lane) - 58),
						}}
					>
						<b>{clock((at - t0) / 1000)}</b>
						{under.name}
						{underStep ? ` / ${underStep.name}` : under.started_at ? "" : " / waiting"}
					</div>
				)}
			</div>
			{elapsed > 0 && (
				<label className="trace-seek">
					<span>Seek in {selectedJob.name}</span>
					<input
						type="range"
						min={0}
						max={elapsed}
						value={seek}
						style={{ backgroundSize: `${(seek / elapsed) * 100}% 4px, 100% 4px` }}
						aria-valuetext={clock(seek)}
						onChange={(e) => {
							const sec = Number(e.target.value);
							const share = elapsed > 0 ? sec / elapsed : 0;
							const atMs = selBounds ? selBounds.a + (selBounds.b - selBounds.a) * share : 0;
							const st = stepAtTime(selectedJob, atMs);
							onPick(selectedJob, share, st?.number ?? null);
						}}
					/>
					<output>
						{clock(seek)} / {clock(elapsed)}
					</output>
				</label>
			)}
		</>
	);
}
