import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { RunCompare } from "./run-compare";
import type { Job, Run } from "../lib/types";

const run = (id: string, num: number, seconds: number): Run =>
	({
		id,
		run_number: num,
		workflow_name: "CI",
		started_at: "2026-12-25T10:00:00Z",
		completed_at: new Date(Date.parse("2026-12-25T10:00:00Z") + seconds * 1000).toISOString(),
	}) as unknown as Run;

const job = (name: string, seconds: number, conclusion = "success"): Job =>
	({
		id: `${name}-${conclusion}`,
		name,
		key: name,
		job_key: name,
		started_at: "2026-12-25T10:00:00Z",
		completed_at: new Date(Date.parse("2026-12-25T10:00:00Z") + seconds * 1000).toISOString(),
		conclusion,
	}) as unknown as Job;

describe("RunCompare", () => {
	it("shows slower, changed and removed jobs against the last green run", () => {
		const baseline = {
			run: run("prev", 7, 60),
			jobs: [job("build", 30), job("test", 20), job("lint", 5)],
		};
		const current = run("cur", 8, 95);
		const jobs = [job("build", 55), job("test", 20, "failure"), job("docs", 10)];
		render(
			<MemoryRouter>
				<RunCompare baseline={baseline} run={current} jobs={jobs} />
			</MemoryRouter>,
		);
		expect(screen.getByText("Compared with last green")).toBeInTheDocument();
		expect(screen.getByRole("link", { name: /CI #7/ })).toHaveAttribute("href", "/runs/prev");
		expect(screen.getByText(/1m 35s vs 1m 0s/)).toBeInTheDocument();
		expect(screen.getByText("+25s")).toBeInTheDocument();
		expect(screen.getByText("success → failure")).toBeInTheDocument();
		expect(screen.getByText("removed")).toBeInTheDocument();
		expect(screen.getByText("new job")).toBeInTheDocument();
		expect(screen.getAllByRole("listitem")[0]).toHaveTextContent("success → failure");
	});

	it("renders nothing without a baseline and handles identical timings", () => {
		const { container } = render(
			<MemoryRouter>
				<RunCompare baseline={null} run={run("cur", 2, 10)} jobs={[]} />
			</MemoryRouter>,
		);
		expect(container.textContent).toBe("");
		render(
			<MemoryRouter>
				<RunCompare
					baseline={{ run: run("prev", 1, 10), jobs: [job("build", 10)] }}
					run={run("cur", 2, 10)}
					jobs={[job("build", 10)]}
				/>
			</MemoryRouter>,
		);
		expect(screen.getByText("Same jobs and timings as the last green run.")).toBeInTheDocument();
	});
});
