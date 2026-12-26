import {
	useEffect,
	useMemo,
	useRef,
	useState,
	type KeyboardEvent,
	type PointerEvent,
	type ReactNode,
} from "react";
import { useNavigate } from "react-router-dom";
import { monogram, colorIndex } from "../../lib/project-color";
import { lerp } from "../../lib/stage/math";
import { Stage, type Box, type Camera, type Look, type Rgb } from "../../lib/stage/stage";
import {
	buildTracks,
	DAY,
	MIN_SPAN,
	runLinks,
	ticks,
	type Clip,
	type Track,
} from "../../lib/timeline";
import type { Step } from "../../lib/types";
import type { TrackHead } from "../timeline/timeline";
import {
	BELT,
	BLOCK,
	depthOf,
	MACHINE,
	placesOf,
	rowsOf,
	segmentsOf,
	TRAIL,
	TRAY,
	type Place,
	type Row,
} from "./layout";

export interface FloorProps {
	clips: Clip[];
	heads: TrackHead[];
	trackOf: (c: Clip) => string;
	now: number;
	/** The moment at the machines; null follows the clock. */
	at: number | null;
	span: number;
	onMove: (at: number | null) => void;
	/** Let go while moving, in ms of time per ms; 0 when a hand lands. */
	onFling?: (speed: number) => void;
	onSpan: (span: number) => void;
	selected: string | null;
	onSelect: (id: string | null) => void;
	/** Steps of the selected job, once loaded. */
	steps: Step[];
	step: string | null;
	onStep?: (id: string) => void;
	/** Jobs that fail this sink into the belt. */
	lit: ((c: Clip) => boolean) | null;
	/** Jobs that need a person, flagged where they stand. */
	pins: Pin[];
	/** One machine seen from the side, for a wide and low frame. */
	solo?: boolean;
	reduceMotion: boolean;
	paused: boolean;
	card: (c: Clip) => ReactNode;
	/** No WebGL2 here: the caller shows the flat view. */
	onFail: () => void;
}

export interface Pin {
	job: string;
	text: string;
	tone: string;
}

interface Body {
	born: number;
	k: number;
	x: number;
	z: number;
	h: number;
	vh: number;
	lift: number;
	color: Rgb;
}

const HEIGHT: Record<string, number> = { failed: 1.75, live: 1.15, approval: 1.3, queued: 0.7 };

const clockText = (t: number) =>
	new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
const dayText = (t: number) =>
	new Date(t).toLocaleDateString([], { weekday: "short", day: "numeric" });

