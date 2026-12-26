import {
	useEffect,
	useLayoutEffect,
	useMemo,
	useRef,
	useState,
	type KeyboardEvent,
	type PointerEvent,
	type ReactNode,
} from "react";
import { Link } from "react-router-dom";
import { fmtSecs, runFanState } from "../../lib/fan-adapter";
import { refName } from "../../lib/format";
import {
	buildTracks,
	clampWindow,
	clipAt,
	DAY,
	density,
	lanesIn,
	MIN,
	runLinks,
	runningAt,
	ticks,
	zoomWindow,
	type Clip,
	type Window,
} from "../../lib/timeline";
import { ProjectTile, STATE_WORD, useWidth } from "../fan/marks";

export interface TrackHead {
	id: string;
	name: string;
	note?: string;
	to?: string;
	icon?: ReactNode;
	/** Dims the track: an offline runner, for example. */
	off?: boolean;
	bad?: boolean;
	/** How many jobs it takes at once. */
	slots?: number;
}

/** `end: null` follows the clock. */
export interface View {
	span: number;
	end: number | null;
}

const WAITING = "\u0000waiting";
const BINS = 140;
/** Share of a live window kept free ahead of now, so growing clips stay visible. */
const AHEAD = 0.05;

const clock = (t: number, secs = false) =>
	new Date(t).toLocaleTimeString([], {
		hour: "2-digit",
		minute: "2-digit",
		...(secs ? { second: "2-digit" } : {}),
		hourCycle: "h23",
	});
const day = (t: number) =>
	new Date(t).toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" });

export const useBins = (clips: Clip[], from: number, to: number) =>
	useMemo(
		() => density(clips, { from, to }, BINS),
		// Once a minute is enough for a strip this small.
		// eslint-disable-next-line react-hooks/exhaustive-deps
		[clips, Math.round(from / MIN), Math.round(to / MIN)],
	);

export const viewWindow = (v: View, now: number): Window => {
	const to = v.end ?? now + v.span * AHEAD;
	return { from: to - v.span, to };
};

