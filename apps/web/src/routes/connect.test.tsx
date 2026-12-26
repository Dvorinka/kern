import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { WRITE_ONLY_TITLE } from "../lib/access";
import { AuthProvider } from "../lib/auth";
import { ConnectPage } from "./connect";

function mockApi(role: "member" | "admin" | "owner", grant?: Record<string, unknown>) {
	const calls: { method: string; path: string; body?: unknown }[] = [];
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const path = new URL(input.url).pathname;
			const body = input.method === "POST" ? await input.json().catch(() => null) : undefined;
			calls.push({ method: input.method, path, body });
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
			} else if (path === "/api/v1/auth/tokens" && input.method === "GET") {
				payload = {
					tokens: [
						{
							id: "t-1",
							name: "agent read-only",
							prefix: "kern_agent",
							scopes: ["read"],
							last_used_at: "2026-12-26T00:00:00Z",
						},
						{
							id: "t-2",
							name: "never connected",
							prefix: "kern_idle",
							scopes: ["read", "write"],
							last_used_at: null,
						},
					],
				};
			} else if (path === "/api/v1/auth/tokens" && input.method === "POST") {
				payload = {
					token: "kern_new_secret_token",
					record: { id: "t-3", name: "agent session", prefix: "kern_new" },
				};
			}
			return new Response(JSON.stringify(payload), {
				status: 200,
				headers: { "Content-Type": "application/json" },
			});
		}),
	);
	return calls;
}

function renderConnect() {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(
		<QueryClientProvider client={qc}>
			<MemoryRouter>
				<AuthProvider>
					<ConnectPage />
				</AuthProvider>
			</MemoryRouter>
		</QueryClientProvider>,
	);
}

describe("ConnectPage", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("renders client config snippets for every client and switches to codex TOML", async () => {
		mockApi("owner");
		renderConnect();
		await screen.findByText("agent read-only");
		expect(document.body.textContent).toContain("/api/v1/mcp");
		expect(screen.getByRole("button", { name: "Claude Code" })).toHaveAttribute(
			"aria-pressed",
			"true",
		);
		fireEvent.click(screen.getByRole("button", { name: "Codex" }));
		expect(screen.getByRole("button", { name: "Codex" })).toHaveAttribute("aria-pressed", "true");
		expect(document.body.textContent).toContain("mcp_servers.kern");
		expect(document.body.textContent).toContain("kern mcp install codex");
	});

	it("shows last-connected timestamps and never-connected tokens", async () => {
		mockApi("owner");
		renderConnect();
		await screen.findByText("agent read-only");
		expect(screen.getAllByText("never connected").length).toBeGreaterThanOrEqual(1);
		expect(screen.getAllByText(/last connected/i).length).toBeGreaterThan(1);
	});

	it("disables token creation for a read-only API token grant", async () => {
		mockApi("admin", { scopes: ["read"] });
		renderConnect();
		await screen.findByText("agent read-only");
		const newToken = screen.getByRole("button", { name: /New token/ });
		expect(newToken).toBeDisabled();
		expect(newToken).toHaveAttribute("title", WRITE_ONLY_TITLE);
		expect(screen.getByText(new RegExp(WRITE_ONLY_TITLE))).toBeInTheDocument();
	});

	it("creates a read-only scoped token and injects it into the snippet once", async () => {
		const calls = mockApi("owner");
		renderConnect();
		await screen.findByText("agent read-only");
		fireEvent.click(screen.getByRole("button", { name: /New token/ }));
		fireEvent.change(screen.getByPlaceholderText("agent session"), {
			target: { value: "agent session" },
		});
		fireEvent.click(screen.getByRole("button", { name: "Create token" }));
		await waitFor(() => {
			const post = calls.find((c) => c.method === "POST" && c.path === "/api/v1/auth/tokens");
			expect(post).toBeTruthy();
			expect(post!.body).toMatchObject({ name: "agent session", scopes: ["read"] });
		});
		expect(await screen.findByText("kern_new_secret_token")).toBeInTheDocument();
		expect(document.body.textContent).toContain("Bearer kern_new_secret_token");
	});
});