/** The machines, seen from above their front corner, with every job they made. */
export function Floor(props: FloorProps) {
	const { clips, heads, trackOf, selected, onSelect } = props;
	const root = useRef<HTMLDivElement>(null);
	const canvas = useRef<HTMLCanvasElement>(null);
	const marks = useRef<HTMLDivElement>(null);
	const arcs = useRef<SVGPathElement>(null);
	const pins = useRef<HTMLDivElement>(null);
	const card = useRef<HTMLDivElement>(null);
	const engine = useRef<Engine | null>(null);
	const [hover, setHover] = useState<string | null>(null);
	const [grabbing, setGrabbing] = useState(false);
	const navigate = useNavigate();

	const { tracks, waiting } = useMemo(() => {
		const ran = clips.filter((c) => !c.waiting);
		return {
			tracks: buildTracks(
				ran,
				heads.map((h) => h.id),
				trackOf,
			),
			waiting: clips.filter((c) => c.waiting),
		};
	}, [clips, heads, trackOf]);

	const scene = useRef<Scene>(null!);
	scene.current = { ...props, tracks, waiting, hover };

	const { onFail } = props;
	useEffect(() => {
		let e: Engine;
		try {
			e = new Engine(canvas.current!, scene, {
				marks: marks.current!,
				arcs: arcs.current!,
				pins: pins.current!,
				card,
			});
		} catch {
			onFail();
			return;
		}
		engine.current = e;
		return () => {
			engine.current = null;
			e.stop();
		};
	}, [onFail]);
	// Anything new from React is a reason to draw.
	useEffect(() => engine.current?.wake());

	// ---- hands on the floor
	const grab = useRef<{
		x: number;
		z: number;
		at: number;
		pan: number;
		px: number;
		py: number;
		moved: boolean;
		last: { t: number; at: number }[];
	} | null>(null);
	const local = (e: { clientX: number; clientY: number }) => {
		const box = canvas.current!.getBoundingClientRect();
		return [e.clientX - box.left, e.clientY - box.top] as const;
	};
	const down = (e: PointerEvent<HTMLCanvasElement>) => {
		const g = engine.current?.stage.ground(...local(e));
		if (e.button !== 0) return;
		props.onFling?.(0);
		grab.current = {
			x: g?.x ?? 0,
			z: g?.z ?? 0,
			at: props.at ?? Date.now(),
			pan: engine.current?.pan ?? 0,
			px: e.clientX,
			py: e.clientY,
			moved: false,
			last: [],
		};
		e.currentTarget.setPointerCapture(e.pointerId);
	};
	const move = (e: PointerEvent<HTMLCanvasElement>) => {
		const en = engine.current;
		if (!en) return;
		const g = grab.current;
		const [px, py] = local(e);
		if (!g) {
			if (e.pointerType !== "touch") setHover(en.stage.pick(px, py));
			en.look(px / en.stage.width - 0.5, py / en.stage.height - 0.5);
			return;
		}
		if (!g.moved && Math.hypot(e.clientX - g.px, e.clientY - g.py) < 5) return;
		if (!g.moved) {
			g.moved = true;
			setGrabbing(true);
			setHover(null);
		}
		// Pixels to belt length at the depth of the machines: steady, unlike
		// following the ground point, which runs away near the horizon.
		const dx = e.clientX - g.px;
		const dy = e.clientY - g.py;
		const unit = en.pixel();
		const at = g.at - ((dx * 0.9 + dy * 0.35) * unit * props.span) / BELT;
		g.last.push({ t: performance.now(), at });
		if (g.last.length > 6) g.last.shift();
		en.panTo(g.pan + (dy - dx * 0.2) * unit);
		props.onMove(clampMoment(at));
	};
	const up = () => {
		const g = grab.current;
		grab.current = null;
		setGrabbing(false);
		if (!g) return;
		if (g.moved) {
			const a = g.last[0];
			const b = g.last.at(-1);
			if (a && b && b.t > a.t && performance.now() - b.t < 60 && !props.reduceMotion)
				props.onFling?.((b.at - a.at) / (b.t - a.t));
			return;
		}
		const [kind, id = "", part] = (hover ?? pickAt(g)).split("\n");
		if (kind === "job") {
			if (part != null && id === selected) {
				const s = props.steps[Number(part)];
				if (s) props.onStep?.(s.id);
			} else onSelect(id === selected ? null : id);
		} else if (kind === "row") {
			const to = heads.find((h) => h.id === id)?.to;
			if (to) void navigate(to);
		} else onSelect(null);
	};
	const pickAt = (g: { px: number; py: number }) =>
		engine.current?.stage.pick(...local({ clientX: g.px, clientY: g.py })) ?? "";

	const { span, onSpan, solo } = props;
	useEffect(() => {
		const el = canvas.current!;
		const wheel = (e: WheelEvent) => {
			// In a pane that scrolls, a plain wheel belongs to the page.
			if (solo && !e.ctrlKey) return;
			e.preventDefault();
			onSpan(Math.min(7 * DAY, Math.max(MIN_SPAN, span * Math.exp(e.deltaY * 0.0012))));
		};
		el.addEventListener("wheel", wheel, { passive: false });
		return () => el.removeEventListener("wheel", wheel);
	}, [span, onSpan, solo]);

	const keys = (e: KeyboardEvent) => {
		const at = props.at ?? Date.now();
		if (e.key === "Escape" && selected) onSelect(null);
		else if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
			const list = clips.filter((c) => !props.lit || props.lit(c));
			const dir = e.key === "ArrowLeft" ? -1 : 1;
			const i = list.findIndex((c) => c.id === selected);
			const next = i < 0 ? list.at(-1) : list[i + dir];
			if (next) onSelect(next.id);
		} else if (e.key === "+" || e.key === "=") onSpan(Math.max(MIN_SPAN, span / 1.5));
		else if (e.key === "-") onSpan(Math.min(7 * DAY, span * 1.5));
		else if (e.key === "PageUp") props.onMove(clampMoment(at - span / 2));
		else if (e.key === "PageDown") props.onMove(clampMoment(at + span / 2));
		else return;
		e.preventDefault();
	};

	const [kind, id] = (hover ?? "").split("\n");
	const over = kind === "job" && id !== selected ? clips.find((c) => c.id === id) : undefined;
	const machine = kind === "row" ? heads.find((h) => h.id === id) : undefined;
	return (
		<div className={grabbing ? "floor grabbing" : "floor"} ref={root}>
			<canvas
				ref={canvas}
				tabIndex={0}
				role="application"
				aria-label="Jobs on their runners. Left and right arrows move between jobs, Page Up and Page Down move through time, plus and minus zoom. The flat view lists the same jobs as buttons."
				style={{ cursor: grabbing ? "grabbing" : hover ? "pointer" : "grab" }}
				onPointerDown={down}
				onPointerMove={move}
				onPointerUp={up}
				onPointerCancel={() => {
					grab.current = null;
					setGrabbing(false);
				}}
				onPointerLeave={() => setHover(null)}
				onKeyDown={keys}
			/>
			<svg className="floor-arcs" aria-hidden="true">
				<path ref={arcs} />
			</svg>
			<div className="floor-marks" ref={marks} aria-hidden="true" />
			<div className="floor-pins" ref={pins}>
				{props.pins.map((p) => (
					<button
						key={p.job}
						type="button"
						className={p.tone}
						data-job={p.job}
						onClick={() => onSelect(p.job)}
					>
						{p.text}
					</button>
				))}
			</div>
			<div className="tl-card floor-card" ref={card} hidden={!over && !machine}>
				{over && props.card(over)}
				{machine && (
					<>
						<b>{machine.name}</b>
						{machine.note && <p>{machine.note}</p>}
					</>
				)}
			</div>
		</div>
	);
}

