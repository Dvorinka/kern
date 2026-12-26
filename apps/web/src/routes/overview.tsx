import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useState } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { attentionItems } from "../lib/attention";
import { client, unwrap } from "../lib/client";
import { fmtSecs, runElapsedSeconds, waitingReason } from "../lib/fan-adapter";
import { refName, relTime } from "../lib/format";
import { projectSources, typicalSeconds, type Source } from "../lib/sources";
import type { Job, Run, Runner } from "../lib/types";
import { useRunDetails } from "../lib/use-run-details";
import type { ShellContext } from "../components/layout";
import { StateNode } from "../components/fan/marks";
import { hubPort, useWires, Wires, type Stroke } from "../components/fan/wires";
import { Issue } from "../components/overview/issue";
import { JobSheet } from "../components/overview/job-sheet";
import { RunAction } from "../components/runs/run-action";
import { Spinner } from "../components/ui";

/** GET /runs/jobs takes at most 200 ids. */
const RUN_LIMIT = 200;
/** More than this and the rest share one row, so the picture stays readable. */
const MAX_ROWS = 8;
const MAX_MACHINES = 7;

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;
const slotsOf = (r: Runner) => Math.max(1, r.concurrency || 1);

interface Machine {
	id: string;
	name: string;
	note: string;
	to: string;
	off: boolean;
	/** Online, but not taking work. */
	held: boolean;
	slots: number;
	jobs: Runner["active_job_list"];
	pool: boolean;
}

