import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WRITE_ONLY_TITLE } from "../lib/access";
import { AuthProvider } from "../lib/auth";
import { ConnectPage, mcpSnippet } from "./connect";

type MockToken = {
	id: string;
	name: string;
	prefix: string;
	scopes: string[];
	last_used_at?: string | null;
	expires_at?: string | null;
};

type MockOptions = {
	tokens?: MockToken[];
	failTokenFetches?: number;
};

function mockApi(
	role: "member" | "admin" | "owner",
	grant?: Record<string, unknown>,
	opts: MockOptions = {},
) {
	const calls: { method: string; path: string; body?: unknown }[] = [];
	let tokenList: MockToken[] = opts.tokens ?? [
		{
			id: "t-1",
			name: "agent read-only",
			prefix: "kern_agent",
			scopes: ["read"],
			last_used_at: "2026-12-26T00:00:00Z",
			expires_at: new Date(Date.now() + 5 * 86_400_000).toISOString(),
		},
		{
			id: "t-2",
			name: "never connected",
			prefix: "kern_idle",
			scopes: ["read", "write"],
			last_used_at: null,
			expires_at: null,
		},
	];
	let failuresLeft = opts.failTokenFetches ?? 0;
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const path = new URL(input.url).pathname;
			const body =
				input.method === "POST" || input.method === "PUT"
					? await input.json().catch(() => null)
					: undefined;
			calls.push({ method: input.method, path, body });
			let payload: unknown = {};
			let status = 200;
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
				if (failuresLeft > 0) {
					failuresLeft -= 1;
					status = 500;
					payload = { error: { code: "internal", message: "token list unavailable" } };
				} else {
					payload = { tokens: tokenList };
				}
			} else if (path === "/api/v1/auth/tokens" && input.method === "POST") {
				const b = body as { name?: string; scopes?: string[]; days?: number } | null;
				const record = {
					id: "t-3",
					name: b?.name ?? "agent session",
					prefix: "kern_new",
					scopes: b?.scopes ?? ["read"],
					last_used_at: null,
					expires_at: b?.days ? new Date(Date.now() + b.days * 86_400_000).toISOString() : null,
				};
				tokenList = [record, ...tokenList];
				payload = {
					token: "kern_new_secret_token",
					record,
				};
			} else if (path.startsWith("/api/v1/auth/tokens/") && input.method === "DELETE") {
				const id = path.split("/").pop();
				tokenList = tokenList.filter((t) => t.id !== id);
				payload = {};
			}
			return new Response(JSON.stringify(payload), {
				status,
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
	beforeEach(() => {
		// jsdom does not implement HTMLDialogElement.showModal/close.
		HTMLDialogElement.prototype.showModal = vi.fn(function (this: HTMLDialogElement) {
			this.setAttribute("open", "");
		});
		HTMLDialogElement.prototype.close = vi.fn(function (this: HTMLDialogElement) {
			this.removeAttribute("open");
		});
	});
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
		expect(document.body.textContent).toContain("Manual HTTP JSON");
		expect(screen.getAllByRole("button", { name: /Copy JSON/ })).toHaveLength(1);
		fireEvent.click(screen.getByRole("button", { name: "Codex" }));
		expect(screen.getByRole("button", { name: "Codex" })).toHaveAttribute("aria-pressed", "true");
		expect(document.body.textContent).toContain("mcp_servers.kern");
		expect(document.body.textContent).toContain("kern mcp install codex");
		expect(document.body.textContent).toContain("CLI stdio TOML");
		expect(document.body.textContent).toContain("KERN_TOKEN");
		expect(screen.getAllByRole("button", { name: /Copy TOML/ })).toHaveLength(1);
		expect(screen.queryByRole("button", { name: /Copy JSON/ })).not.toBeInTheDocument();
	});

	it("keeps Codex TOML free of tokens in comments while manual HTTP JSON embeds one", () => {
		const codex = mcpSnippet("codex", "kern_secret_token");
		expect(codex).toContain("[mcp_servers.kern]");
		expect(codex).not.toContain("kern_secret_token");
		expect(codex).not.toContain("Authorization");
		const claude = mcpSnippet("claude", "kern_secret_token", "https://kern.example.test");
		expect(claude).toContain("https://kern.example.test/api/v1/mcp");
		expect(claude).toContain("Bearer kern_secret_token");
		expect(mcpSnippet("codex", "")).not.toContain("<kern_api_token>");
	});

	it("shows last-connected timestamps, expiry and never-expiring tokens", async () => {
		mockApi("owner");
		renderConnect();
		await screen.findByText("agent read-only");
		expect(screen.getAllByText("never connected").length).toBeGreaterThanOrEqual(1);
		expect(screen.getAllByText(/last connected/i).length).toBeGreaterThan(1);
		expect(document.body.textContent).toMatch(/ends .*from now/);
		expect(document.body.textContent).toContain("never expires");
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

	it("distinguishes token fetch errors with retry from empty results", async () => {
		const calls = mockApi("owner", undefined, { failTokenFetches: 1 });
		renderConnect();
		expect(await screen.findByText("Could not load agent tokens")).toBeInTheDocument();
		expect(screen.getByText("token list unavailable")).toBeInTheDocument();
		expect(screen.queryByText("No agent tokens yet")).not.toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: /Retry/ }));
		expect(await screen.findByText("agent read-only")).toBeInTheDocument();
		expect(
			calls.filter((c) => c.method === "GET" && c.path === "/api/v1/auth/tokens").length,
		).toBeGreaterThanOrEqual(2);
	});

	it("shows a distinct empty state when the token list is empty", async () => {
		mockApi("owner", undefined, { tokens: [] });
		renderConnect();
		expect(await screen.findByText("No agent tokens yet")).toBeInTheDocument();
		expect(screen.queryByText("Could not load agent tokens")).not.toBeInTheDocument();
	});

	it("creates a read-only scoped token, injects it once, and clears it on revoke", async () => {
		const calls = mockApi("owner");
		renderConnect();
		await screen.findByText("agent read-only");
		fireEvent.click(screen.getByRole("button", { name: /New token/ }));
		expect(screen.getByLabelText("Days until it ends")).toHaveAttribute("placeholder", "Never");
		fireEvent.change(screen.getByPlaceholderText("agent session"), {
			target: { value: "agent session" },
		});
		fireEvent.click(screen.getByRole("button", { name: "Create token" }));
		await waitFor(() => {
			const post = calls.find((c) => c.method === "POST" && c.path === "/api/v1/auth/tokens");
			expect(post).toBeTruthy();
			expect(post!.body).toMatchObject({ name: "agent session", scopes: ["read"], days: 0 });
		});
		expect(await screen.findByText("kern_new_secret_token")).toBeInTheDocument();
		expect(document.body.textContent).toContain("Bearer kern_new_secret_token");
		expect(document.body.textContent).toContain(
			"Manual HTTP snippets below now include this token",
		);
		expect(document.body.textContent).not.toContain("The snippets below now include this token");
		// Codex intentionally never embeds the bearer token in its TOML snippet.
		fireEvent.click(screen.getByRole("button", { name: "Codex" }));
		expect(document.querySelector("pre")?.textContent).not.toContain(
			"Bearer kern_new_secret_token",
		);
		expect(document.body.textContent).not.toContain("The snippets below now include this token");
		fireEvent.click(screen.getByRole("button", { name: "Claude Code" }));
		// The newly minted token row can be revoked without reloading, but only
		// after an explicit confirmation; cancellation must leave it intact.
		const revokeButton = await screen.findByRole("button", { name: "Revoke token agent session" });
		expect(revokeButton).not.toBeDisabled();
		fireEvent.click(revokeButton);
		const dialog = await screen.findByRole("dialog", { name: "Revoke agent session?" });
		expect(calls.some((c) => c.method === "DELETE" && c.path === "/api/v1/auth/tokens/t-3")).toBe(
			false,
		);
		fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(calls.some((c) => c.method === "DELETE" && c.path === "/api/v1/auth/tokens/t-3")).toBe(
			false,
		);
		fireEvent.click(revokeButton);
		const confirm = await screen.findByRole("dialog", { name: "Revoke agent session?" });
		fireEvent.click(within(confirm).getByRole("button", { name: "Revoke token" }));
		await waitFor(() =>
			expect(document.body.textContent).not.toContain("Bearer kern_new_secret_token"),
		);
		expect(await screen.findByText("Token agent session revoked.")).toBeInTheDocument();
		await waitFor(() => expect(screen.queryByText("agent session")).not.toBeInTheDocument());
		expect(document.body.textContent).toContain("Bearer <kern_api_token>");
		expect(calls.some((c) => c.method === "DELETE" && c.path === "/api/v1/auth/tokens/t-3")).toBe(
			true,
		);
	});
});
