import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { InvitesCard } from "./projects";

type StoredInvite = {
	id: string;
	project_id: string;
	project: string;
	created_by: string;
	profile: string;
	pull_request: number;
	github_login: string;
	token_ttl_seconds: number;
	max_concurrent_jobs: number;
	expires_at: string;
	claimed_at: string | null;
	token_id: string | null;
	revoked_at: string | null;
	created_at: string;
	state: string;
};

function invite(over: Partial<StoredInvite> = {}): StoredInvite {
	return {
		id: "inv-1",
		project_id: "p-1",
		project: "demo",
		created_by: "u-1",
		profile: "viewer",
		pull_request: 0,
		github_login: "octocat",
		token_ttl_seconds: 259200,
		max_concurrent_jobs: 1,
		expires_at: "2099-01-01T00:00:00Z",
		claimed_at: null,
		token_id: null,
		revoked_at: null,
		created_at: "2026-01-01T00:00:00Z",
		state: "pending",
		...over,
	};
}

describe("InvitesCard", () => {
	beforeAll(() => {
		if (typeof HTMLDialogElement !== "undefined") {
			if (!HTMLDialogElement.prototype.showModal) {
				HTMLDialogElement.prototype.showModal = function () {
					this.setAttribute("open", "");
				};
			}
			if (!HTMLDialogElement.prototype.close) {
				HTMLDialogElement.prototype.close = function () {
					this.removeAttribute("open");
					this.dispatchEvent(new Event("close"));
				};
			}
		}
	});
	afterEach(() => vi.unstubAllGlobals());

	it("creates an invite with a one-time link, lists status, and revokes", async () => {
		let invites: StoredInvite[] = [invite()];
		const createBodies: Record<string, unknown>[] = [];
		const deletes: string[] = [];
		vi.stubGlobal(
			"fetch",
			vi.fn(async (input: Request) => {
				const url = new URL(input.url);
				const path = url.pathname;
				if (path === "/api/v1/projects/demo/invites" && input.method === "GET") {
					return new Response(JSON.stringify({ invites }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					});
				}
				if (path === "/api/v1/projects/demo/invites" && input.method === "POST") {
					const body = JSON.parse(await input.clone().text()) as Record<string, unknown>;
					createBodies.push(body);
					const created = invite({
						id: "inv-2",
						profile: String(body.profile),
						pull_request: Number(body.pull_request),
						github_login: String(body.github_login),
						max_concurrent_jobs: Number(body.max_concurrent_jobs),
					});
					invites = [created, ...invites];
					return new Response(
						JSON.stringify({
							invite: created,
							url: "https://kern.example/invite/inv-2#ondemandsecret",
							accept_command:
								"kern invite accept 'https://kern.example/invite/inv-2#ondemandsecret'",
							device_flow: true,
						}),
						{ status: 201, headers: { "Content-Type": "application/json" } },
					);
				}
				if (path === "/api/v1/projects/demo/invites/inv-1" && input.method === "DELETE") {
					deletes.push("inv-1");
					invites = invites.map((i) =>
						i.id === "inv-1" ? { ...i, state: "revoked", revoked_at: "2026-01-02T00:00:00Z" } : i,
					);
					return new Response(JSON.stringify({ revoked: true }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					});
				}
				return new Response(JSON.stringify({}), { status: 404 });
			}),
		);

		const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(
			<QueryClientProvider client={qc}>
				<InvitesCard slug="demo" />
			</QueryClientProvider>,
		);

		const row = await screen.findByTestId("invite-row-inv-1");
		expect(within(row).getByText("pending")).toBeInTheDocument();
		expect(within(row).getByText(/@octocat/)).toBeInTheDocument();

		fireEvent.change(screen.getByLabelText(/GitHub login/i), { target: { value: "newdev" } });
		fireEvent.change(screen.getByLabelText(/PR #/i), { target: { value: "42" } });
		fireEvent.click(screen.getByRole("button", { name: "Create invite" }));

		const created = await screen.findByTestId("invite-created");
		expect(created).toHaveTextContent("Invite created for @newdev");
		expect(created).toHaveTextContent("https://kern.example/invite/inv-2#ondemandsecret");
		expect(created).toHaveTextContent("kern invite accept");
		expect(createBodies).toEqual([
			{
				profile: "contributor",
				pull_request: 42,
				github_login: "newdev",
				invite_ttl: "168h",
				token_ttl: "72h",
				max_concurrent_jobs: 1,
			},
		]);

		const original = screen.getByTestId("invite-row-inv-1");
		fireEvent.click(within(original).getByRole("button", { name: "Revoke" }));
		fireEvent.click(await screen.findByRole("button", { name: "Revoke invite" }));

		await waitFor(() => expect(deletes).toEqual(["inv-1"]));
		await waitFor(() =>
			expect(
				within(screen.getByTestId("invite-row-inv-1")).getByText("revoked"),
			).toBeInTheDocument(),
		);
	});
});