export function OverviewPage() {
	const { pollMs, paused, openRun } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const put = useCallback(
		(change: Record<string, string | null>) =>
			setParams(
				(prev) => {
					const n = new URLSearchParams(prev);
					for (const [k, v] of Object.entries(change)) {
						if (v) n.set(k, v);
						else n.delete(k);
					}
					return n;
				},
				{ replace: true },
			),
		[setParams],
	);

	const { data: overview } = useQuery({
		queryKey: ["overview"],
		queryFn: async () => unwrap(await client.GET("/overview")),
		refetchInterval: pollMs(5000),
	});
	const { data: runsData } = useQuery({
		queryKey: ["runs", "overview"],
		queryFn: async () =>
			unwrap(await client.GET("/runs", { params: { query: { limit: RUN_LIMIT } } })),
		refetchInterval: pollMs(4000),
	});
	const { data: projectData } = useQuery({
		queryKey: ["projects", "summary"],
		queryFn: async () =>
			unwrap(await client.GET("/projects", { params: { query: { summary: "1" } } })),
		refetchInterval: pollMs(15000),
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(5000),
	});
	const { data: notifData } = useQuery({
		queryKey: ["notifications"],
		queryFn: async () => unwrap(await client.GET("/notifications")),
		refetchInterval: pollMs(15000),
	});
	const { data: queueData } = useQuery({
		queryKey: ["queue"],
		queryFn: async () =>
			unwrap(await client.GET("/jobs", { params: { query: { status: "queued" } } })),
		refetchInterval: pollMs(5000),
	});

	const runs = useMemo(() => runsData?.runs ?? [], [runsData]);
	const details = useRunDetails(runs);
	const settling = details.some((d) => d.isLoading);
	const jobsByRun = new Map<string, Job[]>();
	for (const d of details) if (d.data.jobs) jobsByRun.set(d.data.run.id, d.data.jobs);
	const runners = runnersData?.runners ?? [];
	const queued = queueData?.jobs ?? [];

	const items = attentionItems(
		runs,
		jobsByRun,
		runners,
		notifData?.notifications ?? [],
		overview?.webhooks,
	);
	const every = projectSources(
		projectData?.projects ?? [],
		projectData?.summaries ?? {},
		runs,
		jobsByRun,
		items,
	).map((s) => {
		if (s.state !== "queued" || !s.run) return s;
		const reason = queued.find((q) => q.run_id === s.run!.id)?.queue_reason;
		return reason ? { ...s, note: reason } : s;
	});
	const typical = typicalSeconds(runs, jobsByRun);
	const machines = toMachines(runners);
	const running = machines.reduce((n, m) => n + m.jobs.length, 0);

	const calm = !every.some((s) => s.state === "failed" || s.state === "approval");
	const wanted = params.get("project");
	// Rows past the limit share one, but a project someone linked to is always shown.
	let shown = every.length > MAX_ROWS ? every.slice(0, MAX_ROWS - 1) : every;
	const linked = wanted && every.find((s) => s.id === wanted);
	if (linked && !shown.includes(linked)) shown = [...shown.slice(0, -1), linked];
	const rest = every.filter((s) => !shown.includes(s));
	const open = linked ? linked.id : calm ? "calm" : shown[0]?.id;

	// ---- hovering either side shows what is connected to it
	const [hot, setHot] = useState<{ project?: string; machine?: string } | null>(null);
	const rowOf = (slug: string) => (shown.some((s) => s.id === slug) ? slug : "rest");
	const links = machines.flatMap((m) =>
		m.jobs.map((j) => ({ project: rowOf(j.project_slug), machine: m.id })),
	);
	const lit = (side: "project" | "machine", id: string) => {
		if (!hot) return true;
		if (hot[side] === id) return true;
		return links.some(
			(l) => l[side] === id && (l.project === hot.project || l.machine === hot.machine),
		);
	};
	const dim = (side: "project" | "machine", id: string) => (lit(side, id) ? "" : " dim");

	const rowIds = [
		...(calm ? ["calm"] : []),
		...shown.map((s) => s.id),
		...(rest.length ? ["rest"] : []),
	];
	const [ref, strokes] = useWires<HTMLDivElement>((at, box) => {
		const node = (id: string) => box.querySelector(`[data-node="${CSS.escape(id)}"]`);
		const all = [...rowIds, ...machines.map((m) => `m-${m.id}`)];
		const hubEl = box.querySelector(".hub");
		if (!hubEl) return [];
		if (getComputedStyle(hubEl).display === "none") {
			const first = node(all[0]!);
			const last = node(all.at(-1)!);
			if (!first || !last) return [];
			const [x, y] = at(first);
			return [{ key: "trunk", d: `M${x} ${y}V${at(last)[1]}` }];
		}
		const hub = at(hubEl);
		const out: Stroke[] = [];
		rowIds.forEach((id, i) => {
			const el = node(id);
			if (!el) return;
			const [x, y] = at(el);
			const p = hubPort(hub, i, rowIds.length, -1, 2.1);
			const m = x + (p.x - x) * 0.55;
			const s = shown.find((r) => r.id === id);
			const live = links.some((l) => l.project === id);
			out.push({
				key: id,
				d: `M${x} ${y}C${m} ${y} ${p.x - 70} ${p.y + p.lean * 46} ${p.x} ${p.y}`,
				tone:
					s?.state === "failed"
						? "failed"
						: s?.state === "approval"
							? "approval"
							: live
								? "live"
								: undefined,
				part: s?.state === "failed" ? 0.42 : s?.state === "approval" ? 0.23 : undefined,
				moving: live && s?.state !== "failed" && s?.state !== "approval",
				dimmed: !lit("project", id),
			});
		});
		machines.forEach((mc, i) => {
			const el = node(`m-${mc.id}`);
			if (!el) return;
			const [x, y] = at(el);
			const p = hubPort(hub, i, machines.length, 1, 1.5);
			const m = p.x + (x - p.x) * 0.4;
			const dimmed = !lit("machine", mc.id);
			if (mc.off) {
				out.push({ key: `m-${mc.id}`, d: `M${x - 38} ${y}H${x}`, dimmed });
				return;
			}
			const live = mc.jobs.length > 0;
			out.push({
				key: `m-${mc.id}`,
				d: `M${p.x} ${p.y}C${p.x + 60} ${p.y + p.lean * 40} ${m} ${y} ${x} ${y}`,
				tone: live ? "live" : undefined,
				moving: live,
				dimmed,
			});
		});
		return out;
	});

	// ---- the log opens over the picture
	const jobId = params.get("job");
	const jobRun = jobId
		? (machines.flatMap((m) => m.jobs).find((j) => j.id === jobId)?.run_id ??
			[...jobsByRun].find(([, jobs]) => jobs.some((j) => j.id === jobId))?.[0])
		: undefined;
	const reveal = (run: Run) => {
		const jobs = jobsByRun.get(run.id) ?? [];
		const pick =
			jobs.find((j) => j.conclusion === "failure") ??
			jobs.find((j) => j.status === "waiting_approval") ??
			jobs.find((j) => j.status === "in_progress") ??
			jobs.at(-1);
		if (pick) put({ job: pick.id });
	};

	if (!runsData || !projectData || !runnersData || (runs.length > 0 && settling))
		return <Spinner />;

	const offline = runners.filter((r) => r.status === "offline");
	const today = runs.filter((r) => Date.now() - Date.parse(r.created_at) < 86_400_000);
	const passed = today.filter((r) => r.conclusion === "success").length;

	return (
		<div className="stage" ref={ref}>
			<Wires strokes={strokes} />
			<section className="src" aria-label="Projects">
				{every.length === 0 ? (
					<Row id="calm" state="none" open name="Start">
						<h1>Connect your first project</h1>
						<p className="why">
							Its workflows run here, on your own machines, and show up as wires between the two.
						</p>
						<div className="acts">
							<Link className="btn solid" to="/projects?add=1">
								Add a project
							</Link>
							{runners.length === 0 && (
								<Link className="btn" to="/runners?enroll=1">
									Add a machine
								</Link>
							)}
						</div>
					</Row>
				) : (
					calm && (
						<Row
							id="calm"
							state="done"
							name="All clear"
							note="Nothing needs you"
							open={open === "calm"}
							onOpen={() => put({ project: null })}
						>
							<h1>Nothing needs you</h1>
							<p className="why">
								Every project passes on main.
								{passed > 0 && ` ${plural(passed, "run")} passed today.`}
								{offline.length > 0 &&
									` ${offline.length === 1 ? `${offline[0]!.name} is` : `${offline.length} machines are`} offline.`}
							</p>
							{queued.length > 0 && (
								<p className="tip">
									{plural(queued.length, "job")} waiting.{" "}
									{queued[0]?.queue_reason || waitingReason(queued, runners)}
								</p>
							)}
							<div className="acts">
								<button type="button" className="btn solid" onClick={() => openRun()}>
									Run a workflow
								</button>
								<Link className="btn" to="/runs">
									See all runs
								</Link>
							</div>
						</Row>
					)
				)}
				{shown.map((s) => (
					<Row
						key={s.id}
						id={s.id}
						state={s.state}
						name={s.name}
						note={s.note}
						open={s.id === open}
						dim={dim("project", s.id)}
						onOpen={() => put({ project: s.id })}
						onHot={(on) =>
							setHot(on && links.some((l) => l.project === s.id) ? { project: s.id } : null)
						}
					>
						<Detail
							source={s}
							failedJob={s.run && jobsByRun.get(s.run.id)?.find((j) => j.conclusion === "failure")}
							waiting={
								queued.filter((q) => q.run_id === s.run?.id).find((q) => q.queue_reason)
									?.queue_reason ||
								waitingReason(
									queued.filter((q) => q.run_id === s.run?.id),
									runners,
								)
							}
							onReveal={reveal}
							onRun={() => openRun(s.id)}
						/>
					</Row>
				))}
				{rest.length > 0 && (
					<Row
						id="rest"
						state={links.some((l) => l.project === "rest") ? "live" : "done"}
						name={`${plural(rest.length, "more project")}`}
						note={restNote(rest)}
						to="/projects"
						dim={dim("project", "rest")}
					/>
				)}
			</section>
			<Link className="hub" to="/runs?tab=running">
				<b>{running}</b>
				<span>running</span>
				{queued.length > 0 && (
					<small title={queued[0]?.queue_reason || waitingReason(queued, runners)}>
						{queued.length} waiting
					</small>
				)}
			</Link>
			<Link className="hub-mobile" to="/runs?tab=running">
				<b>{running}</b>
				<span>running</span>
				<small>{queued.length} waiting</small>
				<em>Open active runs</em>
			</Link>
			<section className="mach" aria-label="Machines">
				{machines.map((m) => (
					<article
						key={m.id}
						className={`m${m.off ? " off" : ""}${m.pool ? " pool" : ""}${dim("machine", m.id)}`}
						data-wire
						onMouseEnter={() => setHot(m.jobs.length > 0 ? { machine: m.id } : null)}
						onMouseLeave={() => setHot(null)}
					>
						<span className="m-node" data-node={`m-${m.id}`}>
							<StateNode
								state={m.off ? "queued" : m.held ? "approval" : m.jobs.length ? "live" : "queued"}
								decorative
							/>
						</span>
						<div className="m-head">
							<Link to={m.to}>{m.name}</Link>
							<span className={m.held ? "held" : undefined} title={m.note}>
								{m.note}
							</span>
						</div>
						{!m.off && (
							<div className="slots">
								{Array.from({ length: m.slots }, (_, i) => {
									const j = m.jobs[i];
									if (!j) return <span key={`e${i}`} className="slot free" />;
									return (
										<Slot
											key={j.id}
											job={j}
											typical={typical.get(`${j.project_slug}/${j.name}`)}
											paused={paused}
											onOpen={() => put({ job: j.id })}
										/>
									);
								})}
							</div>
						)}
					</article>
				))}
				{runners.length === 0 && (
					<article className="m off">
						<span className="m-node" data-node="m-none">
							<StateNode state="queued" decorative />
						</span>
						<div className="m-head">
							<Link to="/runners?enroll=1">Add a machine</Link>
						</div>
						<p className="mute">One command on Linux, macOS or Windows.</p>
					</article>
				)}
			</section>
			{jobId && jobRun && (
				<JobSheet
					runId={jobRun}
					jobId={jobId}
					onPick={(id) => put({ job: id })}
					onClose={() => put({ job: null })}
				/>
			)}
		</div>
	);
}