/** Nothing later than now, nothing older than a week. */
export const clampMoment = (t: number): number | null => {
	const now = Date.now();
	return t >= now ? null : Math.max(t, now - 7 * DAY);
};

type Scene = FloorProps & { tracks: Track[]; waiting: Clip[]; hover: string | null };

interface Paint {
	look: Look;
	tray: Rgb;
	block: Rgb;
	text: string;
	machine: Rgb;
	idle: Rgb;
	state: Record<string, Rgb>;
	projects: string[];
}

const hex = (s: string): Rgb => {
	const n = Number.parseInt(s.trim().slice(1), 16);
	return [((n >> 16) & 255) / 255, ((n >> 8) & 255) / 255, (n & 255) / 255];
};
const mix = (a: Rgb, b: Rgb, k: number): Rgb => [
	lerp(a[0], b[0], k),
	lerp(a[1], b[1], k),
	lerp(a[2], b[2], k),
];

function paintFor(dark: boolean): Paint {
	const css = getComputedStyle(document.documentElement);
	const v = (name: string) => css.getPropertyValue(name);
	return {
		look: {
			sky: hex(v("--page")),
			floor: dark ? hex("#17171a") : hex("#f4f4f6"),
			line: dark ? hex("#2b2b31") : hex("#d9d9df"),
			night: dark ? 1 : 0,
		},
		tray: dark ? hex("#222227") : hex("#e3e3e8"),
		block: dark ? hex("#6b6b78") : hex("#ffffff"),
		text: dark ? "#f3f3f5" : "#131316",
		machine: dark ? hex("#3d3d46") : hex("#1d1d21"),
		idle: dark ? hex("#26262b") : hex("#b9b9c1"),
		state: {
			live: hex(v("--run")),
			failed: hex(v("--fail-fill")),
			approval: hex(v("--ask")),
			queued: dark ? hex("#2c2c32") : hex("#d2d2d9"),
			cancelled: dark ? hex("#35353c") : hex("#c9c9d1"),
		},
		projects: Array.from({ length: 8 }, (_, i) => v(`--p${i + 1}`).trim()),
	};
}

