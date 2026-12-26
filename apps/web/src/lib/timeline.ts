// The home timeline: jobs become clips on tracks, packed into lanes. Everything
// here is pure so the component only has to draw it.
import { inferJobKind, jobFanState, type FanJobState, type FanKind } from "./fan-adapter";
import type { Job, Run } from "./types";

export const MIN = 60_000;
export const HOUR = 60 * MIN;
export const DAY = 24 * HOUR;

/** Tightest zoom the timeline allows. */
export const MIN_SPAN = 4 * MIN;

export const SPANS = [
	{ key: "15m", label: "15 min", ms: 15 * MIN },
	{ key: "30m", label: "30 min", ms: 30 * MIN },
	{ key: "1h", label: "1 hour", ms: HOUR },
	{ key: "6h", label: "6 hours", ms: 6 * HOUR },
	{ key: "24h", label: "24 hours", ms: DAY },
	{ key: "7d", label: "7 days", ms: 7 * DAY },
] as const;

export interface Clip {
	id: string;
	run: Run;
	job: Job;
	kind: FanKind;
	state: FanJobState;
	/** Started, or queued for a job no runner has taken yet. */
	start: number;
	/** null while the job is still going. */
	end: number | null;
	/** True when the job has not reached a runner. */
	waiting: boolean;
	lane: number;
}

export interface Track {
	id: string;
	lanes: number;
	clips: Clip[];
}

const at = (iso: string | null | undefined): number | null => {
	const t = iso ? Date.parse(iso) : Number.NaN;
	return Number.isNaN(t) ? null : t;
};

/** Jobs worth drawing: anything that ran, plus anything waiting on someone. */
export function toClips(runs: Run[], jobsByRun: Map<string, Job[]>): Clip[] {
	const out: Clip[] = [];
	for (const run of runs) {
		for (const job of jobsByRun.get(run.id) ?? []) {
			const state = jobFanState(job);
			const started = at(job.started_at);
			const waiting = started == null && (state === "queued" || state === "approval");
			const start = started ?? (waiting ? at(job.queued_at) : null);
			if (start == null) continue;
			const settled = state !== "live" && !waiting;
			out.push({
				id: job.id,
				run,
				job,
				kind: inferJobKind(job.job_key, job.name),
				state,
				start,
				end: settled ? (at(job.completed_at) ?? start) : null,
				waiting,
				lane: 0,
			});
		}
	}
	return out.sort((a, b) => a.start - b.start);
}

/** Puts overlapping clips on separate lanes; returns the number of lanes. */
export function packLanes(clips: Clip[]): number {
	const free: number[] = [];
	for (const c of clips) {
		let lane = free.findIndex((until) => until <= c.start);
		if (lane < 0) lane = free.length;
		free[lane] = c.end ?? Number.POSITIVE_INFINITY;
		c.lane = lane;
	}
	return Math.max(1, free.length);
}

/** One track per id, in the order given; ids that only appear on clips follow. */
export function buildTracks(clips: Clip[], ids: string[], idOf: (c: Clip) => string): Track[] {
	const byId = new Map<string, Clip[]>(ids.map((id) => [id, []]));
	for (const c of clips) {
		const id = idOf(c);
		const list = byId.get(id);
		if (list) list.push(c);
		else byId.set(id, [c]);
	}
	return [...byId].map(([id, list]) => ({ id, clips: list, lanes: packLanes(list) }));
}

/** How many lanes a track needs for the time on screen. */
export function lanesIn(track: Track, w: Window, now: number): number {
	let top = -1;
	for (const c of track.clips)
		if (c.lane > top && c.start <= w.to && (c.end ?? now) >= w.from) top = c.lane;
	return top + 1;
}

/** What a clip looked like at time t, or null if it had not started. */
export function clipAt(c: Clip, t: number): { end: number; state: FanJobState } | null {
	if (c.start > t) return null;
	if (c.end == null || c.end > t) return { end: t, state: c.waiting ? c.state : "live" };
	return { end: c.end, state: c.state };
}

export const runningAt = (clips: Clip[], t: number): number =>
	clips.filter((c) => !c.waiting && c.start <= t && (c.end == null || c.end > t)).length;

export interface Window {
	from: number;
	to: number;
}

/** Keeps a window inside [earliest, latest] without changing its length. */
export function clampWindow(w: Window, earliest: number, latest: number): Window {
	const span = Math.min(Math.max(w.to - w.from, MIN_SPAN), latest - earliest);
	const from = Math.min(Math.max(w.from, earliest), latest - span);
	return { from, to: from + span };
}

/** Scales a window around a fixed point, so what is under the cursor stays put. */
export function zoomWindow(w: Window, factor: number, around: number): Window {
	const span = Math.max(MIN_SPAN, (w.to - w.from) * factor);
	const share = (around - w.from) / (w.to - w.from);
	const from = around - span * share;
	return { from, to: from + span };
}

const STEPS = [1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440].map((m) => m * MIN);

/** Round clock times for the ruler, no closer than `gap` pixels. */
export function ticks(w: Window, width: number, gap = 88): { t: number; day: boolean }[] {
	const span = w.to - w.from;
	if (width <= 0 || span <= 0) return [];
	const step = STEPS.find((s) => (s / span) * width >= gap) ?? DAY;
	// Align to local midnight, not to the epoch.
	const base = new Date(w.from);
	base.setHours(0, 0, 0, 0);
	const out: { t: number; day: boolean }[] = [];
	let t = base.getTime() + Math.ceil((w.from - base.getTime()) / step) * step;
	for (; t <= w.to; t += step) {
		const d = new Date(t);
		out.push({ t, day: d.getHours() === 0 && d.getMinutes() === 0 });
	}
	return out;
}

/** Busy time per slice of the overview strip, with the failed share apart. */
export function density(
	clips: Clip[],
	w: Window,
	bins: number,
): { busy: number; failed: number }[] {
	const size = (w.to - w.from) / bins;
	const out = Array.from({ length: bins }, () => ({ busy: 0, failed: 0 }));
	for (const c of clips) {
		if (c.waiting) continue;
		const end = Math.min(c.end ?? w.to, w.to);
		if (end < w.from || c.start > w.to) continue;
		const first = Math.max(0, Math.floor((c.start - w.from) / size));
		const last = Math.min(bins - 1, Math.floor((end - w.from) / size));
		for (let i = first; i <= last; i++) {
			const a = w.from + i * size;
			const share = Math.max(0, Math.min(end, a + size) - Math.max(c.start, a)) / size;
			out[i]!.busy += share;
			if (c.state === "failed") out[i]!.failed += share;
		}
	}
	return out;
}

/** The shortest preset with enough going on to be worth looking at. */
export function bestSpan(clips: Clip[], now: number, want = 16): (typeof SPANS)[number] {
	return (
		SPANS.slice(1).find((s) => clips.filter((c) => (c.end ?? now) >= now - s.ms).length >= want) ??
		SPANS.at(-1)!
	);
}

/** Edges between the jobs of one run that are both on the timeline. */
export function runLinks(clips: Clip[], runId: string): [Clip, Clip][] {
	const mine = clips.filter((c) => c.run.id === runId);
	return mine.flatMap((to) =>
		mine
			.filter((from) => to.job.needs.some((n) => n === from.job.job_key || n === from.job.key))
			.map((from): [Clip, Clip] => [from, to]),
	);
}
