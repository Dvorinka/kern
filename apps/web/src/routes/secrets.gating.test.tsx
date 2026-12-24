import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ADMIN_ONLY_TITLE } from "../lib/access";
import { AuthProvider, useAuth } from "../lib/auth";
import { SecretsPage } from "./secrets";

function mockApi(
	role: "member" | "admin" | "owner",
	grant?: Record<string, unknown>,
	secrets: unknown[] = [],
) {
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const path = new URL(input.url).pathname;
			let payload: unknown = {};
			if (path === "/api/v1/auth/me") {
				payload = {
					user: {
						id: "u-1",
						email: "dev@example.com",
						name: "Dev",
						org_id: "o-1",
						role,
						created_at: "2026-01-01T00:00:00Z",
					},
					prefs: {},
					...(grant ? { grant } : {}),
				};
			} else if (path === "/api/v1/projects") {
				payload = { projects: [] };
			} else if (path === "/api/v1/secrets") {
				payload = { secrets };
			}
			return new Response(JSON.stringify(payload), {
				status: 200,
				headers: { "Content-Type": "application/json" },
			});
		}),
	);
}

function AuthProbe() {
	const { loading, canAdmin, user } = useAuth();
	return <span data-testid="auth-probe">{loading ? "loading" : `${user?.role}:${canAdmin}`}</span>;
}

function renderSecrets() {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(
		<QueryClientProvider client={qc}>
			<MemoryRouter>
				<AuthProvider>
					<SecretsPage />
					<AuthProbe />
				</AuthProvider>
			</MemoryRouter>
		</QueryClientProvider>,
	);
}

describe("SecretsPage role gating", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("disables admin controls for members with a tooltip and read-only note", async () => {
		mockApi("member");
		renderSecrets();
		await screen.findByText("member:false");
		const add = await screen.findByRole("button", { name: "Add secret" });
		expect(add).toBeDisabled();
		expect(add).toHaveAttribute("title", ADMIN_ONLY_TITLE);
		expect(screen.getByRole("note")).toHaveTextContent("Read-only");
	});

	it("enables admin controls for admins on a full session", async () => {
		mockApi("owner");
		renderSecrets();
		await screen.findByText("owner:true");
		const add = await screen.findByRole("button", { name: "Add secret" });
		expect(add).toBeEnabled();
		expect(screen.queryByRole("note")).not.toBeInTheDocument();
	});

	it("disables admin controls when an admin token lacks the admin scope", async () => {
		mockApi("admin", { scopes: ["read", "write"] });
		renderSecrets();
		await screen.findByText("admin:false");
		const add = await screen.findByRole("button", { name: "Add secret" });
		expect(add).toBeDisabled();
		expect(add).toHaveAttribute("title", ADMIN_ONLY_TITLE);
	});

	it("icon action buttons expose aria-labels for screen readers", async () => {
		mockApi("owner", undefined, [
			{
				id: "s-1",
				name: "API_TOKEN",
				project_id: null,
				environment_id: null,
				updated_at: "2026-01-01T00:00:00Z",
			},
		]);
		renderSecrets();
		await screen.findByText("owner:true");
		// Wait for the secret row to render
		await screen.findByText("API_TOKEN");

		// Icon-only buttons must have accessible names via aria-label
		expect(screen.getByRole("button", { name: "Copy name API_TOKEN" })).toBeInTheDocument();
		expect(
			screen.getByRole("button", { name: "Copy workflow snippet secrets.API_TOKEN" }),
		).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Rotate API_TOKEN" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Delete API_TOKEN" })).toBeInTheDocument();
	});

	it("filter input exposes aria-label and type=search", async () => {
		mockApi("owner", undefined, [
			{
				id: "s-1",
				name: "API_TOKEN",
				project_id: null,
				environment_id: null,
				updated_at: "2026-01-01T00:00:00Z",
			},
		]);
		renderSecrets();
		await screen.findByText("owner:true");
		await screen.findByText("API_TOKEN");

		const filter = screen.getByRole("searchbox", { name: "Filter secrets by name" });
		expect(filter).toBeInTheDocument();
		expect(filter).toHaveAttribute("type", "search");
	});
});