/** Elements of the page that are placed over the scene. */
interface Page {
	marks: HTMLElement;
	arcs: SVGPathElement;
	pins: HTMLElement;
	card: { current: HTMLElement | null };
}

const ease = (dt: number, speed: number) => 1 - Math.exp(-dt * speed);

/** Owns the canvas: eases what is on the floor towards what React last asked for. */
class Engine {
	readonly stage: Stage;
	pan = 0;
	private panGoal = 0;
	private canvas: HTMLCanvasElement;
	private scene: { current: Scene };
	private page: Page;
	private bodies = new Map<string, Body>();
	private rowZ = new Map<string, { z: number; d: number; busy: number }>();
	private places: Place[] = [];
	private cam: Camera | null = null;
	private sway: [number, number] = [0, 0];
	private swayGoal: [number, number] = [0, 0];
	private split = 0;
	private splitId = "";
	private raf = 0;
	private timer: ReturnType<typeof setTimeout> | undefined;
	private last = 0;
	private born = 0;
	private paint: Paint | null = null;
	private dark: boolean | null = null;
	private watch: ResizeObserver;
	private stopped = false;

	constructor(canvas: HTMLCanvasElement, scene: { current: Scene }, page: Page) {
		this.canvas = canvas;
		this.stage = new Stage(canvas);
		this.scene = scene;
		this.page = page;
		this.watch = new ResizeObserver(() => this.wake());
		this.watch.observe(canvas);
		document.addEventListener("visibilitychange", this.wake);
		// Labels are drawn with the page font, so wait for it.
		void document.fonts.load("700 20px Archivo").then(() => {
			this.stage.atlas.clear();
			this.wake();
		});
		this.wake();
	}

	wake = (): void => {
		if (this.stopped || this.raf) return;
		clearTimeout(this.timer);
		this.raf = requestAnimationFrame(this.frame);
	};

	stop(): void {
		this.stopped = true;
		cancelAnimationFrame(this.raf);
		clearTimeout(this.timer);
		this.watch.disconnect();
		document.removeEventListener("visibilitychange", this.wake);
		this.page.marks.replaceChildren();
		// Strict mode mounts twice on one canvas, so leave its context alone there.
		if (!this.canvas.isConnected) this.stage.dispose();
	}

	look(x: number, y: number): void {
		this.swayGoal = [x, y];
		this.wake();
	}
	panTo(p: number): void {
		this.panGoal = p;
		this.wake();
	}
	/** World length of one pixel where the camera looks. */
	pixel(): number {
		return ((this.cam?.dist ?? 40) * 0.47) / this.stage.height;
	}