function Row({
	id,
	state,
	name,
	note,
	open = false,
	dim = "",
	to,
	onOpen,
	onHot,
	children,
}: {
	id: string;
	state: Source["state"];
	name: string;
	note?: string;
	open?: boolean;
	dim?: string;
	to?: string;
	onOpen?: () => void;
	onHot?: (on: boolean) => void;
	children?: React.ReactNode;
}) {
	const label = (
		<>
			<b>{name}</b>
			<span title={note}>{note}</span>
		</>
	);
	return (
		<article
			className={`s${open ? " open" : ""}${dim}`}
			data-wire
			onMouseEnter={() => onHot?.(true)}
			onMouseLeave={() => onHot?.(false)}
		>
			<span className="s-node" data-node={id}>
				<StateNode state={state === "none" ? "queued" : state} />
			</span>
			{open ? (
				<div className="s-more">{children}</div>
			) : to ? (
				<Link className="s-row" to={to}>
					{label}
				</Link>
			) : (
				<button type="button" className="s-row" aria-expanded={false} onClick={onOpen}>
					{label}
				</button>
			)}
		</article>
	);
}

/** An open row: the first thing to fix, or what the project is doing. */
function Detail({
	source,
	failedJob,
	waiting,
	onReveal,
	onRun,
}: {
	source: Source;
	failedJob?: Job;
	waiting: string;
	onReveal: (run: Run) => void;
	onRun: () => void;
}) {
	const [picked, setPicked] = useState(0);
	const { items, run, name, state } = source;
	const item = items[picked] ?? items[0];
	if (item)
		return (
			<>
				<Issue
					key={item.id}
					item={{ ...item, title: item.run ? item.title.replace(source.id, name) : item.title }}
					failedJob={item.run?.id === run?.id ? failedJob : undefined}
					onReveal={onReveal}
				/>
				{items.length > 1 && (
					<ul className="s-also" aria-label="Also needs you">
						{items.map(
							(o, i) =>
								o !== item && (
									<li key={o.id}>
										<button
											type="button"
											className="lnk"
											title={o.why}
											onClick={() => setPicked(i)}
										>
											{o.why.split(",")[0]}
										</button>
									</li>
								),
						)}
					</ul>
				)}
			</>
		);
	const what = run && `${run.workflow_name} #${run.run_number}`;
	const heading = !run
		? `${name} has not run yet`
		: state === "live"
			? `${name} is running ${run.workflow_name}`
			: state === "queued"
				? `${name} is waiting for a machine`
				: state === "cancelled"
					? `${name} was cancelled`
					: `${name} passes on main`;
	return (
		<>
			<h1>{heading}</h1>
			{run && (
				<p className="why">
					{run.commit_message?.split("\n")[0] || what}, {what} on {refName(run.ref)} by {run.actor},{" "}
					{state === "live" || state === "queued"
						? `started ${relTime(run.created_at)}`
						: `took ${fmtSecs(runElapsedSeconds(run))}`}
				</p>
			)}
			{state === "queued" && waiting && <p className="tip">{waiting}</p>}
			<div className="acts">
				{run && (state === "live" || state === "queued") ? (
					<>
						<button type="button" className="btn solid" onClick={() => onReveal(run)}>
							Show the log
						</button>
						<RunAction run={run} />
					</>
				) : (
					<button type="button" className="btn solid" onClick={onRun}>
						Run a workflow
					</button>
				)}
				{run && (
					<Link className="btn" to={`/runs/${run.id}`}>
						Open run
					</Link>
				)}
			</div>
		</>
	);
}

