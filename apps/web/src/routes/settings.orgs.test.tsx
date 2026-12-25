import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

import { OrganizationsCard } from "./settings";

interface StubOptions {
	allowCreate: boolean;
	orgs: Record<string, unknown>[];
}

function jsonResponse(body: unknown, status = 200) {
	return new Response(JSON.stringify(body), {
		status,
		headers: { "Content-Type": "application/json" },
	});
}

function stubOrgsApi(opts: StubOptions) {
	const calls: { method: string; path: string; body: unknown }[] = [];
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const url = new URL(input.url);
			const method = input.method.toUpperCase();
			let body: unknown = undefined;
			if (method !== "GET") {
				const raw = await input.clone().text();
				body = raw ? JSON.parse(raw) : undefined;
			}
			calls.push({ method, path: url.pathname, body });
			if (url.pathname === "/api/v1/meta") {
				return jsonResponse({
					name: "KERN",
					version: "v0.30.0",
					env: "production",
					source_max_bytes: 1024,
					previews: false,
					oidc_enabled: false,
					oidc_issuer: "",
					oidc_default_role: "",
					oidc_jit: false,
					allow_org_create: opts.allowCreate,
				});
			}
			if (url.pathname === "/api/v1/orgs" && method === "GET") {
				return jsonResponse({ orgs: opts.orgs });
			}
			if (url.pathname === "/api/v1/orgs" && method === "POST") {
				return jsonResponse({ org: { id: "org-new", name: "New", slug: "new" } }, 201);
			}
			if (url.pathname === "/api/v1/auth/switch-org" && method === "POST") {
				return jsonResponse({ user: { org_id: "org-b" }, org: { id: "org-b" } });
			}
			return jsonResponse({ error: { code: "not_found", message: "nope" } }, 404);
		}),
	);
	return calls;
}

function wrapper({ children }: { children: ReactNode }) {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return (
		<QueryClientProvider client={qc}>
			<MemoryRouter>{children}</MemoryRouter>
		</QueryClientProvider>
	);
}

const twoOrgs = [
	{ id: "org-a", slug: "acme", name: "Acme", role: "owner", active: true, created_at: "" },
	{ id: "org-b", slug: "beta", name: "Beta", role: "admin", active: false, created_at: "" },
];

describe("OrganizationsCard", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("lists orgs, switches the active org, and creates a new org when allowed", async () => {
		const calls = stubOrgsApi({ allowCreate: true, orgs: twoOrgs });
		render(<OrganizationsCard />, { wrapper });
		await waitFor(() => expect(screen.getByText("Acme")).toBeInTheDocument());
		expect(screen.getByText("active")).toBeInTheDocument();
		expect(screen.getByText("Beta")).toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Switch" }));
		await waitFor(() =>
			expect(calls).toContainEqual({
				method: "POST",
				path: "/api/v1/auth/switch-org",
				body: { org_id: "org-b" },
			}),
		);

		fireEvent.click(screen.getByRole("button", { name: "New organization" }));
		fireEvent.change(screen.getByPlaceholderText("organization name"), {
			target: { value: "New Org" },
		});
		fireEvent.change(screen.getByPlaceholderText("slug (optional)"), {
			target: { value: "new-org" },
		});
		fireEvent.click(screen.getByRole("button", { name: "Create" }));
		await waitFor(() =>
			expect(calls).toContainEqual({
				method: "POST",
				path: "/api/v1/orgs",
				body: { name: "New Org", slug: "new-org" },
			}),
		);
	});

	it("hides org creation when KERN_ALLOW_ORG_CREATE is off", async () => {
		stubOrgsApi({ allowCreate: false, orgs: twoOrgs.slice(0, 1) });
		render(<OrganizationsCard />, { wrapper });
		await waitFor(() => expect(screen.getByText("Acme")).toBeInTheDocument());
		expect(screen.queryByRole("button", { name: "New organization" })).not.toBeInTheDocument();
		expect(screen.getByText(/KERN_ALLOW_ORG_CREATE=false/)).toBeInTheDocument();
		expect(screen.getByText("active")).toBeInTheDocument();
	});
});