	private frame = (t: number): void => {
		this.raf = 0;
		if (this.stopped || document.hidden) return;
		const s = this.scene.current;
		const box = this.canvas.getBoundingClientRect();
		if (box.width < 2) return;
		this.stage.resize(box.width, box.height, Math.min(devicePixelRatio || 1, 2));
		const dt = Math.min(0.05, (t - (this.last || t - 16)) / 1000);
		this.last = t;
		const snap = s.reduceMotion || matchMedia("(prefers-reduced-motion: reduce)").matches;
		const k = (speed: number) => (snap ? 1 : ease(dt, speed));
		let busy = false;
		const near = (a: number, b: number, e = 0.004) => {
			if (Math.abs(a - b) > e) busy = true;
		};

		const dark = document.documentElement.dataset.theme === "ink";
		if (dark !== this.dark || !this.paint) {
			this.dark = dark;
			this.paint = paintFor(dark);
		}
		const paint = this.paint;

		const live = s.at == null;
		const moment = s.at ?? (s.paused ? s.now : Date.now());
		const rows = rowsOf(s.tracks, moment, s.span);
		const depth = depthOf(rows);
		this.places = placesOf(rows, s.waiting, moment, s.span, live);
		const pickedPlace = s.selected ? this.places.find((p) => p.clip.id === s.selected) : undefined;
		const pickedRun = pickedPlace?.clip.run.id;

		const boxes: Box[] = [];
		const heads = new Map(s.heads.map((h) => [h.id, h]));
		const running = new Map<string, number>();
		for (const p of this.places)
			if (!p.waiting && p.state === "live") {
				const id = s.trackOf(p.clip);
				running.set(id, (running.get(id) ?? 0) + 1);
			}

		// ---- machines and their belts
		const seen = new Set<string>();
		for (const row of rows) {
			seen.add(row.id);
			let r = this.rowZ.get(row.id);
			if (!r) this.rowZ.set(row.id, (r = { z: row.z, d: row.depth, busy: 0 }));
			r.z = lerp(r.z, row.z, k(9));
			r.d = lerp(r.d, row.depth, k(9));
			const n = running.get(row.id) ?? 0;
			r.busy = lerp(r.busy, n > 0 ? 1 : 0, k(8));
			near(r.z, row.z);
			near(r.busy, n > 0 ? 1 : 0);
			this.machine(boxes, paint, row, r, heads.get(row.id), n, s.hover === `row\n${row.id}`);
		}
		for (const id of this.rowZ.keys()) if (!seen.has(id)) this.rowZ.delete(id);

		// ---- jobs
		if (!this.born && this.places.length > 0) this.born = t;
		if (this.splitId !== (s.selected ?? "")) {
			this.splitId = s.selected ?? "";
			this.split = 0;
		}
		const cuts = pickedPlace && s.steps.length > 1 && !pickedPlace.waiting ? 1 : 0;
		this.split = lerp(this.split, cuts, k(7));
		near(this.split, cuts);
		const alive = new Set<string>();
		for (const p of this.places) {
			const { clip } = p;
			alive.add(clip.id);
			let b = this.bodies.get(clip.id);
			if (!b) {
				const wave = t - this.born < 1500 ? -p.x * 14 + -p.z * 26 : 0;
				b = {
					born: t + Math.max(0, wave),
					k: p.waiting ? 0 : 1,
					x: p.x,
					z: p.z,
					h: 0,
					vh: 0,
					lift: 0,
					color: paint.tray,
				};
				this.bodies.set(clip.id, b);
			}
			const picked = clip.id === s.selected;
			const over = s.hover?.startsWith(`job\n${clip.id}`) ?? false;
			const shown = pickedRun ? clip.run.id === pickedRun : s.lit ? s.lit(clip) : true;
			const goal = t < b.born ? 0 : shown ? (HEIGHT[p.state] ?? 0.62) : 0.1;
			if (snap) {
				b.h = goal;
				b.vh = 0;
			} else {
				b.vh += ((goal - b.h) * 190 - b.vh * 19) * dt;
				b.h = Math.max(0, b.h + b.vh * dt);
			}
			near(b.h, goal);
			if (t < b.born) busy = true;
			const kGoal = p.waiting ? 0 : 1;
			b.k = lerp(b.k, kGoal, k(5));
			near(b.k, kGoal);
			// Along time a block must follow the hand exactly; only its hop from
			// the queue onto the belt is eased.
			b.x = b.k > 0.995 ? p.x : lerp(b.x, p.x, k(6));
			b.z = lerp(b.z, p.z, k(9));
			near(b.z, p.z);
			const up = over && !picked ? 0.22 : 0;
			b.lift = lerp(b.lift, up, k(14));
			near(b.lift, up);
			const own = paint.state[p.state] ?? paint.block;
			b.color = mix(b.color, shown ? own : paint.tray, k(9));
			near(b.color[0], (shown ? own : paint.tray)[0], 0.01);
			if (b.h < 0.02) continue;

			const breath = p.state === "live" && !snap ? 0.5 + 0.5 * Math.sin(t / 420) : 0.5;
			const glow =
				p.state === "live" && shown
					? 0.75 + breath * 0.25
					: p.state === "failed" && shown
						? 0.4
						: 0;
			const hop = Math.sin(Math.PI * Math.min(1, Math.max(0, b.k))) * (b.k < 0.995 ? 2 : 0);
			const base: Box = {
				id: `job\n${clip.id}`,
				x: b.x,
				y: (p.waiting ? 0 : TRAY) + b.lift + hop,
				z: b.z,
				w: p.w,
				h: b.h,
				d: BLOCK,
				color: b.color,
				glow,
			};
			if (picked && this.split > 0.01) {
				this.steps(boxes, paint, base, p, s, moment);
				continue;
			}
			if (shown && b.h > 0.4) {
				base.label = {
					text: clip.job.name,
					ink:
						p.state === "failed" || p.state === "approval"
							? "#ffffff"
							: p.state === "live"
								? "#131316"
								: paint.text,
					tile: {
						letters: monogram(clip.run.project_slug),
						color: paint.projects[colorIndex(clip.run.project_slug) - 1] ?? "#666",
					},
					size: 0.56,
				};
			}
			boxes.push(base);
		}
		for (const id of this.bodies.keys()) if (!alive.has(id)) this.bodies.delete(id);

		// ---- camera
		const goal = this.camera(depth, pickedPlace, s.solo);
		const c = (this.cam ??= { ...goal, dist: goal.dist * (snap ? 1 : 1.22) });
		const q = k(4.2);
		c.target = [
			lerp(c.target[0], goal.target[0], q),
			lerp(c.target[1], goal.target[1], q),
			lerp(c.target[2], goal.target[2], q),
		];
		c.yaw = lerp(c.yaw, goal.yaw, q);
		c.pitch = lerp(c.pitch, goal.pitch, q);
		c.dist = lerp(c.dist, goal.dist, q);
		c.shift = [lerp(c.shift[0], goal.shift[0], q), lerp(c.shift[1], goal.shift[1], q)];
		for (let i = 0; i < 3; i++) near(c.target[i]!, goal.target[i]!, 0.01);
		near(c.dist, goal.dist, 0.02);
		const limit = Math.max(0, depth - 9);
		this.panGoal = Math.min(limit, Math.max(0, this.panGoal));
		this.pan = lerp(this.pan, this.panGoal, k(12));
		near(this.pan, this.panGoal, 0.01);
		if (snap) this.swayGoal = [0, 0];
		this.sway = [
			lerp(this.sway[0], this.swayGoal[0], k(5)),
			lerp(this.sway[1], this.swayGoal[1], k(5)),
		];
		near(this.sway[0], this.swayGoal[0], 0.003);
		near(this.sway[1], this.swayGoal[1], 0.003);

		const lines = ticks(
			{ from: moment - s.span * TRAIL, to: moment },
			Math.min(this.stage.width, 1300) * TRAIL * 0.8,
			96,
		);
		const xOf = (time: number) => ((time - moment) / s.span) * BELT;
		this.stage.draw(
			boxes,
			{ ...c, yaw: c.yaw + this.sway[0] * 0.09, pitch: c.pitch + this.sway[1] * 0.05 },
			paint.look,
			lines.map((l) => xOf(l.t)),
			BELT * 0.62,
		);
		this.overlay(
			lines.map((l) => ({ x: xOf(l.t), text: l.day ? dayText(l.t) : clockText(l.t) })),
			s,
			pickedPlace,
		);

		if (busy) this.wake();
		else if (!s.paused) {
			// Something is running: keep it breathing, gently. Otherwise just keep time.
			const wait = live && running.size > 0 && !snap ? 50 : 1000;
			clearTimeout(this.timer);
			this.timer = setTimeout(this.wake, wait);
		}
	};

