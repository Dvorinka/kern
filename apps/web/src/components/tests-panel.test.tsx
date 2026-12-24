import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TestsPanel } from "./tests-panel";

const payload = {
	tests: [
		{
			id: "t-1",
			project_id: "p-1",
			workflow_id: "w-1",
			run_id: "run-1",
			job_id: "j-1",
			sha: "abc123",
			job_key: "test",
			test_name: "pkg/a::TestFlaky",
			status: "fail",
			duration_ms: 1234,
			message: "expected 1, got 2",
			created_at: "2026-01-01T00:00:00Z",
			flaky: true,
		},
		{
			id: "t-2",
			project_id: "p-1",
			workflow_id: "w-1",
			run_id: "run-1",
			job_id: "j-1",
			sha: "abc123",
			job_key: "test",
			test_name: "pkg/a::TestStable",
			status: "pass",
			duration_ms: 42,
			message: "",
			created_at: "2026-01-01T00:00:00Z",
			flaky: false,
		},
	],
	summary: { total: 2, passed: 1, failed: 1, skipped: 0, flaky: 1 },
};

describe("TestsPanel", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("renders passed, failed and flaky counts with failure messages", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(async () => {
				return new Response(JSON.stringify(payload), {
					status: 200,
					headers: { "Content-Type": "application/json" },
				});
			}),
		);
		const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(
			<QueryClientProvider client={qc}>
				<TestsPanel runId="run-1" />
			</QueryClientProvider>,
		);
		const summary = await screen.findByTestId("tests-summary");
		expect(summary).toHaveTextContent("1 passed");
		expect(summary).toHaveTextContent("1 failed");
		expect(summary).toHaveTextContent("1 flaky");
		expect(await screen.findByText("pkg/a::TestFlaky")).toBeInTheDocument();
		expect(screen.getByText("expected 1, got 2")).toBeInTheDocument();
		expect(screen.getAllByTestId("test-row")).toHaveLength(2);
	});

	it("renders the empty state when no tests were ingested", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(async () => {
				return new Response(
					JSON.stringify({
						tests: [],
						summary: { total: 0, passed: 0, failed: 0, skipped: 0, flaky: 0 },
					}),
					{ status: 200, headers: { "Content-Type": "application/json" } },
				);
			}),
		);
		const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(
			<QueryClientProvider client={qc}>
				<TestsPanel runId="run-empty" />
			</QueryClientProvider>,
		);
		expect(await screen.findByText(/No test results ingested/i)).toBeInTheDocument();
	});
});
