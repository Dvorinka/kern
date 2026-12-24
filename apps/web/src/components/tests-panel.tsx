import { useQuery } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";

function durationMs(ms: number): string {
	if (ms < 1000) return `${Math.round(ms)}ms`;
	return `${(ms / 1000).toFixed(2)}s`;
}

export function TestsPanel({ runId }: { runId: string }) {
	const { data, isLoading } = useQuery({
		queryKey: ["run-tests", runId],
		queryFn: async () =>
			unwrap(await client.GET("/runs/{id}/tests", { params: { path: { id: runId } } })),
	});
	const tests = data?.tests ?? [];
	const summary = data?.summary;
	return (
		<div className="recorder-subbox tests-panel">
			<div className="recorder-subhead">
				<h3>Test results</h3>
				{summary && (
					<div className="tests-summary" data-testid="tests-summary">
						<span className="tag ok">{summary.passed} passed</span>
						<span className="tag err">{summary.failed} failed</span>
						{summary.skipped > 0 && <span className="tag">{summary.skipped} skipped</span>}
						{summary.flaky > 0 && <span className="tag warn">{summary.flaky} flaky</span>}
					</div>
				)}
			</div>
			{isLoading ? (
				<p className="recorder-empty">Loading test results…</p>
			) : tests.length === 0 ? (
				<p className="recorder-empty">
					No test results ingested for this run. JUnit XML, go test -json and Playwright JSON
					reports in the workspace are collected automatically on job completion.
				</p>
			) : (
				<ul className="tests-list">
					{tests.map((t) => (
						<li key={t.id} className="tests-row" data-testid="test-row">
							<span
								className={t.status === "pass" ? "tag ok" : t.status === "fail" ? "tag err" : "tag"}
							>
								{t.status}
							</span>
							<div className="tests-name">
								<code>{t.job_key}</code>
								<span>{t.test_name}</span>
							</div>
							<small>{durationMs(t.duration_ms)}</small>
							{t.flaky && <span className="tag warn">flaky</span>}
							{t.message && <pre className="tests-message">{t.message}</pre>}
						</li>
					))}
				</ul>
			)}
		</div>
	);
}