	private camera(depth: number, picked: Place | undefined, solo?: boolean): Camera {
		const { width, height } = this.stage;
		const aspect = width / height;
		const tall = aspect < 1.2;
		if (picked)
			return {
				target: [picked.x + (picked.waiting ? 0 : 0.6), 0.6, picked.z],
				yaw: 0.42,
				pitch: 0.62,
				dist: Math.min(34, Math.max(tall ? 20 : 15, picked.w * (tall ? 2.6 : 1.7))),
				shift: [0, 0],
			};
		if (solo) {
			// As much belt as the frame is wide, the machine at its right end.
			const dist = Math.max(17, 13 + depth * 1.5);
			const half = dist * 0.234 * aspect;
			return {
				target: [MACHINE + 0.8 - half * 0.88, 0.2, -depth / 2],
				yaw: 0.26,
				pitch: 0.56,
				dist,
				shift: [0, 0],
			};
		}
		const d = Math.min(depth, 13);
		return {
			target: [tall ? -2 : -5.5, 0, -d * 0.5 - this.panGoal],
			yaw: tall ? 0.86 : 1.02,
			pitch: tall ? 0.56 : 0.44,
			dist: tall ? 44 : 29 + d * 1.05,
			// The words take the left; the narrower the window, the larger their share.
			shift: tall ? [0.14, 0] : [0.36 + Math.max(0, 1300 - width) * 0.0003, -0.2],
		};
	}

