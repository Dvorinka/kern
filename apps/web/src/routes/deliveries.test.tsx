import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, fireEvent } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DeliveriesPage } from "./deliveries";

function mockApi() {
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const path = new URL(input.url).pathname;
			let payload: unknown = {};
			if (path === "/api/v1/webhooks/deliveries") {
				payload = {
					deliveries: [
						{
							id: "d-1",
							delivery_id: "abc-123",
							event: "push",
							status: "processed",
							received_at: "2026-01-01T00:00:00Z",
							processed_at: "2026-01-01T00:00:01Z",
							provider: "github",
							error: "",
						},
					],
					total: 1,
					counts: { processed: 1, failed: 0, received: 0 },
					events: { push: 1 },
				};
			} else if (path === "/api/v1/webhooks/deliveries/d-1") {
				payload = { delivery: { payload: { ref: "refs/heads/main" } } };
			}
			return new Response(JSON.stringify(payload), {
				status: 200,
				headers: { "Content-Type": "application/json" },
			});
		}),
	);
}

function renderDeliveries() {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(
		<QueryClientProvider client={qc}>
			<MemoryRouter>
				<DeliveriesPage />
			</MemoryRouter>
		</QueryClientProvider>,
	);
}

describe("DeliveriesPage accessibility", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("status filter pills expose aria-pressed", async () => {
		mockApi();
		renderDeliveries();
		await screen.findByText("abc-123");

		const allPill = screen.getByRole("button", { name: /all · 1/ });
		expect(allPill).toHaveAttribute("aria-pressed", "true");

		const failedPill = screen.getByRole("button", { name: /failed · 0/ });
		expect(failedPill).toHaveAttribute("aria-pressed", "false");
	});

	it("event filter select exposes aria-label", async () => {
		mockApi();
		renderDeliveries();
		await screen.findByText("abc-123");

		const select = screen.getByRole("combobox", { name: "Filter by event type" });
		expect(select).toBeInTheDocument();
	});

	it("delivery row expand button exposes aria-expanded", async () => {
		mockApi();
		renderDeliveries();
		await screen.findByText("abc-123");

		const expandBtn = screen.getByRole("button", { expanded: false });
		expect(expandBtn).toHaveAttribute("aria-expanded", "false");

		fireEvent.click(expandBtn);
		expect(expandBtn).toHaveAttribute("aria-expanded", "true");
	});
});
