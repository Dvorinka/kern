import { describe, expect, it } from "vitest";
import { hitBox } from "../../lib/stage/math";
import { buildTracks, MIN, type Clip } from "../../lib/timeline";
import { BELT, depthOf, GAP, LANE, placesOf, rowsOf, segmentsOf } from "./layout";

const T0 = Date.parse("2026-12-26T10:00:00Z");
const NOW = T0 + 60 * MIN;
const SPAN = 30 * MIN;
const clip = (id: string, from: number, to: number | null, over: Partial<Clip> = {}): Clip =>
	({
		id,
		run: { id: "r", project_slug: "web" },
		job: {
			id,
			name: id,
			runner_name: "a",
			queued_at: new Date(T0 + (from - 2) * MIN).toISOString(),
		},
		kind: "test",
		state: to == null ? "live" : "done",
		start: T0 + from * MIN,
		end: to == null ? null : T0 + to * MIN,
		waiting: false,
		lane: 0,
		...over,
	}) as Clip;
const rows = (clips: Clip[], at = NOW) =>
	rowsOf(
		buildTracks(clips, ["a", "b"], (c) => c.job.runner_name),
		at,
		SPAN,
	);

describe("floor layout", () => {
	it("gives a runner as many lanes as it needs now, and stacks the next behind it", () => {
		const [a, b] = rows([clip("x", 40, 55), clip("y", 41, 50), clip("old", 1, 5)]);
		expect(a!.lanes).toBe(2);
		expect(b!.lanes).toBe(1);
		expect(a!.z).toBeCloseTo(-LANE);
		expect(b!.z).toBeCloseTo(-(2 * LANE + GAP + LANE / 2));
		expect(depthOf([a!, b!])).toBeCloseTo(3 * LANE + GAP);
		expect(depthOf([])).toBe(0);
	});

	it("puts the present at the machine and the past along the belt", () => {
		const list = [clip("live", 45, null), clip("done", 30, 45)];
		const by = new Map(placesOf(rows(list), [], NOW, SPAN, true).map((p) => [p.clip.id, p]));
		const live = by.get("live")!;
		expect(live.state).toBe("live");
		expect(live.x + live.w / 2).toBeCloseTo(0, 0);
		expect(live.w).toBeCloseTo(BELT / 2, 0);
		const done = by.get("done")!;
		expect(done.x - done.w / 2).toBeCloseTo(-BELT, 0);
	});

	it("shows an earlier moment as it was then", () => {
		const list = [clip("a1", 30, 50), clip("later", 41, 44)];
		const at = T0 + 40 * MIN;
		const places = placesOf(rows(list, at), [], at, SPAN, false);
		expect(places.find((p) => p.clip.id === "a1")!.state).toBe("live");
		// Queued at minute 39, started at 41.
		expect(places.find((p) => p.clip.id === "later")).toMatchObject({
			waiting: true,
			state: "queued",
		});
	});

	it("leaves out what is long gone and lines up what waits, approvals first", () => {
		const list = [clip("old", 1, 2)];
		const wait = [
			clip("q", 58, null, { waiting: true, state: "queued" }),
			clip("ok?", 59, null, { waiting: true, state: "approval" }),
		];
		const places = placesOf(rows(list), wait, NOW, SPAN, true);
		expect(places.map((p) => p.clip.id)).toEqual(["ok?", "q"]);
		expect(places[0]!.x).toBeGreaterThan(0);
		expect(places[0]!.z).toBeGreaterThan(places[1]!.z);
	});

	it("cuts a block into steps that fill it, however short they are", () => {
		const segs = segmentsOf([0, 90, 10], 6, 0.1);
		expect(segs).toHaveLength(3);
		expect(segs[0]!.x - segs[0]!.w / 2).toBeCloseTo(-3);
		expect(segs[2]!.x + segs[2]!.w / 2).toBeCloseTo(3);
		expect(segs[0]!.w).toBeGreaterThan(0.2);
		expect(segs[1]!.w).toBeGreaterThan(segs[2]!.w);
		expect(segmentsOf([], 4)).toEqual([]);
		expect(segmentsOf([0, 0], 4).every((s) => s.w > 0)).toBe(true);
	});
});

describe("hitBox", () => {
	const box = { x: 0, y: 1, z: 0, w: 2, h: 2, d: 2 };
	it("returns the distance to the near face", () => {
		expect(hitBox([0, 1, 10], [0, 0, -1], box)).toBeCloseTo(9);
	});
	it("misses beside and behind", () => {
		expect(hitBox([5, 1, 10], [0, 0, -1], box)).toBeNull();
		expect(hitBox([0, 1, 10], [0, 0, 1], box)).toBeNull();
	});
});