export function Timeline({
	clips,
	heads,
	trackOf,
	now,
	view,
	onView,
	head,
	onHead,
	selected,
	onSelect,
	loadedFrom,
	reduceMotion,
	emphasis,
}: {
	clips: Clip[];
	heads: TrackHead[];
	/** Which track a started clip belongs to. */
	trackOf: (c: Clip) => string;
	now: number;
	view: View;
	onView: (v: View) => void;
	/** A moment being looked back at, or null for the present. */
	head: number | null;
	onHead: (t: number | null) => void;
	selected: string | null;
	onSelect: (id: string | null) => void;
	/** Start of the loaded history; earlier runs exist but are not drawn. */
	loadedFrom: number | null;
	reduceMotion: boolean;
	/** Clips that fail this fade back. */
	emphasis: ((c: Clip) => boolean) | null;
}) {
	const [laneRef, width] = useWidth<HTMLDivElement>();
	const bodyRef = useRef<HTMLDivElement>(null);
	const rootRef = useRef<HTMLDivElement>(null);
	const [bodyH, setBodyH] = useState(0);
	const [hover, setHover] = useState<{ id: string; x: number; y: number } | null>(null);
	const [dragging, setDragging] = useState(false);
	const win = viewWindow(view, now);
	const span = win.to - win.from;
	const x = (t: number) => ((t - win.from) / span) * width;
	const latest = now + span * AHEAD;
	const earliest = now - Math.max(DAY, Math.min(7 * DAY, span));
	const moment = head ?? now;

	const put = (w: Window) => {
		const c = clampWindow(w, now - 7 * DAY, now + (w.to - w.from) * AHEAD);
		const s = c.to - c.from;
		onView({ span: s, end: c.to >= now + s * AHEAD - s * 0.004 ? null : c.to });
	};

	const packed = useMemo(() => {
		const list = buildTracks(
			clips,
			heads.map((h) => h.id),
			(c) => (c.waiting ? WAITING : trackOf(c)),
		);
		// Work nobody has picked up yet reads first.
		const waiting = list.filter((t) => t.id === WAITING);
		return [...waiting, ...list.filter((t) => t.id !== WAITING)];
	}, [clips, heads, trackOf]);
	const tracks = packed
		.map((t) => ({ ...t, lanes: lanesIn(t, win, now) }))
		.filter((t) => t.id !== WAITING || t.lanes > 0)
		.map((t) => ({ ...t, lanes: Math.max(1, t.lanes) }));
	const headOf = useMemo(() => new Map(heads.map((h) => [h.id, h])), [heads]);

	useLayoutEffect(() => {
		const el = bodyRef.current;
		if (!el) return;
		const ro = new ResizeObserver(() => setBodyH(el.clientHeight));
		ro.observe(el);
		return () => ro.disconnect();
	}, []);

	// Lanes stretch to fill the canvas, within readable limits.
	const lanes = tracks.reduce((n, t) => n + t.lanes, 0) || 1;
	const laneH = Math.max(24, Math.min(46, Math.floor((bodyH - tracks.length * 10) / lanes)));
	const pad = Math.max(
		10,
		Math.min(34, Math.floor((bodyH - lanes * laneH) / Math.max(1, tracks.length))),
	);
	const tops = new Map<string, number>();
	let height = 0;
	for (const t of tracks) {
		tops.set(t.id, height);
		height += t.lanes * laneH + pad;
	}
	const place = useMemo(() => {
		const m = new Map<string, { track: string; clip: Clip }>();
		for (const t of packed) for (const clip of t.clips) m.set(clip.id, { track: t.id, clip });
		return m;
	}, [packed]);
	const yOf = (c: Clip) => (tops.get(place.get(c.id)?.track ?? "") ?? 0) + pad / 2 + c.lane * laneH;

	const hovered = hover ? (place.get(hover.id)?.clip ?? null) : null;
	const chosen = selected ? (place.get(selected)?.clip ?? null) : null;
	const focusRun = (hovered ?? chosen)?.run.id;
	const links = useMemo(() => (focusRun ? runLinks(clips, focusRun) : []), [clips, focusRun]);

	// ---- wheel: sideways pans, ctrl or pinch zooms, plain scroll stays the page's
	const latestRef = useRef({ win, width, put });
	latestRef.current = { win, width, put };
	useEffect(() => {
		const el = rootRef.current;
		if (!el) return;
		const onWheel = (e: WheelEvent) => {
			const { win: w, width: px, put: set } = latestRef.current;
			if (px <= 0) return;
			const perPx = (w.to - w.from) / px;
			if (e.ctrlKey || e.metaKey) {
				e.preventDefault();
				const left = laneRef.current?.getBoundingClientRect().left ?? 0;
				const around = w.from + (e.clientX - left) * perPx;
				set(zoomWindow(w, Math.exp(e.deltaY * 0.004), Math.max(w.from, around)));
				return;
			}
			const dx = e.shiftKey ? e.deltaX || e.deltaY : e.deltaX;
			if (Math.abs(dx) > Math.abs(e.shiftKey ? 0 : e.deltaY)) {
				e.preventDefault();
				set({ from: w.from + dx * perPx, to: w.to + dx * perPx });
			}
		};
		el.addEventListener("wheel", onWheel, { passive: false });
		return () => el.removeEventListener("wheel", onWheel);
	}, [laneRef]);

	// ---- drag the canvas to move through time
	const drag = useRef<{ x: number; win: Window; moved: boolean } | null>(null);
	const swallowClick = useRef(false);
	const startPan = (e: PointerEvent) => {
		if (e.button !== 0 || (e.target as Element).closest("a")) return;
		drag.current = { x: e.clientX, win, moved: false };
	};
	const movePan = (e: PointerEvent<HTMLDivElement>) => {
		const d = drag.current;
		if (!d) return;
		const dx = e.clientX - d.x;
		if (!d.moved) {
			if (Math.abs(dx) < 5) return;
			d.moved = true;
			setDragging(true);
			setHover(null);
			e.currentTarget.setPointerCapture(e.pointerId);
		}
		const dt = (dx / width) * (d.win.to - d.win.from);
		put({ from: d.win.from - dt, to: d.win.to - dt });
	};
	const endPan = () => {
		// The click that follows a drag must not land on whatever is under it.
		if (drag.current?.moved) {
			swallowClick.current = true;
			setTimeout(() => (swallowClick.current = false));
		}
		drag.current = null;
		setDragging(false);
	};

	// ---- the ruler places the playhead
	const scrub = (e: PointerEvent<HTMLElement>) => {
		const box = laneRef.current?.getBoundingClientRect();
		if (!box) return;
		const t = win.from + ((e.clientX - box.left) / box.width) * span;
		onHead(t >= now - span * 0.004 ? null : Math.max(win.from, t));
	};

	// ---- keyboard
	const step = (dir: "ArrowLeft" | "ArrowRight" | "ArrowUp" | "ArrowDown") => {
		const visible = tracks.map((t) =>
			t.clips.filter((c) => (c.end ?? now) >= win.from && c.start <= win.to),
		);
		const flat = visible.flat();
		if (flat.length === 0) return;
		if (!chosen) return go(flat.at(-1)!);
		const ti = tracks.findIndex((t) => t.id === place.get(chosen.id)?.track);
		if (dir === "ArrowLeft" || dir === "ArrowRight") {
			const all = tracks[ti]?.clips ?? [];
			const next = all[all.indexOf(chosen) + (dir === "ArrowLeft" ? -1 : 1)];
			if (next) go(next);
			return;
		}
		const by = dir === "ArrowUp" ? -1 : 1;
		for (let i = ti + by; i >= 0 && i < visible.length; i += by) {
			const near = visible[i]!.reduce<Clip | null>(
				(best, c) =>
					!best || Math.abs(c.start - chosen.start) < Math.abs(best.start - chosen.start)
						? c
						: best,
				null,
			);
			if (near) return go(near);
		}
	};
	const go = (c: Clip) => {
		onSelect(c.id);
		const end = c.end ?? now;
		if (c.start < win.from || end > win.to) {
			const mid = (c.start + end) / 2;
			put({ from: mid - span / 2, to: mid + span / 2 });
		}
		requestAnimationFrame(() =>
			bodyRef.current
				?.querySelector<HTMLElement>(`[data-clip="${c.id}"]`)
				?.focus({ preventScroll: true }),
		);
	};
	const onKey = (e: KeyboardEvent) => {
		if (e.ctrlKey || e.metaKey || e.altKey) return;
		if (e.key.startsWith("Arrow")) {
			e.preventDefault();
			step(e.key as "ArrowLeft");
		} else if (e.key === "+" || e.key === "=") put(zoomWindow(win, 0.6, moment));
		else if (e.key === "-") put(zoomWindow(win, 1 / 0.6, moment));
		else if (e.key === "Escape") {
			if (head != null) onHead(null);
			else onSelect(null);
		}
	};

	const bins = useBins(clips, earliest, latest);
	const marks = ticks(win, width, width < 500 ? 68 : 92);
	const firstClip = tracks
		.flatMap((t) => t.clips)
		.find((c) => (c.end ?? now) >= win.from && c.start <= win.to);
	const headX = x(moment);

	return (
		<div
			className={dragging ? "tl dragging" : "tl"}
			ref={rootRef}
			onKeyDown={onKey}
			role="group"
			aria-label="Timeline of jobs. Arrow keys move between jobs, plus and minus zoom."
		>
			<div className="tl-ruler">
				<div className="tl-corner">{day(win.to > now ? now : win.to)}</div>
				<div
					className="tl-ticks"
					ref={laneRef}
					onPointerDown={(e) => {
						e.currentTarget.setPointerCapture(e.pointerId);
						scrub(e);
					}}
					onPointerMove={(e) => e.buttons === 1 && scrub(e)}
					title="Drag to look back in time"
				>
					{marks.map(({ t, day: midnight }) => (
						<span key={t} style={{ left: x(t) }} className={midnight ? "day" : undefined}>
							{midnight ? day(t) : clock(t)}
						</span>
					))}
					{head != null && headX >= 0 && headX <= width && (
						<output className="tl-pill" style={{ left: Math.max(76, Math.min(width - 76, headX)) }}>
							<b>{clock(head, true)}</b> {runningAt(clips, head)} running
						</output>
					)}
				</div>
			</div>

			<div
				className="tl-body"
				ref={bodyRef}
				onPointerDown={startPan}
				onPointerMove={movePan}
				onPointerUp={endPan}
				onPointerCancel={endPan}
				onClickCapture={(e) => {
					if (!swallowClick.current) return;
					e.stopPropagation();
					e.preventDefault();
				}}
				onClick={(e) => {
					if (!(e.target as Element).closest("button, a")) onSelect(null);
				}}
			>
				{tracks.map((t) => {
					const h =
						t.id === WAITING
							? {
									id: WAITING,
									name: "Waiting",
									note: `${t.clips.length} ${t.clips.length === 1 ? "job" : "jobs"}`,
								}
							: (headOf.get(t.id) ?? { id: t.id, name: t.id || "Unknown", note: "Removed" });
					return (
						<TrackRow key={t.id} head={h} height={t.lanes * laneH + pad} waiting={t.id === WAITING}>
							{t.clips.map((c) => {
								const then = head == null ? { end: c.end ?? now, state: c.state } : clipAt(c, head);
								if (!then || then.end < win.from || c.start > win.to) return null;
								const left = Math.max(-6, x(c.start));
								const w = Math.max(3, Math.min(width + 6, x(then.end)) - left);
								return (
									<ClipBlock
										key={c.id}
										clip={c}
										state={then.state}
										left={left}
										top={pad / 2 + c.lane * laneH}
										width={w}
										height={laneH - 4}
										seconds={(then.end - c.start) / 1000}
										selected={c.id === selected}
										quiet={
											focusRun != null ? c.run.id !== focusRun : emphasis != null && !emphasis(c)
										}
										tabbable={c.id === (chosen ?? firstClip)?.id}
										showProject={t.id === WAITING || !headOf.get(t.id)?.icon}
										onClick={() => onSelect(c.id === selected ? null : c.id)}
										onHover={(px, py) =>
											setHover(
												px == null || drag.current?.moved ? null : { id: c.id, x: px, y: py! },
											)
										}
									/>
								);
							})}
						</TrackRow>
					);
				})}

				<svg className="tl-over" style={{ height: Math.max(height, bodyH) }} aria-hidden="true">
					{marks.map(({ t }) => (
						<line key={t} className="grid" x1={x(t)} x2={x(t)} y1="0" y2="100%" />
					))}
					{links.map(([a, b]) => {
						if (a.end == null || (head != null && b.start > head)) return null;
						const x1 = x(a.end);
						const x2 = x(b.start);
						const y1 = yOf(a) + (laneH - 4) / 2;
						const y2 = yOf(b) + (laneH - 4) / 2;
						const bend = Math.max(12, Math.min(40, Math.abs(x2 - x1) / 2));
						return (
							<path
								key={`${a.id}${b.id}`}
								className="link"
								d={`M${x1} ${y1}C${x1 + bend} ${y1} ${x2 - bend} ${y2} ${x2} ${y2}`}
							/>
						);
					})}
					{loadedFrom != null && x(loadedFrom) > 0 && (
						<rect className="gap" x="0" y="0" width={x(loadedFrom)} height="100%" />
					)}
					<line
						className={head == null ? "now" : "now past"}
						x1={headX}
						x2={headX}
						y1="0"
						y2="100%"
					/>
				</svg>
				{loadedFrom != null && x(loadedFrom) > 150 && (
					<p className="tl-gap" style={{ width: x(loadedFrom) }}>
						<Link to="/runs">See older runs</Link>
					</p>
				)}
			</div>

			<MiniMap
				bins={bins}
				from={earliest}
				to={latest}
				win={win}
				onWindow={put}
				reduceMotion={reduceMotion}
			/>

			{hovered && hover && (
				<ClipCard clip={hovered} x={hover.x} y={hover.y} now={now} root={rootRef.current} />
			)}
		</div>
	);
}

