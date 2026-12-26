// Where everything stands on the floor. Time runs along x: the machines are at
// x = 0 and a job slides away from them as it ages. Runners stand along z, the
// first one nearest the viewer. All of it is pure; floor.tsx animates towards it.
import { clipAt, lanesIn, type Clip, type Track } from "../../lib/timeline";
import type { FanJobState } from "../../lib/fan-adapter";

/** Length of the belt that shows one span of time. */
export const BELT = 30;
export const LANE = 1.2;
export const BLOCK = 0.94;
export const GAP = 0.6;
export const TRAY = 0.14;
export const MACHINE = 4.2;
/** The belt keeps going this many spans before it is lost in the haze. */
export const TRAIL = 1.5;
const WAIT_W = 4;
const WAIT_X = MACHINE + 0.9;

export interface Row {
	id: string;
	z: number;
	depth: number;
	lanes: number;
	track: Track;
}

export interface Place {
	clip: Clip;
	state: FanJobState;
	/** True while the job stands in front of the machines instead of on a belt. */
	waiting: boolean;
	x: number;
	z: number;
	w: number;
}

/** Rows as deep as the busiest moment on screen needs, front to back. */
export function rowsOf(tracks: Track[], at: number, span: number): Row[] {
	let front = 0;
	return tracks.map((track) => {
		const lanes = Math.max(1, lanesIn(track, { from: at - span, to: at }, at));
		const depth = lanes * LANE;
		const row = { id: track.id, track, lanes, depth, z: front - depth / 2 };
		front -= depth + GAP;
		return row;
	});
}

export const depthOf = (rows: Row[]): number => {
	const last = rows.at(-1);
	return last ? last.depth / 2 - last.z : 0;
};

const queuedAt = (c: Clip): number => {
	const t = Date.parse(c.job.queued_at ?? "");
	return Number.isNaN(t) ? c.start : t;
};

/** Jobs that exist at `at` and are close enough to see. */
export function placesOf(
	rows: Row[],
	waiting: Clip[],
	at: number,
	span: number,
	live: boolean,
): Place[] {
	const out: Place[] = [];
	const line: Clip[] = waiting.filter((c) => c.start <= at);
	for (const row of rows) {
		for (const clip of row.track.clips) {
			const now = clipAt(clip, at);
			if (!now) {
				// Looking back: it was still in the queue at this moment.
				if (!live && queuedAt(clip) <= at) line.push(clip);
				continue;
			}
			const from = Math.max(clip.start, at - span * TRAIL);
			if (now.end < from) continue;
			const x0 = ((from - at) / span) * BELT;
			const x1 = ((now.end - at) / span) * BELT;
			const w = Math.max(0.3, x1 - x0 - 0.06);
			out.push({
				clip,
				state: now.state,
				waiting: false,
				x: Math.min(x0 + w / 2, -w / 2),
				w,
				z: row.z + row.depth / 2 - (Math.min(clip.lane, row.lanes - 1) + 0.5) * LANE,
			});
		}
	}
	// Approvals first: they stand nearest and wait for a person.
	line.sort(
		(a, b) => Number(b.state === "approval") - Number(a.state === "approval") || a.start - b.start,
	);
	const per = Math.max(3, Math.ceil(depthOf(rows) / 1.5));
	line.forEach((clip, i) => {
		out.push({
			clip,
			state: clip.waiting ? clip.state : "queued",
			waiting: true,
			x: WAIT_X + WAIT_W / 2 + Math.floor(i / per) * (WAIT_W + 0.5),
			w: WAIT_W,
			z: -BLOCK / 2 - (i % per) * 1.5,
		});
	});
	return out;
}

export interface Segment {
	/** Offset of the centre from the block's centre, and width. */
	x: number;
	w: number;
	index: number;
}

/** Cuts a block of width `w` into its steps, none thinner than `least`. */
export function segmentsOf(seconds: number[], w: number, gap = 0.08): Segment[] {
	const n = seconds.length;
	if (n === 0) return [];
	const room = w - gap * (n - 1);
	const least = Math.min(0.5, (room / n) * 0.6);
	const total = seconds.reduce((a, b) => a + b, 0) || 1;
	const spare = room - least * n;
	let x = -w / 2;
	return seconds.map((s, index) => {
		const width = least + spare * (total > 0 ? s / total : 1 / n);
		const seg = { x: x + width / 2, w: width, index };
		x += width + gap;
		return seg;
	});
}
