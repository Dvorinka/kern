import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { Rewind, Square, X } from "lucide-react";
import { attentionItems } from "../lib/attention";
import { useRunDetail, useRunDetails } from "../lib/use-run-details";
import { client, unwrap } from "../lib/client";
import { jobFanState } from "../lib/fan-adapter";
import {
	bestSpan,
	clampWindow,
	DAY,
	SPANS,
	toClips,
	type Clip,
	type Window,
} from "../lib/timeline";
import type { Job, Run } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { ProjectTile } from "../components/fan/marks";
import { clampMoment, Floor, type Pin } from "../components/floor/floor";
import { BELT } from "../components/floor/layout";
import { Lead } from "../components/overview/lead";
import { ProjectHealth } from "../components/overview/project-health";
import { JobConsole, mainStep } from "../components/timeline/job-console";
import {
	ClipFacts,
	MiniMap,
	Timeline,
	useBins,
	viewWindow,
	type TrackHead,
	type View,
} from "../components/timeline/timeline";
import { Spinner } from "../components/ui";

/** GET /runs/jobs takes at most 200 ids. */
const RUN_LIMIT = 200;
const REPLAY_MS = 14_000;

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

export function OverviewPage() {
	const { pollMs, paused, reduceMotion } = useOutletContext<ShellContext>();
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
	const [noStage, setNoStage] = useState(false);
	const noFloor = useCallback(() => setNoStage(true), []);
	const flat = noStage || params.get("view") === "flat";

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
	const winAt = (now: number): Window =>
		flat ? viewWindow(view, now) : { from: (view.end ?? now) - view.span, to: view.end ?? now };
	const win = winAt(clock);
	const [head, setHead] = useState<number | null>(null);
	const [playing, setPlaying] = useState(false);
	const anim = useRef(0);
	useEffect(() => () => cancelAnimationFrame(anim.current), []);

	const glide = (to: Window) => {
		cancelAnimationFrame(anim.current);
		const now = Date.now();
		const target = clampWindow(to, now - 7 * DAY, now + (flat ? (to.to - to.from) * 0.05 : 0));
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
			const k = Math.min(1, (t - t0) / (flat ? 380 : 700));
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
		const now = Date.now();
		// On the floor the moment itself moves; flat, a line crosses the view.
		const from = head ?? (!flat && view.end != null ? view.end : win.from);
		const to = flat ? Math.min(win.to, now) : now;
		const wasLive = view.end == null;
		const length = REPLAY_MS * (flat ? (to - from) / Math.max(1, to - win.from) : 1);
		setView({ span: view.span, end: flat ? win.to : from });
		setPlaying(true);
		const t0 = performance.now();
		const tick = (t: number) => {
			const k = (t - t0) / length;
			if (k >= 1) {
				setPlaying(false);
				setHead(null);
				if (wasLive || !flat) setView({ span: view.span, end: null });
				return;
			}
			const t1 = from + (to - from) * k;
			if (flat) setHead(t1);
			else setView({ span: view.span, end: t1 });
			anim.current = requestAnimationFrame(tick);
		};
		anim.current = requestAnimationFrame(tick);
	};

	/** The floor keeps rolling after a flick, and slows down. */
	const coast = (speed: number) => {
		cancelAnimationFrame(anim.current);
		let v = speed;
		let last = performance.now();
		let at = view.end ?? Date.now();
		const tick = (t: number) => {
			const dt = Math.min(50, t - last);
			last = t;
			v *= Math.exp(-dt / 310);
			at += v * dt;
			const end = clampMoment(at);
			setView({ span: view.span, end });
			if (end != null && Math.abs(v) * 1000 > view.span * 0.01)
				anim.current = requestAnimationFrame(tick);
		};
		if (speed) anim.current = requestAnimationFrame(tick);
	};

	// ---- tracks
	const heads = useMemo<TrackHead[]>(() => {
		if (byProject) {
			const last = new Map<string, number>();
			for (const c of every) last.set(c.run.project_slug, c.start);
			return (projectData?.projects ?? [])
				.filter((p) => last.has(p.slug) && (!flat || !project || p.slug === project))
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
				slots: Math.max(1, r.concurrency || 1),
				bad: Boolean(!off && r.claims_paused),
				off,
				to: `/runners?runner=${r.id}`,
			};
		});
	}, [byProject, every, flat, project, projectData, runnersData]);
	const trackOf = useCallback(
		(c: Clip) => (byProject ? c.run.project_slug : c.job.runner_name),
		[byProject],
	);

	const [stepId, setStep] = useState<string | null>(null);
	/** Where the floor was before a job was looked at up close. */
	const before = useRef<View | null>(null);
	const select = (id: string | null) => {
		setStep(null);
		setParam("job", id);
		if (flat) return;
		const target = id ? every.find((c) => c.id === id) : undefined;
		if (!target) {
			const back = before.current;
			before.current = null;
			if (back) glide({ from: (back.end ?? Date.now()) - back.span, to: back.end ?? Date.now() });
			return;
		}
		stopReplay();
		before.current ??= view;
		const now = Date.now();
		if (target.end == null) {
			const span = Math.max(((now - target.start) * BELT) / 8, 4 * 60_000);
			glide({ from: now - Math.min(span, view.span), to: now });
			return;
		}
		const mine = every.filter((c) => c.run.id === target.run.id);
		const last = Math.max(...mine.map((c) => c.end ?? now));
		const span = Math.max(((target.end - target.start) * BELT) / 8, 4 * 60_000);
		const to = Math.min(now, last + span * 0.12);
		glide({ from: to - span, to });
	};
	const clip = selected ? every.find((c) => c.id === selected) : undefined;
	const detail = useRunDetail(clip?.run.id, clip != null && clip.end == null);
	const steps = detail.data?.jobs.find((j) => j.id === clip?.id)?.steps ?? [];

	// A link to a job opens on that job.
	const opened = useRef(false);
	useEffect(() => {
		if (loading || opened.current) return;
		opened.current = true;
		if (clip) select(clip.id);
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [loading]);

	const reveal = (run: Run) => {
		const mine = every.filter((c) => c.run.id === run.id);
		const target =
			mine.find((c) => c.state === "failed" || c.state === "approval") ??
			mine.find((c) => c.state === "live") ??
			mine.at(-1);
		if (!target) return;
		stopReplay();
		select(target.id);
		if (!flat) return;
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
		const now = Date.now();
		const first = hits.find((c) => c.start > now - DAY);
		if (!flat && key === "failed" && first) {
			// Far enough back to see every failure of the day.
			glide({ from: Math.min(win.from, first.start - (now - first.start) * 0.04), to: now });
			return;
		}
		if (hits.some((c) => c.start < win.to && (c.end ?? clock) > win.from)) return;
		// Nothing to see here: go to the latest one.
		const last = hits.at(-1);
		if (last) glide({ from: last.start - view.span / 2, to: last.start + view.span / 2 });
	};

	const lit = useMemo(
		() =>
			show || project
				? (c: Clip) => (!project || c.run.project_slug === project) && (!show || c.state === show)
				: null,
		[show, project],
	);
	const mapFrom = clock - Math.max(DAY, Math.min(7 * DAY, view.span));
	const bins = useBins(clips, mapFrom, clock);

	const attention = attentionItems(
		runs,
		jobsByRun,
		runnersData?.runners ?? [],
		notifData?.notifications ?? [],
		overview?.webhooks,
	);

	const pins = attention.flatMap((a): Pin[] => {
		const jobs = a.run && jobsByRun.get(a.run.id);
		const job =
			jobs?.find((j) => j.conclusion === "failure") ??
			jobs?.find((j) => jobFanState(j) === "approval");
		if (!job) return [];
		const failed = a.tone === "fail";
		return [
			{ job: job.id, tone: a.tone, text: failed ? `${job.name} failed` : "Waiting for approval" },
		];
	});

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
		<div className={`home ${flat ? "flat" : "deep"}${clip ? " picked" : ""}`}>
			{flat ? (
				<section className="home-time" aria-label="Timeline">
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
			) : (
				<section className="home-scene" aria-label="Runners and their jobs">
					<Floor
						clips={every}
						heads={heads}
						trackOf={trackOf}
						now={clock}
						at={view.end}
						span={view.span}
						onMove={(end) => {
							cancelAnimationFrame(anim.current);
							setPlaying(false);
							setView((v) => ({ span: (v ?? view).span, end }));
						}}
						onFling={coast}
						onSpan={(span) => setView({ span, end: view.end })}
						selected={clip?.id ?? null}
						onSelect={select}
						steps={steps}
						step={stepId ?? mainStep(steps)?.id ?? null}
						onStep={setStep}
						lit={lit}
						pins={pins}
						reduceMotion={reduceMotion}
						paused={paused}
						card={(c) => <ClipFacts clip={c} now={clock} />}
						onFail={noFloor}
					/>
				</section>
			)}

			<Lead
				items={attention}
				jobsByRun={jobsByRun}
				onReveal={reveal}
				calm={`${plural(tally[0].n, "job")} running, ${tally[4].n} passed today.`}
			/>

			<div className="tally" role="group" aria-label="Highlight jobs by status">
				{tally.map((t) => (
					<button
						key={t.key}
						type="button"
						className={t.key}
						aria-pressed={show === t.key}
						disabled={t.n === 0 && show !== t.key}
						title={show === t.key ? "Show all jobs" : "Highlight these jobs"}
						onClick={() => highlight(show === t.key ? null : t.key)}
					>
						<i aria-hidden="true" />
						<b>{t.n}</b>
						<span>{t.label}</span>
					</button>
				))}
			</div>

			<div className="time-bar">
				<div className="seg" role="group" aria-label="Group by">
					<button type="button" aria-pressed={!byProject} onClick={() => setParam("by", null)}>
						Runners
					</button>
					<button type="button" aria-pressed={byProject} onClick={() => setParam("by", "project")}>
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
				{!flat && (
					<MiniMap
						bins={bins}
						from={mapFrom}
						to={clock}
						win={win}
						onWindow={(w) => {
							stopReplay();
							const c = clampWindow(w, clock - 7 * DAY, clock);
							setView({ span: c.to - c.from, end: c.to >= clock - 1000 ? null : c.to });
						}}
						reduceMotion={reduceMotion || playing}
					/>
				)}
				<div className="transport">
					<button
						type="button"
						className="btn"
						onClick={playing ? stopReplay : replay}
						title={playing ? "Stop" : "Play back the time on screen"}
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
							const now = Date.now();
							if (flat) setView({ span: view.span, end: null });
							else glide({ from: now - view.span, to: now });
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
							const end = view.end ?? Date.now() + (flat ? s.ms * 0.05 : 0);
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
					{!noStage && (
						<div className="seg" role="group" aria-label="View">
							<button type="button" aria-pressed={!flat} onClick={() => setParam("view", null)}>
								Floor
							</button>
							<button type="button" aria-pressed={flat} onClick={() => setParam("view", "flat")}>
								Flat
							</button>
						</div>
					)}
				</div>
			</div>

			<div className="home-dock">
				{clip ? (
					<JobConsole
						clip={clip}
						jobs={jobsByRun.get(clip.run.id) ?? []}
						now={clock}
						picked={stepId}
						onStep={setStep}
						onPick={select}
						onClose={() => select(null)}
					/>
				) : (
					<ProjectHealth
						projects={projectData?.projects ?? []}
						summaries={projectData?.summaries ?? {}}
						solo={project}
						onSolo={(slug) => setParam("project", slug === project ? null : slug)}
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
