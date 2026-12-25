import { useEffect, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { ArrowUpRight, Pause, Play, X } from "lucide-react";
import {
	inferJobKind,
	isFanActive,
	jobElapsedSeconds,
	jobFanState,
	pushFanState,
	runnerMatchesLabels,
	waitingReason,
	fmtSecs,
	type PushGroup,
} from "../../lib/fan-adapter";
import { refName } from "../../lib/format";
import type { ActiveJobSummary, Job, QueuedJob, Runner } from "../../lib/types";
import { KindLegend, ProjectTile, Swatch, texture, useWidth } from "./marks";

const OS_NAMES: Record<string, string> = {
	linux: "Linux",
	darwin: "macOS",
	macos: "macOS",
	windows: "Windows",
};

interface DisplaySlot {
	key: string;
	job: ActiveJobSummary | null;
}

function slotsOf(r: Runner): DisplaySlot[] {
	const list = r.active_job_list ?? [];
	const total = Math.max(1, r.concurrency ?? 1, list.length);
	return Array.from({ length: total }, (_, i) => ({
		key: list[i]?.id ?? `${r.id}-slot-${i}`,
		job: list[i] ?? null,
	}));
}

function pushJobs(p: PushGroup): Job[] {
	return p.runs.flatMap((r) => p.jobsByRun.get(r.id) ?? []);
}

export function LiveFan({
	pushes,
	runners,
	queued,
	paused,
	togglePlayback,
}: {
	pushes: PushGroup[];
	runners: Runner[];
	queued: QueuedJob[];
	paused: boolean;
	togglePlayback: () => void;
}) {
	const [now, setNow] = useState(() => Date.now());
	useEffect(() => {
		if (paused) return;
		const t = setInterval(() => setNow(Date.now()), 1000);
		return () => clearInterval(t);
	}, [paused]);

	const [canvas, width] = useWidth<HTMLDivElement>();
	const [params, setParams] = useSearchParams();
	const [hover, setHover] = useState<string | null>(null);
	const dock = useRef<HTMLDivElement>(null);
	const trigger = useRef<HTMLButtonElement | null>(null);
	const reveal = useRef<string | null>(null);
	const narrow = width > 0 && width < 650;

	const active = pushes.filter((p) => isFanActive(pushFanState(p)));
	const visible = active.slice(0, 6);
	const running = runners.reduce(
		(n, r) => n + (r.active_jobs ?? r.active_job_list?.length ?? 0),
		0,
	);
	const free = runners.reduce(
		(n, r) =>
			n +
			(r.status === "online" && !r.draining
				? Math.max(0, (r.concurrency ?? 1) - (r.active_jobs ?? 0))
				: 0),
		0,
	);
	const quiet = active.length === 0 && queued.length === 0;

	const selected = params.get("inspect");
	const selectedPush =
		active.find((p) => p.id === selected) ?? pushes.find((p) => p.id === selected);
	const selectedRunner = runners.find((r) => r.id === selected);
	const isQueue = selected === "queue";
	const focus = hover ?? (selectedPush || selectedRunner || isQueue ? selected : null);

	const row = narrow ? 44 : quiet ? 42 : 52;
	const leftW = narrow ? 0 : width * 0.28;
	const rightW = narrow ? Math.max(120, width - 64) : Math.min(400, width * 0.34);
	const maxRows = Math.max(runners.length, visible.length, 1);
	const height = narrow
		? 88 + Math.max(runners.length, 1) * row
		: quiet
			? Math.max(170, 28 + Math.min(maxRows, 6) * row)
			: Math.max(220, 32 + maxRows * row);
	const hubX = narrow ? 33 : leftW + (width - leftW - rightW) * 0.45;
	const hubY = narrow ? 37 : height * 0.48;
	const radius = narrow ? 23 : quiet ? 36 : 42;
	const nodeX = width - rightW + 9;
	const bead = narrow ? 8 : width < 960 ? 8.5 : 10;
	const pitch = bead * 2 + 5;
	const maxSlots = Math.max(
		1,
		...runners.map((r) => Math.max(1, r.concurrency ?? 1, r.active_job_list?.length ?? 0)),
	);
	const rack = (maxSlots - 1) * pitch + bead;
	const rowY = (i: number, n: number) =>
		narrow ? 76 + i * row + row / 2 : height / 2 + (i - (n - 1) / 2) * row;

	const focusPush = active.find((p) => p.id === focus);
	const focusRunner = runners.find((r) => r.id === focus);
	const focusJobs = focusPush ? pushJobs(focusPush) : [];
	const focusJobIds = new Set(focusJobs.map((j) => j.id));

	const runnerLit = (r: Runner) => {
		if (!focus) return true;
		if (r.id === focus) return true;
		if (focus === "queue") return queued.some((q) => runnerMatchesLabels(r, q.runs_on));
		if (focusPush) {
			if ((r.active_job_list ?? []).some((aj) => focusJobIds.has(aj.id))) return true;
			if (focusJobs.some((j) => j.runner_id === r.id)) return true;
			if (focusJobs.some((j) => j.status === "queued" && runnerMatchesLabels(r, j.runs_on)))
				return true;
		}
		return false;
	};

	const pushLit = (p: PushGroup) => {
		if (!focus) return true;
		if (p.id === focus) return true;
		const pj = pushJobs(p);
		if (focus === "queue") {
			return pj.some((j) => j.status === "queued") || p.runs.some((r) => r.status === "queued");
		}
		if (focusRunner) {
			const rJobIds = new Set((focusRunner.active_job_list ?? []).map((aj) => aj.id));
			return pj.some(
				(j) =>
					rJobIds.has(j.id) ||
					j.runner_id === focusRunner.id ||
					(j.status === "queued" && runnerMatchesLabels(focusRunner, j.runs_on)),
			);
		}
		return false;
	};

	const inspect = (
		id: string | null,
		event?: { currentTarget: HTMLButtonElement; detail: number },
	) => {
		if (event) trigger.current = event.currentTarget;
		if (id == null) {
			(trigger.current?.isConnected
				? trigger.current
				: canvas.current?.querySelector("button")
			)?.focus();
		}
		const next = new URLSearchParams(params);
		if (id && id !== selected) next.set("inspect", id);
		else next.delete("inspect");
		setParams(next, { replace: true });
		reveal.current = event?.detail && narrow && id !== selected ? id : null;
	};

	useEffect(() => {
		if (!selected || reveal.current !== selected) return;
		reveal.current = null;
		const reduce =
			document.documentElement.hasAttribute("data-reduce-motion") ||
			matchMedia("(prefers-reduced-motion: reduce)").matches;
		dock.current?.scrollIntoView({ block: "start", behavior: reduce ? "instant" : "smooth" });
	}, [selected]);

	const inspection = selectedPush || selectedRunner || isQueue;
	const dockTitle = selectedRunner?.name ?? selectedPush?.title ?? "Runner queue";
	const dockSub = selectedRunner
		? `${OS_NAMES[selectedRunner.os] ?? selectedRunner.os} ${selectedRunner.arch} / ${selectedRunner.geo_city || "unlocated"} / ${selectedRunner.status}`
		: selectedPush
			? `${selectedPush.project} / ${refName(selectedPush.ref)} / ${selectedPush.sha.slice(0, 8)}`
			: `${queued.length} waiting for a runner`;

	return (
		<section
			className={paused ? "fan-panel paused" : quiet ? "fan-panel quiet" : "fan-panel"}
			aria-labelledby="fan-title"
		>
			<div className="fan-top">
				<h2 id="fan-title">Fleet topology</h2>
				<div className="fan-top-controls">
					<span className="fan-playback">
						<i aria-hidden="true" />
						{paused ? "Paused" : "Live"}
					</span>
					<button type="button" className="fan-play" onClick={togglePlayback}>
						{paused ? (
							<Play size={14} aria-hidden="true" />
						) : (
							<Pause size={14} aria-hidden="true" />
						)}
						{paused ? "Resume" : "Pause"}
					</button>
				</div>
			</div>
			<div className="fan-canvas" ref={canvas} data-compact={narrow}>
				<div className="fan-labels">
					<span>
						Active pushes <b>{active.length}</b>
					</span>
					<span>
						Runners <b>{runners.length}</b>
					</span>
				</div>
				{narrow && (
					<div className="fan-sources" aria-label="Active pushes">
						{visible.map((p) => (
							<button
								key={p.id}
								type="button"
								aria-pressed={selected === p.id}
								aria-controls="fan-inspector"
								title={p.title}
								onClick={(event) => inspect(p.id, event)}
							>
								<ProjectTile slug={p.project} size={22} />
								<span>{p.title}</span>
							</button>
						))}
						{!visible.length && <span className="fan-sources-empty">No active pushes</span>}
					</div>
				)}
				<div className="fan-graph" style={{ height }}>
					{width > 0 && (
						<svg width={width} height={height} aria-hidden="true">
							<defs>
								<radialGradient
									id="pasthub"
									gradientUnits="userSpaceOnUse"
									cx={hubX}
									cy={hubY}
									r={narrow ? 82 : 160}
								>
									<stop offset="0.5" stopColor="#000" />
									<stop offset="1" stopColor="#fff" />
								</radialGradient>
								<mask
									id="flowmask"
									maskUnits="userSpaceOnUse"
									x="0"
									y="0"
									width={width}
									height={height}
								>
									<rect width={width} height={height} fill="url(#pasthub)" />
								</mask>
							</defs>
							{!narrow &&
								visible.map((p, i) => {
									const y = rowY(i, visible.length);
									const n = pushJobs(p).filter((j) => j.status === "in_progress").length;
									const x = leftW + 11;
									const mid = (x + hubX) / 2;
									return (
										<g key={p.id} className={`cord ${pushLit(p) ? "" : "dimmed"}`}>
											<path
												className={n ? "in" : "in idle"}
												strokeWidth={n ? 2 + Math.min(5, n) * 2.2 : 2}
												d={`M${x} ${y}C${mid} ${y} ${mid - 10} ${hubY} ${hubX} ${hubY}`}
											/>
											<circle className="end" cx={x} cy={y} r={n ? 5.5 : 4} />
										</g>
									);
								})}
							{runners.map((r, i) => {
								const y = rowY(i, runners.length);
								const slots = slotsOf(r);
								const n = slots.filter((s) => s.job != null).length;
								const mid = (hubX + nodeX) / 2;
								const d = narrow
									? `M${hubX} ${hubY}V${y - 18}Q${hubX} ${y} ${hubX + 18} ${y}H${nodeX}`
									: `M${hubX} ${hubY}C${mid + 7} ${hubY} ${mid - 8} ${y} ${nodeX} ${y}`;
								const w = 3 + n * 3.5;
								return (
									<g key={r.id} className={`cord ${runnerLit(r) ? "" : "dimmed"}`}>
										<path
											className={n ? "out" : `out idle ${r.status}`}
											strokeWidth={n ? w : 2}
											d={d}
										/>
										{n > 0 && (
											<g mask="url(#flowmask)">
												<path className="flow" strokeWidth={Math.min(3, w / 2.5)} d={d} />
											</g>
										)}
										{slots.length > 1 && (
											<line
												className="rail"
												x1={nodeX}
												x2={nodeX + (slots.length - 1) * pitch}
												y1={y}
												y2={y}
											/>
										)}
										{slots.map((slot, k) => {
											const x = nodeX + k * pitch;
											const kind = slot.job ? inferJobKind(slot.job.job_key, slot.job.name) : null;
											const dimmed = slot.job && focusPush && !focusJobIds.has(slot.job.id);
											return (
												<g key={slot.key} className={dimmed ? "dimmed" : ""}>
													<circle
														cx={x}
														cy={y}
														r={bead}
														className={`bead ${slot.job ? "busy" : r.status}`}
														style={kind ? { fill: texture(kind, "stage") } : undefined}
													/>
												</g>
											);
										})}
									</g>
								);
							})}
							<circle className="hubring" cx={hubX} cy={hubY} r={radius + 7} />
							<circle className="hubdisc" cx={hubX} cy={hubY} r={radius} />
						</svg>
					)}
					<div
						className="hubtext"
						aria-label={`${running} running`}
						style={{
							left: hubX - radius,
							top: hubY - radius,
							width: radius * 2,
							height: radius * 2,
						}}
					>
						<b>{running}</b>
						{!narrow && <span>{running ? "running" : "idle"}</span>}
					</div>
					<button
						type="button"
						className="fan-queue"
						aria-pressed={isQueue}
						aria-controls="fan-inspector"
						style={narrow ? { left: 66, top: 17 } : { left: hubX, top: hubY + radius + 16 }}
						onPointerEnter={(event) => event.pointerType === "mouse" && setHover("queue")}
						onPointerLeave={() => setHover(null)}
						onClick={(event) => inspect("queue", event)}
					>
						{narrow && <strong>{running ? "Running" : "Idle"}</strong>}
						<span>
							{queued.length} waiting <ArrowUpRight size={13} aria-hidden="true" />
						</span>
					</button>

					{!narrow &&
						visible.map((p, i) => {
							const jobs = pushJobs(p);
							const live = jobs.filter((j) => j.status === "in_progress").length;
							return (
								<button
									type="button"
									key={p.id}
									className="inrow"
									aria-pressed={selected === p.id}
									aria-controls="fan-inspector"
									title={p.title}
									style={{ top: rowY(i, visible.length) - 23, width: Math.max(120, leftW - 19) }}
									onPointerEnter={(event) => event.pointerType === "mouse" && setHover(p.id)}
									onPointerLeave={() => setHover(null)}
									onClick={(event) => inspect(p.id, event)}
								>
									<ProjectTile slug={p.project} size={28} />
									<span className="two">
										<b>{p.title}</b>
										<small>
											{p.project} / {live ? `${live} running` : "waiting"}
										</small>
									</span>
								</button>
							);
						})}
					{!narrow && !visible.length && (
						<p className="fan-empty">No active pushes. {free} slots ready.</p>
					)}
					{runners.map((r, i) => {
						const busy = r.active_job_list ?? [];
						const label = busy.length
							? busy.map((j) => j.name).join(", ")
							: r.status === "offline"
								? "Offline"
								: r.draining || r.status === "draining"
									? "Draining"
									: r.claims_paused
										? `Paused (${r.claims_paused})`
										: "Ready";
						return (
							<button
								key={r.id}
								type="button"
								className={`outrow ${r.status}`}
								aria-pressed={selected === r.id}
								aria-controls="fan-inspector"
								style={{ top: rowY(i, runners.length) - 20, left: nodeX + rack + 10, right: 12 }}
								onPointerEnter={(event) => event.pointerType === "mouse" && setHover(r.id)}
								onPointerLeave={() => setHover(null)}
								onClick={(event) => inspect(r.id, event)}
							>
								<b>{r.name}</b>
								<small>{label}</small>
							</button>
						);
					})}
				</div>
				{active.length > visible.length && (
					<Link className="fan-more" to="/runs?tab=running">
						View all {active.length} active pushes
					</Link>
				)}
			</div>
			<div className="fan-dock" ref={dock} id="fan-inspector" aria-label="Topology details">
				{inspection ? (
					<>
						<div className="fan-dock-head">
							<div>
								<h3>{dockTitle}</h3>
								<p>{dockSub}</p>
							</div>
							{selectedRunner && (
								<Link className="btn" to={`/runners?runner=${selectedRunner.id}`}>
									Runner details <ArrowUpRight size={14} aria-hidden="true" />
								</Link>
							)}
							<button
								className="icon-btn"
								aria-label="Clear topology selection"
								type="button"
								onClick={() => inspect(null)}
							>
								<X size={18} aria-hidden="true" />
							</button>
						</div>
						{selectedRunner && (selectedRunner.active_job_list?.length ?? 0) > 0 && (
							<ul className="fan-jobs">
								{(selectedRunner.active_job_list ?? []).map((aj) => (
									<li key={aj.id}>
										<Link to={`/runs/${aj.run_id}?job=${encodeURIComponent(aj.job_key)}`}>
											<Swatch kind={inferJobKind(aj.job_key, aj.name)} size={17} tone="live" />
											<span className="two">
												<b>{aj.name}</b>
												<small>
													{aj.project_slug} / {aj.workflow_name}
													{aj.started_at
														? ` / ${fmtSecs((now - Date.parse(aj.started_at)) / 1000)}`
														: ""}
												</small>
											</span>
											<ArrowUpRight size={15} aria-hidden="true" />
										</Link>
									</li>
								))}
							</ul>
						)}
						{selectedRunner && (selectedRunner.active_job_list?.length ?? 0) === 0 && (
							<p className="fan-dock-empty">
								{selectedRunner.status === "offline"
									? "This runner is offline. Its slots are unavailable."
									: selectedRunner.draining || selectedRunner.status === "draining"
										? "This runner is draining. New jobs go to healthy peers."
										: "Every slot on this runner is free."}
							</p>
						)}
						{selectedPush && (
							<ul className="fan-jobs">
								{pushJobs(selectedPush).map((j) => {
									const st = jobFanState(j);
									return (
										<li key={j.id}>
											<Link to={`/runs/${j.run_id}?job=${encodeURIComponent(j.job_key)}`}>
												<Swatch
													kind={inferJobKind(j.job_key, j.name)}
													size={17}
													tone={st === "live" ? "live" : st === "failed" ? "fail" : "ink"}
												/>
												<span className="two">
													<b>{j.name}</b>
													<small>
														{st === "live"
															? `${j.runner_name || "running"} / ${fmtSecs(jobElapsedSeconds(j, now))}`
															: st === "queued"
																? `Waiting (${j.runs_on.join(", ") || "any runner"})`
																: st}
													</small>
												</span>
												<ArrowUpRight size={15} aria-hidden="true" />
											</Link>
										</li>
									);
								})}
								{pushJobs(selectedPush).length === 0 && (
									<li className="fan-dock-empty">Waiting for jobs to be seeded.</li>
								)}
							</ul>
						)}
						{isQueue && queued.length > 0 && (
							<ul className="fan-jobs">
								{queued.map((qj) => (
									<li key={qj.id}>
										<Link to={`/runs/${qj.run_id}?job=${encodeURIComponent(qj.job_key)}`}>
											<Swatch kind={inferJobKind(qj.job_key, qj.name)} size={17} tone="ink" />
											<span className="two">
												<b>{qj.name}</b>
												<small>
													{qj.project_slug} #{qj.run_number} / {waitingReason([qj], runners)}
												</small>
											</span>
											<ArrowUpRight size={15} aria-hidden="true" />
										</Link>
									</li>
								))}
							</ul>
						)}
						{isQueue && queued.length === 0 && (
							<p className="fan-dock-empty">
								The queue is clear. New jobs appear here when waiting.
							</p>
						)}
					</>
				) : (
					<div className="fan-dock-idle">
						<KindLegend />
						<p>Select a push or runner to inspect its jobs.</p>
						<Link to="/runners">
							{free} free {free === 1 ? "slot" : "slots"}{" "}
							<ArrowUpRight size={14} aria-hidden="true" />
						</Link>
					</div>
				)}
			</div>
		</section>
	);
}
