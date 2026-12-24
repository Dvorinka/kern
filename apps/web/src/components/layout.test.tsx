import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

// Mock the auth context to simulate a loading state and an authenticated state.
const mockUseAuth = vi.fn();
vi.mock("../lib/auth", () => ({
	useAuth: () => mockUseAuth(),
}));

// Mock the API client so no real network calls are made.
vi.mock("../lib/client", () => ({
	client: {
		GET: vi.fn().mockResolvedValue({ data: {}, response: { ok: true } }),
		PUT: vi.fn().mockResolvedValue({ data: {}, response: { ok: true } }),
		POST: vi.fn().mockResolvedValue({ data: {}, response: { ok: true } }),
	},
	unwrap: (r: { data?: unknown }) => r.data,
}));

// Mock child components that pull in heavy deps or make their own queries.
vi.mock("./notifications", () => ({
	NotificationsBell: () => <button type="button" aria-label="Notifications" />,
}));
vi.mock("./fan/dialog", () => ({
	Dialog: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));
vi.mock("./fan/trigger-dialog", () => ({
	RunWorkflowDialog: () => null,
}));

import { Layout } from "./layout";

function wrapper({ children }: { children: ReactNode }) {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return (
		<QueryClientProvider client={qc}>
			<MemoryRouter>{children}</MemoryRouter>
		</QueryClientProvider>
	);
}

describe("Layout shell", () => {
	beforeEach(() => {
		mockUseAuth.mockReset();
		localStorage.clear();
		document.documentElement.removeAttribute("data-theme");
		document.documentElement.removeAttribute("data-reduce-motion");
		document.documentElement.removeAttribute("data-density");
	});
	afterEach(() => vi.unstubAllGlobals());

	it("renders a branded loading state with role=status while auth resolves", () => {
		mockUseAuth.mockReturnValue({
			user: null,
			prefs: null,
			loading: true,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		const status = screen.getByRole("status", { name: "Loading KERN" });
		expect(status).toBeInTheDocument();
		expect(status).toHaveClass("fan-loading");
		expect(screen.getByText("KERN")).toBeInTheDocument();
		expect(screen.getByText("Loading your console...")).toBeInTheDocument();
		// Brand mark SVG is present inside the loading state.
		expect(status.querySelector(".fan-loading-mark svg")).not.toBeNull();
	});

	it("renders a skip-to-content link targeting the main element", () => {
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		const skip = screen.getByRole("link", { name: "Skip to content" });
		expect(skip).toBeInTheDocument();
		expect(skip).toHaveAttribute("href", "#fan-main");
		expect(skip).toHaveClass("fan-skip-link");
		// The main landmark carries the matching id.
		expect(document.getElementById("fan-main")).not.toBeNull();
		expect(document.getElementById("fan-main")?.tagName).toBe("MAIN");
	});

	it("brand wordmark has no dynamic inline letter-spacing (no layout shift)", () => {
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		const brand = screen.getByRole("link", { name: "KERN overview" });
		const wordmark = brand.querySelector("b");
		expect(wordmark).not.toBeNull();
		// The old code set an inline letter-spacing based on queue count,
		// causing cumulative layout shift as the count polled.
		expect(wordmark!.getAttribute("style")).toBeNull();
	});

	it("renders the mobile bottom navigation landmark", () => {
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		expect(screen.getByRole("navigation", { name: "Mobile navigation" })).toBeInTheDocument();
		expect(screen.getByRole("navigation", { name: "Main" })).toBeInTheDocument();
	});
});
