import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ArtifactsPage } from "./artifacts";

const artifact = {
	id: "a-1",
	run_id: "run-1",
	job_id: "job-1",
	name: "dist.tar.gz",
	size_bytes: 2048,
	sha256: "deadbeefcafebabe",
	created_at: "2026-12-20T09:04:00Z",
	expires_at: null,
	run_number: 7,
	project_slug: "demo",
};

const provenance = {
	_type: "https://in-toto.io/Statement/v1",
	subject: [{ name: "dist.tar.gz", digest: { sha256: "deadbeefcafebabe" } }],
	predicateType: "https://slsa.dev/provenance/v1",
	predicate: {
		buildDefinition: {
			buildType: "https://kern.dev/build/v1",
			externalParameters: {
				artifact: "dist.tar.gz",
				artifact_size_bytes: 2048,
				artifact_created_at: "2026-12-20T09:04:00Z",
				repo: "acme/demo",
				ref: "refs/heads/main",
				sha: "abc123def456",
				workflow_name: "CI",
				workflow_path: ".github/workflows/ci.yml",
				run_id: "run-1",
				run_number: 7,
				actor: "octocat",
				event: "push",
			},
			internalParameters: {},
		},
		runDetails: {
			builder: {
				id: "kern-runner:r-1",
				name: "runner-1",
				runner_id: "r-1",
				version: "v1.2.3",
			},
			metadata: {
				invocationId: "run-1",
				run_created_at: "2026-12-20T09:00:00Z",
				startedOn: "2026-12-20T09:01:00Z",
				finishedOn: "2026-12-20T09:05:00Z",
				artifact_created_at: "2026-12-20T09:04:00Z",
			},
		},
	},
	attestation: "metadata",
	signed: false,
};

const releases = [
	{
		id: "rel-1",
		org_id: "org-1",
		project_id: "p-1",
		project_slug: "demo",
		tag: "v1.2.0",
		name: "Kern 1.2",
		sha: "abc123def456",
		run_id: "run-1",
		run_number: 7,
		prerelease: false,
		draft: false,
		notes: "release notes",
		published_at: "2026-12-20T10:00:00Z",
		created_at: "2026-12-20T09:00:00Z",
		updated_at: "2026-12-20T10:00:00Z",
	},
	{
		id: "rel-2",
		org_id: "org-1",
		project_id: "p-1",
		project_slug: "demo",
		tag: "v1.3.0-rc1",
		name: "Release candidate",
		sha: "1234567890ab",
		run_id: null,
		run_number: 0,
		prerelease: true,
		draft: false,
		notes: "",
		published_at: null,
		created_at: "2026-12-21T10:00:00Z",
		updated_at: "2026-12-21T10:00:00Z",
	},
];

function renderPage() {
	const calls: string[] = [];
	vi.stubGlobal(
		"fetch",
		vi.fn(async (input: Request) => {
			const url = new URL(input.url);
			calls.push(`${input.method.toUpperCase()} ${url.pathname}`);
			const json = (payload: unknown) =>
				new Response(JSON.stringify(payload), {
					status: 200,
					headers: { "Content-Type": "application/json" },
				});
			if (url.pathname === "/api/v1/artifacts") {
				return json({
					artifacts: [artifact],
					stats: { count: 1, bytes: 2048, largest: 2048, runs: 1 },
				});
			}
			if (url.pathname === "/api/v1/artifacts/a-1/provenance") {
				return json(provenance);
			}
			if (url.pathname === "/api/v1/releases") {
				return json({ releases });
			}
			return new Response(JSON.stringify({ error: { code: "not_found", message: "not found" } }), {
				status: 404,
				headers: { "Content-Type": "application/json" },
			});
		}),
	);
	const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(
		<QueryClientProvider client={qc}>
			<MemoryRouter initialEntries={["/artifacts"]}>
				<ArtifactsPage />
			</MemoryRouter>
		</QueryClientProvider>,
	);
	return { calls };
}

describe("ArtifactsPage provenance and releases", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("inspects and downloads artifact provenance with an unsigned metadata label", async () => {
		const { calls } = renderPage();
		expect(await screen.findByText("dist.tar.gz")).toBeInTheDocument();
		const toggle = screen.getByRole("button", { name: "Provenance for dist.tar.gz" });
		expect(toggle).toHaveAttribute("aria-expanded", "false");
		fireEvent.click(toggle);
		expect(
			await screen.findByText(/Metadata attestation \(metadata\)\. It is not signed/),
		).toBeInTheDocument();
		expect(screen.getByText("deadbeefcafebabe")).toBeInTheDocument();
		expect(screen.getByText("kern-runner:r-1 (v1.2.3)")).toBeInTheDocument();
		expect(screen.getByText("acme/demo @ refs/heads/main")).toBeInTheDocument();
		expect(screen.getByText("run-1 #7")).toBeInTheDocument();
		const dl = screen.getByRole("link", { name: /Download JSON/ });
		expect(dl).toHaveAttribute("href", "/api/v1/artifacts/a-1/provenance");
		expect(dl).toHaveAttribute("download", "dist.tar.gz.provenance.json");
		await waitFor(() => {
			expect(calls).toContain("GET /api/v1/artifacts/a-1/provenance");
		});
		fireEvent.click(toggle);
		expect(toggle).toHaveAttribute("aria-expanded", "false");
	});

	it("switches to the Releases tab and shows the recorded ledger", async () => {
		const { calls } = renderPage();
		const tab = await screen.findByRole("tab", { name: "Releases" });
		fireEvent.click(tab);
		expect(await screen.findByText("v1.2.0")).toBeInTheDocument();
		expect(screen.getByText("Kern 1.2")).toBeInTheDocument();
		expect(screen.getByText("published")).toBeInTheDocument();
		expect(screen.getByText("prerelease")).toBeInTheDocument();
		expect(screen.getByRole("link", { name: "run #7" })).toHaveAttribute("href", "/runs/run-1");
		expect(screen.getByText("v1.3.0-rc1")).toBeInTheDocument();
		await waitFor(() => {
			expect(calls).toContain("GET /api/v1/releases");
		});
	});
});
