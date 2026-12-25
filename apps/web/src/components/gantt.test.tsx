import { render, screen, fireEvent } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { RunGantt } from "./gantt";
import type { Job, Run } from "../lib/types";

function makeJob(over: Partial<Job> = {}): Job {
	const base = "2026-01-01T12:00:00Z";
	return {
		id: "job-1",
		run_id: "run-1",
		job_key: "build",
		key: "build",
		name: "build",
		status: "completed",
		conclusion: "success",
		needs: [],
		runs_on: ["linux"],
		image: "ubuntu:24.04",
		matrix: null,
		env: null,
		if_condition: "",
		timeout_seconds: 360,
		continue_on_error: false,
		fail_fast: false,
		priority: 0,
		attempt: 1,
		runner_id: "runner-1",
		runner_name: "runner-1",
		runner_version: "0.30.0",
		queued_at: base,
		started_at: "2026-01-01T12:00:05Z",
		completed_at: "2026-01-01T12:01:05Z",
		lease_expires_at: null,
		error: "",
		outputs: null,
		outputs_spec: {},
		inputs: {},
		services: [],
		permissions: {},
		environment: "",
		environment_url: "",
		metrics: null,
		classification: "",
		...over,
	} as Job;
}

function makeRun(over: Partial<Run> = {}): Run {
	return {
		id: "run-1",
		status: "completed",
		conclusion: "success",
		workflow_name: "CI",
		run_number: 1,
		project_slug: "demo",
		created_at: "2026-01-01T12:00:00Z",
		started_at: "2026-01-01T12:00:00Z",
		completed_at: "2026-01-01T12:02:00Z",
		...over,
	} as Run;
}

describe("RunGantt phase rendering", () => {
	const runners = new Map([["runner-1", "runner-1"]]);

	it("renders without phase data (backward compatible)", () => {
		const job = makeJob();
		const run = makeRun();
		render(<RunGantt run={run} jobs={[job]} runners={runners} />);
		expect(screen.getByText("Trace")).toBeInTheDocument();
		// No phase ticks when metrics are absent.
		expect(document.querySelectorAll(".bar.phase-tick")).toHaveLength(0);
	});

	it("renders phase boundary ticks when metrics carry phases", () => {
		const job = makeJob({
			metrics: {
				phases: {
					checkout_ms: 1000,
					image_pull_ms: 3000,
					services_ms: 500,
					cache_restore_ms: 200,
					exec_ms: 55000,
					total_ms: 60000,
				},
			} as unknown as Job["metrics"],
		});
		const run = makeRun();
		render(<RunGantt run={run} jobs={[job]} runners={runners} />);
		// 5 segments means 4 boundary ticks (all but the last segment).
		const ticks = document.querySelectorAll(".bar.phase-tick");
		expect(ticks.length).toBe(4);
	});

	it("omits phase ticks when only one segment is present", () => {
		const job = makeJob({
			metrics: {
				phases: { exec_ms: 55000, total_ms: 55000 },
			} as unknown as Job["metrics"],
		});
		const run = makeRun();
		render(<RunGantt run={run} jobs={[job]} runners={runners} />);
		// Single segment means no boundary ticks (slice(0, -1) is empty).
		expect(document.querySelectorAll(".bar.phase-tick")).toHaveLength(0);
	});

	it("omits phase ticks when phases are all zero", () => {
		const job = makeJob({
			metrics: {
				phases: { exec_ms: 0, total_ms: 0 },
			} as unknown as Job["metrics"],
		});
		const run = makeRun();
		render(<RunGantt run={run} jobs={[job]} runners={runners} />);
		expect(document.querySelectorAll(".bar.phase-tick")).toHaveLength(0);
	});

	it("renders critical path highlighting", () => {
		const build = makeJob({ id: "job-1", job_key: "build", name: "build", key: "build" });
		const test = makeJob({
			id: "job-2",
			job_key: "test",
			name: "test",
			key: "test",
			needs: ["build"],
			queued_at: "2026-01-01T12:01:05Z",
			started_at: "2026-01-01T12:01:10Z",
			completed_at: "2026-01-01T12:02:00Z",
		});
		const run = makeRun();
		render(<RunGantt run={run} jobs={[build, test]} runners={runners} />);
		// The critical path chain covers both jobs (build -> test).
		const critBars = document.querySelectorAll(".bar.crit");
		expect(critBars.length).toBeGreaterThan(0);
	});

	it("calls onPickJob when a lane label is clicked", () => {
		const job = makeJob();
		const run = makeRun();
		const onPickJob = vi.fn();
		render(<RunGantt run={run} jobs={[job]} runners={runners} onPickJob={onPickJob} />);

		const lane = screen.getByRole("button", { name: /build/ });
		fireEvent.click(lane);
		expect(onPickJob).toHaveBeenCalledWith("job-1");
	});

	it("calls onPickJob on Enter keypress for keyboard users", () => {
		const job = makeJob();
		const run = makeRun();
		const onPickJob = vi.fn();
		render(<RunGantt run={run} jobs={[job]} runners={runners} onPickJob={onPickJob} />);

		const lane = screen.getByRole("button", { name: /build/ });
		fireEvent.keyDown(lane, { key: "Enter" });
		expect(onPickJob).toHaveBeenCalledWith("job-1");
	});

	it("lanes are not interactive when onPickJob is absent", () => {
		const job = makeJob();
		const run = makeRun();
		render(<RunGantt run={run} jobs={[job]} runners={runners} />);

		expect(screen.queryByRole("button", { name: /build/ })).not.toBeInTheDocument();
	});
});
