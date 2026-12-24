import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

const mockLogin = vi.fn();
const mockNavigate = vi.fn();

vi.mock("../lib/auth", () => ({
	useAuth: () => ({ login: mockLogin }),
}));

vi.mock("react-router-dom", () => ({
	useNavigate: () => mockNavigate,
	useSearchParams: () => [new URLSearchParams()],
}));

import { LoginPage } from "./login";

function wrapper({ children }: { children: ReactNode }) {
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
}

function stubFetch(meta: Record<string, unknown> | null, loginOk = true) {
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const url = new URL(input.url);
			if (url.pathname === "/api/v1/meta") {
				if (meta === null) return new Response("{}", { status: 500 });
				return new Response(JSON.stringify(meta), {
					status: 200,
					headers: { "Content-Type": "application/json" },
				});
			}
			if (url.pathname === "/api/v1/auth/login") {
				if (loginOk) {
					return new Response(JSON.stringify({ ok: true }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					});
				}
				return new Response(JSON.stringify({ error: { code: "invalid", message: "no" } }), {
					status: 401,
					headers: { "Content-Type": "application/json" },
				});
			}
			return new Response("{}", { status: 404 });
		}),
	);
}

describe("LoginPage", () => {
	beforeEach(() => {
		mockLogin.mockReset();
		mockNavigate.mockReset();
		document.documentElement.dataset.theme = "paper";
	});
	afterEach(() => vi.unstubAllGlobals());

	it("renders the sign-in form with email and password fields", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		expect(screen.getByLabelText("Email")).toBeInTheDocument();
		expect(screen.getByLabelText("Password")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Sign in" })).toBeInTheDocument();
		expect(screen.getByRole("heading", { name: "Sign in" })).toBeInTheDocument();
	});

	it("renders the hero fan mark with interactive output nodes", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		expect(screen.getByRole("img", { name: /fan mark/i })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "check jobs" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "test jobs" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "build jobs" })).toBeInTheDocument();
	});

	it("renders the interactive kind legend and syncs hover with the hero", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		const legendBtn = screen.getByRole("button", { name: "Test" });
		expect(legendBtn).toHaveAttribute("aria-pressed", "false");
		fireEvent.mouseEnter(legendBtn);
		expect(legendBtn).toHaveAttribute("aria-pressed", "true");
		fireEvent.mouseLeave(legendBtn);
		expect(legendBtn).toHaveAttribute("aria-pressed", "false");
	});

	it("click pins the kind highlight until clicked again", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		const legendBtn = screen.getByRole("button", { name: "Test" });
		// Click pins: stays pressed after mouse leave.
		fireEvent.click(legendBtn);
		fireEvent.mouseLeave(legendBtn);
		expect(legendBtn).toHaveAttribute("aria-pressed", "true");
		// Click again unpins.
		fireEvent.click(legendBtn);
		fireEvent.mouseLeave(legendBtn);
		expect(legendBtn).toHaveAttribute("aria-pressed", "false");
	});

	it("toggles password visibility", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		const pwInput = screen.getByLabelText("Password");
		expect(pwInput).toHaveAttribute("type", "password");
		const toggle = screen.getByRole("button", { name: "Show password" });
		fireEvent.click(toggle);
		expect(pwInput).toHaveAttribute("type", "text");
		expect(screen.getByRole("button", { name: "Hide password" })).toBeInTheDocument();
	});

	it("toggles the color theme and persists the choice", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		const toggle = screen.getByRole("button", { name: /switch to ink theme/i });
		fireEvent.click(toggle);
		expect(document.documentElement.dataset.theme).toBe("ink");
		expect(localStorage.getItem("kern-theme")).toBe("ink");
		expect(screen.getByRole("button", { name: /switch to paper theme/i })).toBeInTheDocument();
	});

	it("shows an error with role=alert on failed login", async () => {
		stubFetch(null, false);
		mockLogin.mockRejectedValue(new Error("invalid"));
		render(<LoginPage />, { wrapper });
		fireEvent.change(screen.getByLabelText("Email"), { target: { value: "a@b.c" } });
		fireEvent.change(screen.getByLabelText("Password"), { target: { value: "wrong" } });
		fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
		const alert = await screen.findByRole("alert");
		expect(alert).toHaveTextContent("Invalid email or password.");
		expect(screen.getByLabelText("Email")).toHaveAttribute("aria-invalid", "true");
	});

	it("navigates to next path on successful login", async () => {
		stubFetch(null, true);
		mockLogin.mockResolvedValue(undefined);
		render(<LoginPage />, { wrapper });
		fireEvent.change(screen.getByLabelText("Email"), { target: { value: "a@b.c" } });
		fireEvent.change(screen.getByLabelText("Password"), { target: { value: "secret" } });
		fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
		await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/", { replace: true }));
	});

	it("shows caps lock warning when caps lock is on", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		const pwInput = screen.getByLabelText("Password");
		const event = new KeyboardEvent("keydown", { key: "A", bubbles: true });
		Object.defineProperty(event, "getModifierState", {
			value: (key: string) => key === "CapsLock",
		});
		fireEvent(pwInput, event);
		expect(screen.getByText("Caps Lock is on.")).toBeInTheDocument();
	});

	it("renders meta badges when instance metadata is available", async () => {
		stubFetch({
			name: "kern",
			version: "v0.30.0",
			env: "production",
			source_max_bytes: 1024,
			previews: false,
		});
		render(<LoginPage />, { wrapper });
		await waitFor(() => {
			expect(screen.getAllByText("v0.30.0").length).toBeGreaterThan(0);
		});
		expect(screen.getAllByText("production").length).toBeGreaterThan(0);
	});

	it("renders feature highlights on the stage", () => {
		stubFetch(null);
		render(<LoginPage />, { wrapper });
		expect(screen.getByText("Your workflows, unchanged")).toBeInTheDocument();
		expect(screen.getByText("Your machines")).toBeInTheDocument();
		expect(screen.getByText("One binary + Postgres")).toBeInTheDocument();
	});

	it("shows the SSO link when OIDC is enabled and preserves next", async () => {
		stubFetch({
			name: "kern",
			version: "v0.30.0",
			env: "production",
			source_max_bytes: 1024,
			previews: false,
			oidc_enabled: true,
			oidc_issuer: "https://idp.example.com",
			oidc_default_role: "member",
			oidc_jit: false,
		});
		render(<LoginPage />, { wrapper });
		const sso = await screen.findByRole("link", { name: "Sign in with SSO" });
		expect(sso).toHaveAttribute("href", "/api/v1/auth/oidc/login?next=%2F");
		expect(screen.getByText("or use a local account")).toBeInTheDocument();
		// Local password login remains available as break-glass.
		expect(screen.getByLabelText("Email")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Sign in" })).toBeInTheDocument();
	});

	it("hides the SSO link when OIDC is disabled", async () => {
		stubFetch({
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
		render(<LoginPage />, { wrapper });
		await waitFor(() => {
			expect(screen.getAllByText("v0.30.0").length).toBeGreaterThan(0);
		});
		expect(screen.queryByRole("link", { name: "Sign in with SSO" })).not.toBeInTheDocument();
	});
});
