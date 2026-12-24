import { afterEach, describe, expect, it, vi } from "vitest";
import { runBulkRunnerAction } from "./runner-actions";

type Call = { method: string; path: string; body: string | null };

describe("bulk runner actions", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("maps drain, undrain, self-update and delete to the generated client paths", async () => {
		const calls: Call[] = [];
		vi.stubGlobal(
			"fetch",
			vi.fn(async (input: Request) => {
				const body = input.body ? await input.clone().text() : null;
				calls.push({
					method: input.method,
					path: new URL(input.url).pathname,
					body,
				});
				if (input.method === "DELETE") return new Response(null, { status: 204 });
				return new Response(JSON.stringify({ ok: true }), {
					status: 200,
					headers: { "Content-Type": "application/json" },
				});
			}),
		);

		await runBulkRunnerAction("r-1", "drain");
		await runBulkRunnerAction("r-1", "undrain");
		await runBulkRunnerAction("r-1", "update-on");
		await runBulkRunnerAction("r-1", "update-off");
		await runBulkRunnerAction("r-1", "delete");
		await Promise.all([runBulkRunnerAction("r-2", "drain"), runBulkRunnerAction("r-3", "drain")]);

		expect(calls).toEqual([
			{ method: "POST", path: "/api/v1/runners/r-1/drain", body: '{"draining":true}' },
			{ method: "POST", path: "/api/v1/runners/r-1/drain", body: '{"draining":false}' },
			{
				method: "POST",
				path: "/api/v1/runners/r-1/auto-update",
				body: '{"enabled":true}',
			},
			{
				method: "POST",
				path: "/api/v1/runners/r-1/auto-update",
				body: '{"enabled":false}',
			},
			{ method: "DELETE", path: "/api/v1/runners/r-1", body: null },
			{ method: "POST", path: "/api/v1/runners/r-2/drain", body: '{"draining":true}' },
			{ method: "POST", path: "/api/v1/runners/r-3/drain", body: '{"draining":true}' },
		]);
	});
});