function Slot({
	job,
	typical,
	paused,
	onOpen,
}: {
	job: Runner["active_job_list"][number];
	typical?: number;
	paused: boolean;
	onOpen: () => void;
}) {
	const [now, setNow] = useState(Date.now);
	useEffect(() => {
		if (paused) return;
		const t = setInterval(() => setNow(Date.now()), 1000);
		return () => clearInterval(t);
	}, [paused]);
	const secs = job.started_at ? (now - Date.parse(job.started_at)) / 1000 : 0;
	// Without an earlier run to compare to there is nothing honest to fill.
	const share = typical ? Math.min(0.97, secs / typical) : 1;
	return (
		<button
			type="button"
			className={`slot busy${typical ? "" : " open-end"}`}
			title={`${job.project_slug}, ${job.name}${typical ? `, usually ${fmtSecs(typical)}` : ""}`}
			onClick={onOpen}
		>
			<i style={{ width: `${share * 100}%` }} aria-hidden="true" />
			<span>{job.name}</span>
			<em>{fmtSecs(secs)}</em>
		</button>
	);
}

function restNote(rest: Source[]): string {
	const failing = rest.filter((s) => s.state === "failed").length;
	if (failing) return `${failing} failing`;
	const busy = rest.filter((s) => s.state === "live" || s.state === "queued").length;
	return busy ? `${busy} running, the others pass` : "All passing on main";
}

