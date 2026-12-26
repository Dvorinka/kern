import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { client } from "../lib/client";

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
		vi.clearAllMocks();
		const getMock = client.GET as unknown as {
			mockImplementation: (fn: (path: string) => Promise<unknown>) => void;
		};
		getMock.mockImplementation(async (path: string) => {
			if (path === "/orgs") return { data: { orgs: [] }, response: { ok: true } };
			if (path === "/overview")
				return { data: { overview: { jobs_running: 0 } }, response: { ok: true } };
			if (path === "/runners") return { data: { runners: [] }, response: { ok: true } };
			if (path === "/notifications") return { data: { notifications: [] }, response: { ok: true } };
			return { data: {}, response: { ok: true } };
		});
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

	it("keeps dock landmarks and visible run label aligned with accessible names", () => {
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		const dock = document.querySelector(".dock");
		expect(dock?.tagName).toBe("FOOTER");
		expect(dock).toHaveAccessibleName("Console navigation");
		const run = screen.getByRole("button", { name: "Run workflow" });
		expect(run).not.toHaveAttribute("aria-label");
	});

	it("opens every page from the dock menu, so a phone reaches them all", () => {
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		fireEvent.click(screen.getByRole("button", { name: /^More/ }));
		const pages = screen.getByRole("navigation", { name: "All pages" });
		for (const name of ["Overview", "Runs", "Fleet", "Secrets", "Settings", "Connect"])
			expect(within(pages).getByRole("link", { name })).toBeInTheDocument();
	});

	it("includes Connect in Ctrl+K search", () => {
		Element.prototype.scrollIntoView = vi.fn();
		mockUseAuth.mockReturnValue({
			user: { email: "admin@kern.local", role: "admin" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		render(<Layout />, { wrapper });
		fireEvent.keyDown(window, { key: "k", ctrlKey: true });
		const input = screen.getByPlaceholderText("Page, project, machine, commit title or #number");
		fireEvent.change(input, { target: { value: "connect" } });
		const connect = screen.getByRole("button", { name: /Connect/ });
		expect(connect).toHaveTextContent("Connect");
		expect(connect).toHaveTextContent(/MCP clients/i);
		fireEvent.click(connect);
	});

	it("shows the org switcher only for multi-org members and POSTs the switch", async () => {
		mockUseAuth.mockReturnValue({
			user: { id: "u1", email: "owner@kern.local", role: "owner", org_id: "org-a" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		const getMock = client.GET as unknown as {
			mockImplementation: (fn: (path: string) => Promise<unknown>) => void;
		};
		getMock.mockImplementation(async (path: string) => {
			if (path === "/orgs")
				return {
					data: {
						orgs: [
							{
								id: "org-a",
								slug: "acme",
								name: "Acme",
								role: "owner",
								active: true,
								created_at: "",
							},
							{
								id: "org-b",
								slug: "beta",
								name: "Beta",
								role: "admin",
								active: false,
								created_at: "",
							},
						],
					},
					response: { ok: true },
				};
			if (path === "/overview")
				return { data: { overview: { jobs_running: 0 } }, response: { ok: true } };
			if (path === "/runners") return { data: { runners: [] }, response: { ok: true } };
			if (path === "/notifications") return { data: { notifications: [] }, response: { ok: true } };
			return { data: {}, response: { ok: true } };
		});
		const postMock = client.POST as unknown as {
			mockResolvedValue: (value: unknown) => void;
		};
		postMock.mockResolvedValue({ data: {}, response: { ok: true } });
		render(<Layout />, { wrapper });
		const select = await screen.findByLabelText("Active organization");
		expect(select).toHaveValue("org-a");
		expect(screen.getByRole("option", { name: "Acme" })).toBeInTheDocument();
		expect(screen.getByRole("option", { name: "Beta" })).toBeInTheDocument();
		fireEvent.change(select, { target: { value: "org-b" } });
		await waitFor(() =>
			expect(client.POST).toHaveBeenCalledWith("/auth/switch-org", {
				body: { org_id: "org-b" },
			}),
		);
	});

	it("hides the org switcher for a single-org user", async () => {
		mockUseAuth.mockReturnValue({
			user: { id: "u1", email: "owner@kern.local", role: "owner", org_id: "org-a" },
			prefs: {},
			loading: false,
			logout: vi.fn(),
		});
		const getMock = client.GET as unknown as {
			mockImplementation: (fn: (path: string) => Promise<unknown>) => void;
		};
		getMock.mockImplementation(async (path: string) => {
			if (path === "/orgs")
				return {
					data: {
						orgs: [
							{
								id: "org-a",
								slug: "acme",
								name: "Acme",
								role: "owner",
								active: true,
								created_at: "",
							},
						],
					},
					response: { ok: true },
				};
			if (path === "/overview")
				return { data: { overview: { jobs_running: 0 } }, response: { ok: true } };
			if (path === "/runners") return { data: { runners: [] }, response: { ok: true } };
			if (path === "/notifications") return { data: { notifications: [] }, response: { ok: true } };
			return { data: {}, response: { ok: true } };
		});
		render(<Layout />, { wrapper });
		await waitFor(() =>
			expect(screen.getByRole("link", { name: "KERN overview" })).toBeInTheDocument(),
		);
		expect(screen.queryByLabelText("Active organization")).not.toBeInTheDocument();
	});
});