function TrackRow({
	head,
	height,
	waiting,
	children,
}: {
	head: TrackHead;
	height: number;
	waiting: boolean;
	children: ReactNode;
}) {
	const label = (
		<>
			{head.icon}
			<span>
				<b>{head.name}</b>
				{head.note && <small className={head.bad ? "bad" : undefined}>{head.note}</small>}
			</span>
		</>
	);
	return (
		<div
			className={`tl-track${head.off ? " off" : ""}${waiting ? " tl-waiting" : ""}`}
			style={{ height }}
		>
			{head.to ? (
				<Link className="tl-name" to={head.to} draggable={false}>
					{label}
				</Link>
			) : (
				<div className="tl-name">{label}</div>
			)}
			<div className="tl-lanes">{children}</div>
		</div>
	);
}

function ClipBlock({
	clip,
	state,
	left,
	top,
	width,
	height,
	seconds,
	selected,
	quiet,
	tabbable,
	showProject,
	onClick,
	onHover,
}: {
	clip: Clip;
	state: Clip["state"];
	left: number;
	top: number;
	width: number;
	height: number;
	seconds: number;
	selected: boolean;
	quiet: boolean;
	tabbable: boolean;
	showProject: boolean;
	onClick: () => void;
	onHover: (x: number | null, y?: number) => void;
}) {
	const cls = ["clip", state];
	if (selected) cls.push("sel");
	if (quiet) cls.push("quiet");
	const two = height >= 38;
	const word =
		state === "blocked" ? "Waiting" : state === "skipped" ? "Skipped" : STATE_WORD[state];
	return (
		<button
			type="button"
			className={cls.join(" ")}
			data-clip={clip.id}
			tabIndex={tabbable ? 0 : -1}
			aria-pressed={selected}
			aria-label={`${clip.job.name}, ${clip.run.project_slug}, ${word.toLowerCase()}, ${fmtSecs(seconds)}`}
			style={{ left, top, width, height }}
			onClick={onClick}
			onPointerEnter={(e) => e.pointerType === "mouse" && onHover(e.clientX, e.clientY)}
			onPointerMove={(e) =>
				e.pointerType === "mouse" && e.buttons === 0 && onHover(e.clientX, e.clientY)
			}
			onPointerLeave={() => onHover(null)}
		>
			{state === "failed" && width > 20 && (
				<svg className="clip-x" viewBox="0 0 12 12" aria-hidden="true">
					<path d="M3 3l6 6M9 3l-6 6" />
				</svg>
			)}
			{showProject && width > 44 && <ProjectTile slug={clip.run.project_slug} size={18} />}
			{width > 74 && (
				<span className="clip-text">
					<b>{clip.job.name}</b>
					{two && (
						<small>{showProject ? clip.run.project_slug : clip.job.runner_name || word}</small>
					)}
				</span>
			)}
			{width > 190 && <time>{fmtSecs(seconds)}</time>}
		</button>
	);
}