	private machine(
		boxes: Box[],
		paint: Paint,
		row: Row,
		at: { z: number; d: number; busy: number },
		head: TrackHead | undefined,
		running: number,
		over: boolean,
	): void {
		const long = BELT * TRAIL;
		const off = head?.off ?? false;
		boxes.push({
			x: -long / 2,
			y: 0,
			z: at.z,
			w: long,
			h: TRAY,
			d: at.d,
			color: paint.tray,
			round: 0.05,
		});
		const h = off ? 0.9 : 1.55 + (over ? 0.15 : 0);
		const id = `row\n${row.id}`;
		boxes.push({
			id,
			x: MACHINE / 2 + 0.06,
			y: 0,
			z: at.z,
			w: MACHINE,
			h,
			d: at.d + 0.1,
			color: off ? paint.idle : paint.machine,
			round: 0.16,
			label: {
				text: head?.name ?? row.id,
				ink: off ? paint.text : "#ffffff",
				size: 0.56,
				inset: 0.26,
				bold: true,
			},
		});
		// A lit mouth while something is coming out.
		if (at.busy > 0.02)
			boxes.push({
				x: 0.05,
				y: TRAY,
				z: at.z,
				w: 0.16,
				h: 1.15,
				d: at.d - 0.12,
				color: mix(paint.machine, paint.state.live!, at.busy),
				glow: at.busy,
				round: 0.05,
			});
		const slots = Math.min(16, head?.slots ?? 0);
		if (off || slots === 0) return;
		const per = Math.max(1, Math.floor((at.d - 0.1) / 0.36));
		for (let i = 0; i < slots; i++)
			boxes.push({
				x: MACHINE - 0.3 - Math.floor(i / per) * 0.36,
				y: h - 0.04,
				z: at.z + at.d / 2 - 0.22 - (i % per) * 0.36,
				w: 0.24,
				h: 0.12,
				d: 0.24,
				color: i < running ? paint.state.live! : mix(paint.machine, [1, 1, 1], 0.22),
				glow: i < running ? 1 : 0,
				round: 0.04,
			});
	}

	private steps(boxes: Box[], paint: Paint, base: Box, p: Place, s: Scene, moment: number): void {
		const list = s.steps;
		const secs = list.map((x) =>
			x.started_at
				? Math.max(
						0,
						(x.completed_at ? Date.parse(x.completed_at) : moment) - Date.parse(x.started_at),
					) / 1000
				: 0,
		);
		const whole = segmentsOf(secs, base.w, 0);
		const cut = segmentsOf(secs, base.w, 0.12);
		cut.forEach((seg, i) => {
			const st = list[i]!;
			const bad = st.conclusion === "failure";
			const on = st.status === "in_progress" || st.status === "running";
			const sel = st.id === s.step;
			const flat = !st.started_at;
			const own = bad ? paint.state.failed! : on ? paint.state.live! : paint.block;
			const h = bad ? 2.1 : flat ? 0.3 : 0.85;
			const id = `job\n${p.clip.id}\n${i}`;
			boxes.push({
				...base,
				id,
				x: base.x + lerp(whole[i]!.x, seg.x, this.split),
				y: base.y + this.split * (sel ? 0.5 : 0.12) + (s.hover === id ? 0.2 : 0),
				w: seg.w,
				h: lerp(base.h, h, this.split),
				color: mix(base.color, own, this.split),
				glow: bad ? 0.4 : on ? 0.9 : 0,
				label: {
					text: st.name,
					ink: bad ? "#ffffff" : on ? "#131316" : paint.text,
					size: 0.42,
					inset: 0.1,
				},
			});
		});
	}

