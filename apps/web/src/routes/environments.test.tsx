import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AuthProvider } from "../lib/auth";
import { EnvironmentsPage } from "./environments";

type MockDeployment = {
	id: string;
	project_id: string;
	environment_id: string;
	environment_name: string;
	run_id: string;
	job_id: string;
	ref: string;
	sha: string;
	status: string;
	url: string;
	approvals: unknown[];
	required_approvals: number;
	reviewer_emails: string[];
	wait_until: string | null;
	run_number: number;
	project_slug: string;
	job_name: string;
	created_at: string;
	completed_at: string | null;
	promoted_from_env?: string;
	rollback_of?: string | null;
	health_status?: string;
	health_detail?: string;
};

function env(name: string) {
	return {
		id: `env-${name}`,
		project_id: "p-1",
		name,
		protected: false,
		required_approvals: 0,
		reviewers: [],
		reviewer_emails: [],
		wait_minutes: 0,
		branch_policy: "all",
		branch_patterns: [],
		created_at: "2026-01-01T00:00:00Z",
	};
}

function deployment(over: Partial<MockDeployment> = {}): MockDeployment {
	return {
		id: "dep-1",
		project_id: "p-1",
		environment_id: "env-staging",
		environment_name: "staging",
		run_id: "run-1",
		job_id: "job-1",
		ref: "refs/heads/main",
		sha: "abcdef1234567890",
		status: "success",
		url: "",
		approvals: [],
		required_approvals: 0,
		reviewer_emails: [],
		wait_until: null,
		run_number: 3,
		project_slug: "demo",
		job_name: "deploy",
		created_at: "2026-01-01T00:00:00Z",
		completed_at: "2026-01-01T00:05:00Z",
		...over,
	};
}

function renderPage(role: "owner" | "member" = "owner", deployments: MockDeployment[] = []) {
	const calls: { method: string; path: string; body: unknown }[] = [];
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const url = new URL(input.url);
			const method = input.method.toUpperCase();
			let body: unknown = null;
			if (input.body) {
				const text = await input.clone().text();
				try {
					body = text ? JSON.parse(text) : null;
				} catch {
					body = text;
				}
			}
			calls.push({ method, path: url.pathname, body });
			const json = (payload: unknown, status = 200) =>
				new Response(JSON.stringify(payload), {
					status,
					headers: { "Content-Type": "application/json" },
				});
			if (url.pathname === "/api/v1/auth/me") {
				return json({
					user: {
						id: "u-1",
						email: "dev@example.com",
						name: "Dev",
						org_id: "o-1",
						role,
						created_at: "2026-01-01T00:00:00Z",
					},
					prefs: {},
					...(role === "member" ? { grant: { scopes: ["read"] } } : {}),
				});
			}
			if (url.pathname === "/api/v1/projects" && method === "GET") {
				return json({ projects: [{ id: "p-1", slug: "demo", name: "Demo" }] });
			}
			if (url.pathname === "/api/v1/projects/demo/environments" && method === "GET") {
				return json({ environments: [env("staging"), env("prod")] });
			}
			if (url.pathname === "/api/v1/deployments" && method === "GET") {
				return json({ deployments });
			}
			if (url.pathname === "/api/v1/projects/demo/environments/prod/promote" && method === "POST") {
				return json({ run: { id: "run-promoted" }, source_deployment: deployments[0] }, 201);
			}
			if (url.pathname === "/api/v1/deployments/dep-prod/rollback" && method === "POST") {
				return json({ run: { id: "run-rollback" } }, 201);
			}
			return json({ error: { code: "not_found", message: "not found" } }, 404);
		}),
	);
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(
		<QueryClientProvider client={qc}>
			<MemoryRouter initialEntries={["/environments?project=demo"]}>
				<AuthProvider>
					<EnvironmentsPage />
				</AuthProvider>
			</MemoryRouter>
		</QueryClientProvider>,
	);
	return { calls, view };
}

describe("EnvironmentsPage deployments", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("promotes a successful deployment into another environment", async () => {
		const { calls } = renderPage("owner", [deployment()]);
		const select = await screen.findByLabelText("Promote staging deployment to");
		fireEvent.change(select, { target: { value: "prod" } });
		const button = within(select.closest("span") as HTMLElement).getByRole("button", {
			name: "Promote",
		});
		expect(button).toBeEnabled();
		fireEvent.click(button);
		await waitFor(() => {
			const call = calls.find((c) => c.path.endsWith("/promote"));
			expect(call).toBeTruthy();
			expect(call?.method).toBe("POST");
			expect(call?.body).toEqual({
				from_env: "staging",
				run_id: "run-1",
				sha: "abcdef1234567890",
			});
		});
	});

	it("rolls back a deployment from the history timeline", async () => {
		const { calls } = renderPage("owner", [
			deployment({
				id: "dep-prod",
				run_id: "run-prod",
				environment_id: "env-prod",
				environment_name: "prod",
				rollback_of: "dep-old",
				health_status: "unhealthy",
				health_detail: "expected HTTP 200, got HTTP 503",
			}),
		]);
		expect(await screen.findByText("rollback of dep-old")).toBeInTheDocument();
		expect(await screen.findByText("health:unhealthy")).toBeInTheDocument();
		const rollback = screen.getByRole("button", { name: "Rollback" });
		expect(rollback).toBeEnabled();
		fireEvent.click(rollback);
		await waitFor(() => {
			const call = calls.find((c) => c.path === "/api/v1/deployments/dep-prod/rollback");
			expect(call).toBeTruthy();
			expect(call?.method).toBe("POST");
		});
	});

	it("shows promotion lineage and read-only gating for read tokens", async () => {
		renderPage("member", [
			deployment({
				id: "dep-promoted",
				promoted_from_env: "staging",
				health_status: "healthy",
			}),
		]);
		expect(await screen.findByText("from staging")).toBeInTheDocument();
		expect(await screen.findByText("health:healthy")).toBeInTheDocument();
		const select = await screen.findByLabelText("Promote staging deployment to");
		expect(select).toBeDisabled();
		const promote = within(select.closest("span") as HTMLElement).getByRole("button", {
			name: "Promote",
		});
		const rollback = screen.getByRole("button", { name: "Rollback" });
		expect(promote).toBeDisabled();
		expect(rollback).toBeDisabled();
	});
});
