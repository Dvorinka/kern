import { describe, expect, it } from "vitest";
import type { Job, Run } from "./types";
import {
	fmtSecs,
	inferJobKind,
	isFanActive,
	jobElapsedSeconds,
	jobFanState,
	runElapsedSeconds,
	runFanState,
	runnerMatchesLabels,
	waitingReason,
} from "./fan-adapter";

function run(over: Partial<Run> = {}): Run {
	return {
		id: "run-1",
		project_slug: "proj",
		project_name: "Project",
		workflow_name: "CI",
		run_number: 1,
		sha: "abc123",
		ref: "refs/heads/main",
		event: "push",
		actor: "dev",
		commit_message: "Fix build\nbody",
		status: "completed",
		conclusion: "success",
		created_at: "2026-01-01T12:00:00Z",
		started_at: "2026-01-01T12:00:00Z",
		completed_at: "2026-01-01T12:01:00Z",
		...over,
	} as unknown as Run;
}

function job(over: Partial<Job> = {}): Job {
	return {
		id: "job-1",
		status: "completed",
		conclusion: "success",
		started_at: "2026-01-01T12:00:00Z",
		completed_at: "2026-01-01T12:00:30Z",
		...over,
	} as unknown as Job;
}

describe("fan-adapter", () => {
	it("infers job kinds from names", () => {
		expect(inferJobKind("lint", "Lint")).toBe("check");
		expect(inferJobKind("unit", "Unit tests")).toBe("test");
		expect(inferJobKind("deploy", "Deploy production")).toBe("ship");
		expect(inferJobKind("compile", "Compile")).toBe("build");
	});

	it("maps job and run states", () => {
		expect(jobFanState(job({ status: "in_progress" }))).toBe("live");
		expect(jobFanState(job({ status: "waiting_approval" }))).toBe("approval");
		expect(jobFanState(job({ status: "waiting" }))).toBe("blocked");
		expect(jobFanState(job({ status: "queued" }))).toBe("queued");
		expect(jobFanState(job({ status: "completed", conclusion: "failure" }))).toBe("failed");
		expect(jobFanState(job({ status: "skipped", conclusion: "skipped" }))).toBe("skipped");
		expect(runFanState(run({ status: "awaiting_approval" }))).toBe("approval");
		expect(runFanState(run({ status: "in_progress" }), [job({ status: "waiting_approval" })])).toBe(
			"approval",
		);
		expect(runFanState(run({ status: "in_progress" }))).toBe("live");
		expect(runFanState(run({ status: "queued" }))).toBe("queued");
		expect(runFanState(run({ status: "cancelled" }))).toBe("cancelled");
		expect(runFanState(run({ conclusion: "failure" }))).toBe("failed");
		expect(runFanState(run())).toBe("done");
	});

	it("tracks active states", () => {
		expect(isFanActive("live")).toBe(true);
		expect(isFanActive("queued")).toBe(true);
		expect(isFanActive("done")).toBe(false);
		expect(isFanActive("failed")).toBe(false);
	});

	it("handles empty and null-ish inputs", () => {
		expect(runElapsedSeconds(run({ completed_at: null }), Date.parse("2026-01-01T12:00:10Z"))).toBe(
			10,
		);
		expect(jobElapsedSeconds(job())).toBe(30);
		expect(jobElapsedSeconds(job({ started_at: null }))).toBe(0);
		expect(fmtSecs(0)).toBe("0s");
		expect(fmtSecs(65)).toBe("1m 5s");
		expect(fmtSecs(3665)).toBe("1h 1m");
	});

	it("matches runner labels and explains waiting", () => {
		const runner = {
			name: "r1",
			labels: ["ubuntu-latest"],
			status: "online",
			draining: false,
			claims_paused: "",
			active_jobs: 0,
			concurrency: 1,
		} as unknown as Parameters<typeof runnerMatchesLabels>[0];
		expect(runnerMatchesLabels(runner, ["ubuntu-latest"])).toBe(true);
		expect(runnerMatchesLabels(runner, ["windows"])).toBe(false);
		expect(waitingReason([], [])).toBe("");
		expect(
			waitingReason(
				[{ name: "build", runs_on: ["ubuntu-latest"] }] as unknown as Parameters<
					typeof waitingReason
				>[0],
				[runner],
			),
		).toBe("build is about to start on r1.");
	});
});
