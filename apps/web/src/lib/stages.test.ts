import { describe, expect, it } from "vitest";
import { stages } from "./stages";
import type { Job } from "./types";

const job = (job_key: string, needs: string[] = [], id = job_key) =>
	({ id, job_key, needs }) as unknown as Job;
const keys = (jobs: Job[]) => stages(jobs).map((c) => c.map((j) => j.id));

describe("stages", () => {
	it("puts a job after everything it needs", () => {
		expect(
			keys([job("vet"), job("unit"), job("build", ["vet"]), job("image", ["build", "unit"])]),
		).toEqual([["vet", "unit"], ["build"], ["image"]]);
	});

	it("keeps matrix copies of one job in the same column", () => {
		expect(keys([job("t", [], "t1"), job("t", [], "t2"), job("ship", ["t"])])).toEqual([
			["t1", "t2"],
			["ship"],
		]);
	});

	it("ignores needs that are not in the run and survives a cycle", () => {
		expect(keys([job("a", ["gone"])])).toEqual([["a"]]);
		expect(
			keys([job("a", ["b"]), job("b", ["a"])])
				.flat()
				.sort(),
		).toEqual(["a", "b"]);
	});
});