function ClipCard({
	clip,
	x,
	y,
	now,
	root,
}: {
	clip: Clip;
	x: number;
	y: number;
	now: number;
	root: HTMLElement | null;
}) {
	const box = root?.getBoundingClientRect();
	if (!box) return null;
	const left = Math.max(8, Math.min(x - box.left + 14, box.width - 316));
	const below = y - box.top + 18;
	const flip = below + 150 > box.height;
	return (
		<div
			className="tl-card"
			style={flip ? { left, bottom: box.height - (y - box.top) + 14 } : { left, top: below }}
			role="presentation"
		>
			<ClipFacts clip={clip} now={now} />
		</div>
	);
}

/** What a job is, in three lines: for the card that follows the pointer. */
export function ClipFacts({ clip, now }: { clip: Clip; now: number }) {
	const { run, job } = clip;
	const secs = ((clip.end ?? now) - clip.start) / 1000;
	const state = clip.state === "blocked" || clip.state === "skipped" ? "queued" : clip.state;
	return (
		<>
			<b>{run.commit_message?.split("\n")[0] || `${run.workflow_name} #${run.run_number}`}</b>
			<p>
				<span>{run.project_slug}</span>
				<span>{refName(run.ref)}</span>
				<span>
					{run.workflow_name} #{run.run_number}
				</span>
			</p>
			<p className="tl-card-job">
				<i className={`strip ${clip.state}`} aria-hidden="true" />
				<span>{job.name}</span>
				<span className={`state-word ${state}`}>
					{STATE_WORD[state]} {clip.waiting ? "for" : clip.end == null ? "for" : "in"}{" "}
					{fmtSecs(secs)}
				</span>
			</p>
			{runFanState(run) === "failed" && clip.state !== "failed" && (
				<p className="tl-card-note">Another job in this run failed.</p>
			)}
		</>
	);
}