	/** Words and lines that belong to the page rather than the scene. */
	private overlay(lines: { x: number; text: string }[], s: Scene, picked: Place | undefined): void {
		const { stage } = this;
		const { marks, arcs, pins, card: el } = this.page;
		while (marks.childElementCount < lines.length) marks.append(document.createElement("span"));
		Array.from(marks.children as HTMLCollectionOf<HTMLElement>).forEach((el, i) => {
			const l = lines[i];
			const p = l && stage.project(l.x, 0, 1.1);
			const show = p && p.front && l.x > -BELT * 1.05 && l.x < -0.6 && !picked;
			el.style.opacity = show ? String(Math.min(1, (l.x + BELT * 1.05) / 9)) : "0";
			if (!show) return;
			if (el.textContent !== l.text) el.textContent = l.text;
			el.style.transform = `translate(${p.x.toFixed(1)}px,${p.y.toFixed(1)}px)`;
		});

		let d = "";
		if (picked) {
			const by = new Map(this.places.map((p) => [p.clip.id, p]));
			for (const [a, b] of runLinks(
				this.places.map((p) => p.clip),
				picked.clip.run.id,
			)) {
				const pa = by.get(a.id)!;
				const pb = by.get(b.id)!;
				const ha = (this.bodies.get(a.id)?.h ?? 0.6) + TRAY;
				const hb = (this.bodies.get(b.id)?.h ?? 0.6) + TRAY;
				const p = stage.project(pa.x + pa.w / 2 - 0.1, ha, pa.z);
				const q = stage.project(pb.x - pb.w / 2 + 0.1, hb, pb.z);
				if (!p.front || !q.front) continue;
				const rise = 34 + Math.hypot(p.x - q.x, p.y - q.y) * 0.22;
				d += `M${p.x.toFixed(1)} ${p.y.toFixed(1)}C${p.x.toFixed(1)} ${(p.y - rise).toFixed(1)} ${q.x.toFixed(1)} ${(q.y - rise).toFixed(1)} ${q.x.toFixed(1)} ${q.y.toFixed(1)}`;
			}
		}
		if (arcs.getAttribute("d") !== d) arcs.setAttribute("d", d);

		for (const pin of pins.children as HTMLCollectionOf<HTMLElement>) {
			const place = this.places.find((p) => p.clip.id === pin.dataset.job);
			const tall = place ? (this.bodies.get(place.clip.id)?.h ?? 0) : 0;
			const at = place && stage.project(place.x, tall + TRAY, place.z);
			const show = at && !picked && tall > 0.5 && place.x > -BELT * 1.1;
			pin.style.visibility = show ? "visible" : "hidden";
			if (show)
				pin.style.transform = `translate(${at.x.toFixed(1)}px,${at.y.toFixed(1)}px) translate(-50%,-100%)`;
		}

		if (el.current && s.hover) {
			const [kind, id] = s.hover.split("\n");
			const place = kind === "job" ? this.places.find((p) => p.clip.id === id) : undefined;
			const row = kind === "row" ? this.rowZ.get(id ?? "") : undefined;
			const at = place
				? stage.project(place.x, (this.bodies.get(place.clip.id)?.h ?? 1) + 0.5, place.z)
				: row
					? stage.project(MACHINE / 2, 1.9, row.z)
					: null;
			if (at) {
				const x = Math.min(stage.width - 170, Math.max(170, at.x));
				const flip = at.y < 190;
				el.current.style.transform = `translate(${x.toFixed(1)}px,${at.y.toFixed(1)}px) translate(-50%,${flip ? "26px" : "calc(-100% - 10px)"})`;
			}
		}
	}
}
