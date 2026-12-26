import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { Minus, Plus, Rewind, Square, X } from "lucide-react";
import { attentionItems } from "../lib/attention";
import { client, unwrap } from "../lib/client";
import { jobFanState, runElapsedSeconds, runFanState, fmtSecs } from "../lib/fan-adapter";
import {
	bestSpan,
	clampWindow,
	DAY,
	SPANS,
	toClips,
	zoomWindow,
	type Clip,
	type Window,
} from "../lib/timeline";
import type { Job, Run } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../lib/use-run-details";
import { ProjectTile, StateNode, STATE_WORD } from "../components/fan/marks";
import { RunStrip } from "../components/runs/run-strip";
import { IssueQueue } from "../components/overview/issue-queue";
import { ProjectHealth } from "../components/overview/project-health";
import { JobConsole } from "../components/timeline/job-console";
import { Timeline, viewWindow, type TrackHead, type View } from "../components/timeline/timeline";
import { Spinner } from "../components/ui";

/** GET /runs/jobs takes at most 200 ids. */
const RUN_LIMIT = 200;
const REPLAY_MS = 14_000;

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

export function OverviewPage() {
	const { openRun, pollMs, paused, reduceMotion } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const setParam = useCallback(
		(k: string, v: string | null) =>
			setParams(
				(prev) => {
					const n = new URLSearchParams(prev);
					if (v) n.set(k, v);
					else n.delete(k);
					return n;
				},
				{ replace: true },
			),
		[setParams],
	);
	const byProject = params.get("by") === "project";
	const selected = params.get("job");
	const show = params.get("show");
	const project = params.get("project");

	const { data: overview } = useQuery({
		queryKey: ["overview"],
		queryFn: async () => unwrap(await client.GET("/overview")),
		refetchInterval: pollMs(5000),
	});
	const { data: runsData } = useQuery({
		queryKey: ["runs", "timeline"],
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

	const runs = useMemo(() => runsData?.runs ?? [], [runsData]);
	const details = useRunDetails(runs);
	const loading = !runsData || details.some((d) => d.isLoading);
	// `details` is a new array on every render; its job lists are not.
	const version = listVersion(details.map((d) => d.data.jobs));
	const jobsByRun = useMemo(() => {
		const m = new Map<string, Job[]>();
		for (const d of details) if (d.data.jobs) m.set(d.data.run.id, d.data.jobs);
		return m;
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [version]);

	// ---- the clock
	const [clock, setClock] = useState(Date.now);
	useEffect(() => {
		if (paused) return;
		const t = setInterval(() => setClock(Date.now()), 1000);
		return () => clearInterval(t);
	}, [paused]);

	const every = useMemo(() => toClips(runs, jobsByRun), [runs, jobsByRun]);
	const clips = useMemo(
		() => (project ? every.filter((c) => c.run.project_slug === project) : every),
		[every, project],
	);
	const emphasis = useMemo(() => (show ? (c: Clip) => c.state === show : null), [show]);

	// ---- what part of time is on screen
	const [chosenView, setView] = useState<View | null>(null);
	const initial = useMemo(
		() => (loading ? SPANS[1]! : bestSpan(every, Date.now())),
		// Only the first load decides; later runs must not move the view.
		// eslint-disable-next-line react-hooks/exhaustive-deps
		[loading],
	);
	const view = chosenView ?? { span: initial.ms, end: null };
	const win = viewWindow(view, clock);
	const [head, setHead] = useState<number | null>(null);
	const [playing, setPlaying] = useState(false);
	const anim = useRef(0);
	useEffect(() => () => cancelAnimationFrame(anim.current), []);

	const glide = (to: Window) => {
		cancelAnimationFrame(anim.current);
		const now = Date.now();
		const target = clampWindow(to, now - 7 * DAY, now + (to.to - to.from) * 0.05);
		const land = (): View => ({
			span: target.to - target.from,
			end: target.to >= now ? null : target.to,
		});
		if (reduceMotion || matchMedia("(prefers-reduced-motion: reduce)").matches) {
			setView(land());
			return;
		}
		const a = win;
		const t0 = performance.now();
		const tick = (t: number) => {
			const k = Math.min(1, (t - t0) / 380);
			if (k === 1) return setView(land());
			const e = 1 - (1 - k) ** 3;
			const from = a.from + (target.from - a.from) * e;
			const end = a.to + (target.to - a.to) * e;
			setView({ span: end - from, end });
			anim.current = requestAnimationFrame(tick);
		};
		anim.current = requestAnimationFrame(tick);
	};

	const stopReplay = useCallback(() => {
		cancelAnimationFrame(anim.current);
		setPlaying(false);
		setHead(null);
	}, []);
	const replay = () => {
		cancelAnimationFrame(anim.current);
		const from = head ?? win.from;
		const to = Math.min(win.to, Date.now());
		const wasLive = view.end == null;
		const length = REPLAY_MS * ((to - from) / Math.max(1, to - win.from));
		setView({ span: view.span, end: win.to });
		setPlaying(true);
		const t0 = performance.now();
		const tick = (t: number) => {
			const k = (t - t0) / length;
			if (k >= 1) {
				setPlaying(false);
				setHead(null);
				if (wasLive) setView({ span: view.span, end: null });
				return;
			}
			setHead(from + (to - from) * k);
			anim.current = requestAnimationFrame(tick);
		};
		anim.current = requestAnimationFrame(tick);
	};

	// ---- tracks
	const heads = useMemo<TrackHead[]>(() => {
		if (byProject) {
			const last = new Map<string, number>();
			for (const c of every) last.set(c.run.project_slug, c.start);
			return (projectData?.projects ?? [])
				.filter((p) => last.has(p.slug) && (!project || p.slug === project))
				.sort((a, b) => last.get(b.slug)! - last.get(a.slug)!)
				.map((p) => {
					const sum = projectData?.summaries?.[p.slug];
					const bad = sum?.main_run?.conclusion === "failure";
					return {
						id: p.slug,
						name: p.name,
						note: bad ? "Failing on main" : undefined,
						bad,
						to: `/projects/${p.slug}`,
						icon: (
							<ProjectTile
								slug={p.slug}
								size={26}
								iconPath={sum?.icon_path}
								repoFullName={p.repo_full_name}
								defaultBranch={p.default_branch}
								localPath={p.local_path}
							/>
						),
					};
				});
		}
		// Machines that can take work come first.
		const list = [...(runnersData?.runners ?? [])].sort(
			(a, b) => Number(a.status === "offline") - Number(b.status === "offline"),
		);
		return list.map((r) => {
			const off = r.status === "offline";
			const busy = r.active_jobs ?? 0;
			return {
				id: r.name,
				name: r.name,
				note: off
					? "Offline"
					: r.draining
						? "Draining"
						: r.claims_paused
							? "Not taking jobs"
							: `${busy} of ${Math.max(1, r.concurrency || 1)} slots`,
				bad: Boolean(!off && r.claims_paused),
				off,
				to: `/runners?runner=${r.id}`,
			};
		});
	}, [byProject, every, project, projectData, runnersData]);
	const trackOf = useCallback(
		(c: Clip) => (byProject ? c.run.project_slug : c.job.runner_name),
		[byProject],
	);

	const select = useCallback((id: string | null) => setParam("job", id), [setParam]);
	const clip = selected ? every.find((c) => c.id === selected) : undefined;

	const reveal = (run: Run) => {
		const mine = every.filter((c) => c.run.id === run.id);
		const target =
			mine.find((c) => c.state === "failed" || c.state === "approval") ??
			mine.find((c) => c.state === "live") ??
			mine.at(-1);
		if (!target) return;
		stopReplay();
		select(target.id);
		const from = mine[0]!.start;
		const to = Math.max(...mine.map((c) => c.end ?? clock));
		if (from >= win.from && to <= win.to && to - from > view.span / 14) return;
		const span = Math.max((to - from) * 2.4, 12 * 60_000);
		const mid = (from + to) / 2;
		glide({ from: mid - span / 2, to: mid + span / 2 });
	};

	const highlight = (key: string | null) => {
		setParam("show", key);
		if (!key) return;
		const hits = clips.filter((c) => c.state === key);
		if (hits.some((c) => c.start < win.to && (c.end ?? clock) > win.from)) return;
		// Nothing to see here: go to the latest one.
		const last = hits.at(-1);
		if (last) glide({ from: last.start - view.span / 2, to: last.start + view.span / 2 });
	};

	const attention = attentionItems(
		runs,
		jobsByRun,
		runnersData?.runners ?? [],
		notifData?.notifications ?? [],
		overview?.webhooks,
	);

	if (!runsData) return <Spinner />;

	if (runs.length === 0) {
		return (
			<div className="home-empty">
				<h1>Your jobs will appear here</h1>
				<p>
					Every job is drawn on the machine that ran it, as it happens. Add a project, then push a
					commit or run a workflow.
				</p>
				<div>
					<Link to="/projects" className="btn solid">
						Add a project
					</Link>
					<Link to="/runners" className="btn">
						Enroll a runner
					</Link>
				</div>
			</div>
		);
	}

	const day = clock - DAY;
	const recent = clips.filter((c) => (c.end ?? clock) >= day);
	const tally = [
		{ key: "live", label: "Running", n: recent.filter((c) => c.state === "live").length },
		{ key: "queued", label: "Queued", n: recent.filter((c) => c.state === "queued").length },
		{
			key: "approval",
			label: "To approve",
			n: recent.filter((c) => c.state === "approval").length,
		},
		{ key: "failed", label: "Failed today", n: recent.filter((c) => c.state === "failed").length },
		{ key: "done", label: "Passed today", n: recent.filter((c) => c.state === "done").length },
	] as const;
	const preset = SPANS.find((s) => Math.abs(s.ms - view.span) < 1000);
	const live = view.end == null && head == null;
	const loadedFrom =
		runsData.total > runs.length ? Date.parse(runs[runs.length - 1]!.created_at) : null;

	return (
		<div className={clip ? "home picked" : "home"}>
			<div className="home-bar">
				<h1>
					{attention.length > 0
						? `${plural(attention.length, "issue")} to resolve`
						: "Everything is running normally"}
				</h1>
				<div className="tally" role="group" aria-label="Highlight jobs by status">
					{tally.map((t) => (
						<button
							key={t.key}
							type="button"
							className={t.key}
							aria-pressed={show === t.key}
							disabled={t.n === 0 && show !== t.key}
							title={show === t.key ? "Show all jobs" : `Highlight on the timeline`}
							onClick={() => highlight(show === t.key ? null : t.key)}
						>
							<i aria-hidden="true" />
							<b>{t.n}</b>
							<span>{t.label}</span>
						</button>
					))}
				</div>
			</div>

			<aside className="home-queue">
				<IssueQueue
					items={attention}
					jobsByRun={jobsByRun}
					onReveal={reveal}
					activeRun={clip?.run.id}
				/>
				<section className="latest-wrap">
					<h2>Latest runs</h2>
					<ul className="latest">
						{runs.slice(0, 12).map((r) => {
							const jobs = jobsByRun.get(r.id);
							const st = runFanState(r, jobs);
							const failed = jobs?.find((j) => jobFanState(j) === "failed");
							const secs = fmtSecs(runElapsedSeconds(r, clock));
							return (
								<li key={r.id}>
									<button
										type="button"
										aria-pressed={clip?.run.id === r.id}
										onClick={() => reveal(r)}
									>
										<StateNode state={st} size={18} decorative />
										<span>
											<b>{r.commit_message?.split("\n")[0] || r.workflow_name}</b>
											<small>
												{r.project_slug},{" "}
												{failed
													? `${failed.name} failed`
													: st === "live"
														? `running for ${secs}`
														: st === "done"
															? `passed in ${secs}`
															: STATE_WORD[st].toLowerCase()}
											</small>
											<span className="latest-strip">
												<RunStrip run={r} jobs={jobs} />
											</span>
										</span>
									</button>
								</li>
							);
						})}
					</ul>
				</section>
			</aside>

			<section className="home-time" aria-label="Timeline">
				<div className="time-bar">
					<div className="seg" role="group" aria-label="Group by">
						<button type="button" aria-pressed={!byProject} onClick={() => setParam("by", null)}>
							Runners
						</button>
						<button
							type="button"
							aria-pressed={byProject}
							onClick={() => setParam("by", "project")}
						>
							Projects
						</button>
					</div>
					{project && (
						<button
							type="button"
							className="btn"
							onClick={() => setParam("project", null)}
							title="Show every project"
						>
							{project} <X size={14} aria-hidden="true" />
						</button>
					)}
					<div className="transport">
						<button
							type="button"
							className="btn"
							onClick={playing ? stopReplay : replay}
							title={playing ? "Stop and return to now" : "Play back the time on screen"}
						>
							{playing ? (
								<Square size={13} aria-hidden="true" />
							) : (
								<Rewind size={15} aria-hidden="true" />
							)}
							{playing ? "Stop" : "Replay"}
						</button>
						<button
							type="button"
							className="btn live-btn"
							aria-pressed={live}
							title="Follow the present"
							onClick={() => {
								stopReplay();
								setView({ span: view.span, end: null });
							}}
						>
							<i aria-hidden="true" />
							Live
						</button>
						<select
							aria-label="Time on screen"
							value={preset?.key ?? ""}
							onChange={(e) => {
								const s = SPANS.find((o) => o.key === e.target.value);
								if (!s) return;
								stopReplay();
								const end = view.end ?? Date.now() + s.ms * 0.05;
								glide({ from: end - s.ms, to: end });
							}}
						>
							{!preset && <option value="">Custom</option>}
							{SPANS.map((s) => (
								<option key={s.key} value={s.key}>
									{s.label}
								</option>
							))}
						</select>
						<div className="zoom" role="group" aria-label="Zoom">
							<button
								type="button"
								className="icon-btn"
								aria-label="Zoom out"
								onClick={() => glide(zoomWindow(win, 1.8, live ? win.to : (win.from + win.to) / 2))}
							>
								<Minus size={16} aria-hidden="true" />
							</button>
							<button
								type="button"
								className="icon-btn"
								aria-label="Zoom in"
								onClick={() =>
									glide(zoomWindow(win, 1 / 1.8, live ? win.to : (win.from + win.to) / 2))
								}
							>
								<Plus size={16} aria-hidden="true" />
							</button>
						</div>
					</div>
				</div>
				<Timeline
					clips={clips}
					heads={heads}
					trackOf={trackOf}
					now={clock}
					view={view}
					onView={(v) => {
						cancelAnimationFrame(anim.current);
						setPlaying(false);
						setView(v);
					}}
					head={head}
					onHead={(t) => {
						cancelAnimationFrame(anim.current);
						setPlaying(false);
						if (t != null && view.end == null) setView({ span: view.span, end: win.to });
						setHead(t);
					}}
					selected={clip?.id ?? null}
					onSelect={select}
					loadedFrom={loadedFrom}
					reduceMotion={reduceMotion || playing}
					emphasis={emphasis}
				/>
			</section>

			<div className="home-dock">
				{clip ? (
					<JobConsole
						clip={clip}
						jobs={jobsByRun.get(clip.run.id) ?? []}
						now={clock}
						onPick={select}
						onClose={() => select(null)}
					/>
				) : (
					<ProjectHealth
						projects={projectData?.projects ?? []}
						summaries={projectData?.summaries ?? {}}
						solo={project}
						onSolo={(slug) => setParam("project", slug === project ? null : slug)}
						onRun={openRun}
					/>
				)}
			</div>
		</div>
	);
}

// Changes only when some run's job list was refetched with new content.
const ids = new WeakMap<object, number>();
let nextId = 1;
function listVersion(lists: (Job[] | undefined)[]): string {
	return lists
		.map((l) => {
			if (!l) return 0;
			let id = ids.get(l);
			if (!id) ids.set(l, (id = nextId++));
			return id;
		})
		.join();
}