/** The whole day at a glance; drag the frame to move, its edges to zoom. */
export function MiniMap({
	bins,
	from,
	to,
	win,
	onWindow,
	reduceMotion,
}: {
	bins: { busy: number; failed: number }[];
	from: number;
	to: number;
	win: Window;
	onWindow: (w: Window) => void;
	reduceMotion: boolean;
}) {
	const ref = useRef<HTMLDivElement>(null);
	const grab = useRef<{ mode: "move" | "from" | "to"; t: number; win: Window } | null>(null);
	const total = to - from;
	const max = Math.max(1, ...bins.map((b) => b.busy));
	const pct = (t: number) => Math.max(0, Math.min(100, ((t - from) / total) * 100));
	const timeAt = (e: PointerEvent) => {
		const box = ref.current!.getBoundingClientRect();
		return from + ((e.clientX - box.left) / box.width) * total;
	};
	const down = (e: PointerEvent<HTMLDivElement>) => {
		e.preventDefault();
		const t = timeAt(e);
		const part = (e.target as HTMLElement).dataset.part;
		let w = win;
		if (!part) {
			// Pressing outside the frame brings the frame there.
			const half = (win.to - win.from) / 2;
			w = { from: t - half, to: t + half };
			onWindow(w);
		}
		grab.current = { mode: part === "from" || part === "to" ? part : "move", t, win: w };
		e.currentTarget.setPointerCapture(e.pointerId);
	};
	const move = (e: PointerEvent) => {
		const g = grab.current;
		if (!g) return;
		const dt = timeAt(e) - g.t;
		const tight = 4 * MIN;
		if (g.mode === "move") onWindow({ from: g.win.from + dt, to: g.win.to + dt });
		else if (g.mode === "from")
			onWindow({ from: Math.min(g.win.from + dt, g.win.to - tight), to: g.win.to });
		else onWindow({ from: g.win.from, to: Math.max(g.win.to + dt, g.win.from + tight) });
	};
	const long = total > 1.5 * DAY;
	const labels = ticks({ from, to }, long ? 7 * 100 : 8 * 100, long ? 90 : 88);
	return (
		<div className="tl-mini">
			<div className="tl-corner">{long ? "Last 7 days" : "Last 24 hours"}</div>
			<div
				className="tl-mini-map"
				ref={ref}
				onPointerDown={down}
				onPointerMove={move}
				onPointerUp={() => (grab.current = null)}
				onPointerCancel={() => (grab.current = null)}
				aria-hidden="true"
			>
				<svg viewBox={`0 0 ${bins.length} 30`} preserveAspectRatio="none">
					{bins.map((b, i) => {
						const h = (b.busy / max) * 28;
						const f = (b.failed / max) * 28;
						return b.busy > 0 ? (
							<g key={i}>
								<rect x={i + 0.12} width="0.76" y={30 - h} height={Math.max(0.8, h)} />
								{f > 0 && <rect className="bad" x={i + 0.12} width="0.76" y={30 - f} height={f} />}
							</g>
						) : null;
					})}
				</svg>
				{labels.map(({ t }) => (
					<span key={t} style={{ left: `${pct(t)}%` }}>
						{long ? day(t) : clock(t)}
					</span>
				))}
				<div
					className={reduceMotion ? "tl-frame" : "tl-frame smooth"}
					data-part="move"
					style={{ left: `${pct(win.from)}%`, right: `${100 - pct(win.to)}%` }}
				>
					<i data-part="from" />
					<i data-part="to" />
				</div>
			</div>
		</div>
	);
}
