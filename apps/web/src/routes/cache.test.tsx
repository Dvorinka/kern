import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CachePage } from "./cache";

function mockApi() {
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const path = new URL(input.url).pathname;
			let payload: unknown = {};
			if (path === "/api/v1/cache") {
				payload = {
					entries: [
						{
							id: "c-1",
							key: "linux-build-v1",
							project_id: "p-1",
							scope: "branches",
							size_bytes: 1024000,
							last_used_at: "2026-01-01T00:00:00Z",
							created_at: "2026-01-01T00:00:00Z",
						},
					],
					stats: { count: 1, bytes: 1024000, projects: 1, largest: 1024000 },
				};
			} else if (path === "/api/v1/projects") {
				payload = { projects: [{ id: "p-1", slug: "demo" }] };
			}
			return new Response(JSON.stringify(payload), {
				status: 200,
				headers: { "Content-Type": "application/json" },
			});
		}),
	);
}

function renderCache() {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(
		<QueryClientProvider client={qc}>
			<MemoryRouter>
				<CachePage />
			</MemoryRouter>
		</QueryClientProvider>,
	);
}

describe("CachePage accessibility", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("evict button exposes aria-label with entry key", async () => {
		mockApi();
		renderCache();
		await screen.findByText("linux-build-v1");

		const evictBtn = screen.getByRole("button", { name: "Evict cache entry linux-build-v1" });
		expect(evictBtn).toBeInTheDocument();
	});

	it("size meter exposes role=meter with aria values", async () => {
		mockApi();
		renderCache();
		await screen.findByText("linux-build-v1");

		const meter = screen.getByRole("meter", { name: "Cache size for linux-build-v1" });
		expect(meter).toBeInTheDocument();
		expect(meter).toHaveAttribute("aria-valuemin", "0");
		expect(meter).toHaveAttribute("aria-valuemax", "100");
		expect(meter).toHaveAttribute("aria-valuenow", "100");
	});
});
