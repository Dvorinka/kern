import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

import { SSOCard } from "./settings";

function wrapper({ children }: { children: ReactNode }) {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
}

function stubMeta(meta: Record<string, unknown>) {
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const url = new URL(input.url);
			if (url.pathname === "/api/v1/meta") {
				return new Response(JSON.stringify(meta), {
					status: 200,
					headers: { "Content-Type": "application/json" },
				});
			}
			return new Response("{}", { status: 404 });
		}),
	);
}

describe("SSOCard", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("shows enabled SSO status details as read-only", async () => {
		stubMeta({
			name: "kern",
			version: "v0.30.0",
			env: "production",
			source_max_bytes: 1024,
			previews: false,
			oidc_enabled: true,
			oidc_issuer: "https://idp.example.com/realms/kern",
			oidc_default_role: "member",
			oidc_jit: true,
		});
		render(<SSOCard />, { wrapper });
		await waitFor(() => expect(screen.getByText("Enabled")).toBeInTheDocument());
		expect(screen.getByText("https://idp.example.com/realms/kern")).toBeInTheDocument();
		expect(screen.getByText("On")).toBeInTheDocument();
		expect(screen.getByText(/Roles sync from the IdP group map/)).toBeInTheDocument();
		expect(screen.queryByRole("button")).not.toBeInTheDocument();
	});

	it("shows disabled SSO state when not configured", async () => {
		stubMeta({
			name: "kern",
			version: "v0.30.0",
			env: "production",
			source_max_bytes: 1024,
			previews: false,
			oidc_enabled: false,
			oidc_issuer: "",
			oidc_default_role: "",
			oidc_jit: false,
		});
		render(<SSOCard />, { wrapper });
		await waitFor(() => expect(screen.getByText("Disabled")).toBeInTheDocument());
		expect(screen.getByText(/client settings on the API host to enable it/)).toBeInTheDocument();
		expect(screen.queryByText("Enabled")).not.toBeInTheDocument();
	});
});
