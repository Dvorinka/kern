import { describe, expect, it } from "vitest";
import type { Job, Run } from "./types";
import {
	bestSpan,
	buildTracks,
	clampWindow,
	clipAt,
	DAY,
	density,
	HOUR,
	lanesIn,
	MIN,
	MIN_SPAN,
	packLanes,
	runLinks,
	runningAt,
	ticks,
	toClips,
	zoomWindow,
	type Clip,
} from "./timeline";

const T0 = Date.parse("2026-12-26T10:00:00Z");
const iso = (m: number) => new Date(T0 + m * MIN).toISOString();
const run = (id: string) => ({ id, project_slug: "web" }) as Run;
const job = (key: string, from: number | null, to: number | null, over: Partial<Job> = {}): Job =>
	({
		id: key,
		job_key: key,
		key,
		name: key,
		needs: [],
		status: to != null ? "completed" : from != null ? "in_progress" : "queued",
		conclusion: to != null ? "success" : "",
		runner_name: "linux-01",
		queued_at: iso((from ?? 0) - 1),
		started_at: from == null ? null : iso(from),
		completed_at: to == null ? null : iso(to),
		...over,
	}) as Job;
const clips = (...jobs: Job[]): Clip[] => toClips([run("r")], new Map([["r", jobs]]));

describe("toClips", () => {
	it("draws running and waiting jobs with an open end and skips blocked ones", () => {
		const out = clips(
			job("lint", 0, 2),
			job("test", 1, null),
			job("build", null, null),
			job("ship", null, null, { status: "waiting" }),
			job("docs", null, null, { status: "skipped", conclusion: "skipped" }),
		);
		expect(out.map((c) => [c.id, c.end == null, c.waiting])).toEqual([
			["build", true, true],
			["lint", false, false],
			["test", true, false],
		]);
	});

	it("ignores a run whose jobs have not loaded", () => {
		expect(toClips([run("x")], new Map())).toEqual([]);
	});
});

describe("lanes and tracks", () => {
	it("reuses a lane once it is free and never overlaps", () => {
		const cs = clips(job("a", 0, 10), job("b", 5, 8), job("c", 8, 12), job("d", 9, 11));
		expect(packLanes(cs)).toBe(3);
		expect(cs.map((c) => c.lane)).toEqual([0, 1, 1, 2]);
	});

	it("gives a track only the lanes the time on screen needs", () => {
		const [track] = buildTracks(
			clips(job("a", 0, 10), job("b", 5, 8), job("c", 30, 40)),
			[],
			() => "x",
		);
		const at = (from: number, to: number) =>
			lanesIn(track!, { from: T0 + from * MIN, to: T0 + to * MIN }, T0 + 60 * MIN);
		expect([at(0, 20), at(9, 20), at(25, 60), at(11, 20)]).toEqual([2, 1, 1, 0]);
	});

	it("keeps a running job's lane busy", () => {
		const cs = clips(job("a", 0, null), job("b", 5, 6));
		packLanes(cs);
		expect(cs.map((c) => c.lane)).toEqual([0, 1]);
	});

	it("keeps empty tracks and adds one for a runner that is gone", () => {
		const cs = clips(job("a", 0, 1, { runner_name: "removed" }));
		const tracks = buildTracks(cs, ["linux-01"], (c) => c.job.runner_name);
		expect(tracks.map((t) => [t.id, t.clips.length, t.lanes])).toEqual([
			["linux-01", 0, 1],
			["removed", 1, 1],
		]);
	});
});

describe("looking back in time", () => {
	const [a] = clips(job("a", 0, 10, { conclusion: "failure" })) as [Clip];
	it("shows a failed job as running until it failed", () => {
		expect(clipAt(a, T0 - 1)).toBeNull();
		expect(clipAt(a, T0 + 4 * MIN)).toEqual({ end: T0 + 4 * MIN, state: "live" });
		expect(clipAt(a, T0 + 11 * MIN)).toEqual({ end: T0 + 10 * MIN, state: "failed" });
	});
	it("counts what was running", () => {
		const cs = clips(job("a", 0, 10), job("b", 5, null), job("q", null, null));
		expect([-1, 1, 6, 20].map((m) => runningAt(cs, T0 + m * MIN))).toEqual([0, 1, 2, 1]);
	});
});

describe("window", () => {
	it("clamps without changing the length", () => {
		const w = clampWindow({ from: T0 - 5 * HOUR, to: T0 - 4 * HOUR }, T0 - 2 * HOUR, T0);
		expect(w).toEqual({ from: T0 - 2 * HOUR, to: T0 - HOUR });
		expect(clampWindow({ from: T0, to: T0 + HOUR }, T0 - DAY, T0).to).toBe(T0);
	});
	it("zooms around the cursor and stops at the tightest zoom", () => {
		const w = { from: T0, to: T0 + HOUR };
		const z = zoomWindow(w, 0.5, T0 + 15 * MIN);
		expect((T0 + 15 * MIN - z.from) / (z.to - z.from)).toBeCloseTo(0.25);
		const tight = zoomWindow(w, 0.0001, T0);
		expect(tight.to - tight.from).toBe(MIN_SPAN);
	});
	it("spaces ruler labels", () => {
		const out = ticks({ from: T0, to: T0 + HOUR }, 1000);
		expect(out.length).toBeGreaterThan(5);
		expect(out.length).toBeLessThanOrEqual(11);
		expect(out.every((x) => new Date(x.t).getMinutes() % 10 === 0)).toBe(true);
		expect(ticks({ from: T0, to: T0 + HOUR }, 0)).toEqual([]);
	});
});

describe("density", () => {
	it("spreads a job over the slices it covers", () => {
		const cs = clips(job("a", 0, 15), job("b", 10, 20, { conclusion: "failure" }));
		const out = density(cs, { from: T0, to: T0 + 20 * MIN }, 2);
		expect(out[0]).toEqual({ busy: 1, failed: 0 });
		expect(out[1]!.busy).toBeCloseTo(1.5);
		expect(out[1]!.failed).toBeCloseTo(1);
	});
});

it("picks the shortest range with enough activity", () => {
	const now = T0 + 10 * MIN;
	expect(bestSpan(clips(job("a", 0, 1), job("b", 1, 2)), now, 2).key).toBe("30m");
	expect(bestSpan(clips(job("a", -200, -190), job("b", 1, 2)), now, 2).key).toBe("6h");
	expect(bestSpan([], now).key).toBe("7d");
});

it("links jobs of one run through their needs", () => {
	const cs = clips(job("lint", 0, 1), job("build", 2, 3, { needs: ["lint", "gone"] }));
	expect(runLinks(cs, "r").map(([a, b]) => [a.id, b.id])).toEqual([["lint", "build"]]);
	expect(runLinks(cs, "other")).toEqual([]);
});