const OS: Record<string, string> = { linux: "Linux", darwin: "macOS", windows: "Windows" };
const ARCH: Record<string, string> = { amd64: "x64", arm64: "Arm" };

/** One row per machine, or per kind of machine once there are too many to list. */
function toMachines(runners: Runner[]): Machine[] {
	const list = [...runners].sort(
		(a, b) =>
			Number(a.status === "offline") - Number(b.status === "offline") ||
			b.active_jobs - a.active_jobs ||
			a.name.localeCompare(b.name),
	);
	if (list.length <= MAX_MACHINES)
		return list.map((r) => {
			const off = r.status === "offline";
			const held = !off && Boolean(r.claims_paused);
			return {
				id: r.id,
				name: r.name,
				note: off
					? `Offline since ${r.last_heartbeat_at ? relTime(r.last_heartbeat_at) : "it was added"}`
					: held
						? r.claims_paused
						: r.draining
							? "Finishing its jobs, then stops"
							: [r.cpus > 0 && `${r.cpus} cores`, r.geo_city].filter(Boolean).join(", "),
				to: `/runners?runner=${r.id}`,
				off,
				held,
				slots: Math.max(slotsOf(r), r.active_job_list?.length ?? 0),
				jobs: r.active_job_list ?? [],
				pool: false,
			};
		});
	const pools = new Map<string, Runner[]>();
	for (const r of list) {
		const key = `${OS[r.os] ?? r.os} ${ARCH[r.arch] ?? r.arch}`;
		pools.set(key, [...(pools.get(key) ?? []), r]);
	}
	return [...pools].map(([name, rs]) => {
		const up = rs.filter((r) => r.status !== "offline");
		const jobs = up.flatMap((r) => r.active_job_list ?? []);
		const lost = rs.length - up.length;
		return {
			id: name,
			name,
			note: `${plural(rs.length, "machine")}${lost ? `, ${lost} offline` : ""}`,
			to: `/runners?q=${encodeURIComponent(rs[0]!.os)}`,
			off: up.length === 0,
			held: up.length > 0 && up.every((r) => Boolean(r.claims_paused)),
			slots: Math.max(
				up.reduce((n, r) => n + slotsOf(r), 0),
				jobs.length,
			),
			jobs,
			pool: true,
		};
	});
}
