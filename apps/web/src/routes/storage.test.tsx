import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { StoragePage } from "./storage";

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
			builder: { id: "kern-runner:r-1", name: "runner-1", runner_id: "r-1", version: "v1.2.3" },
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
];

const cacheEntry = {
	id: "c-1",
	key: "linux-build-v1",
	project_id: "p-1",
	scope: "branches",
	size_bytes: 1024000,
	last_used_at: "2026-01-01T00:00:00Z",
	created_at: "2026-01-01T00:00:00Z",
};

type PruneBody = { dry_run?: boolean; older_than_seconds?: number; project?: string };

function renderStorage(entry = "/storage", opts: { diagnostics?: number } = {}) {
	const calls: string[] = [];
	const pruneBodies: PruneBody[] = [];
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
			if (url.pathname === "/api/v1/artifacts/a-1/provenance") return json(provenance);
			if (url.pathname === "/api/v1/releases") return json({ releases });
			if (url.pathname === "/api/v1/projects") {
				return json({
					projects: [
						{ id: "p-1", slug: "demo", name: "Demo" },
						{ id: "p-2", slug: "other", name: "Other" },
					],
				});
			}
			if (url.pathname === "/api/v1/cache") {
				return json({
					entries: [cacheEntry],
					stats: { count: 1, bytes: 1024000, projects: 1, largest: 1024000 },
				});
			}
			if (url.pathname === "/api/v1/system/diagnostics") {
				if (opts.diagnostics) {
					return new Response(JSON.stringify({ error: { code: "forbidden", message: "no" } }), {
						status: opts.diagnostics,
						headers: { "Content-Type": "application/json" },
					});
				}
				return json({
					generated_at: "2026-12-28T00:00:00Z",
					database_bytes: 612000000,
					tables: [],
					org_row_counts: {},
					storage: {
						artifact_count: 3,
						artifact_bytes: 5000,
						cache_count: 2,
						cache_bytes: 4000,
						step_log_count: 1,
						step_log_bytes: 100,
						run_count: 9,
						job_count: 12,
					},
					blob_store: {
						backend: "filesystem",
						used_bytes: 9000,
						total_bytes: 20000,
						free_bytes: 11000,
						min_free_percent: 15,
					},
				});
			}
			if (url.pathname === "/api/v1/artifacts/prune" || url.pathname === "/api/v1/cache/prune") {
				const body = JSON.parse((await input.clone().text()) || "{}") as PruneBody;
				pruneBodies.push(body);
				return json({
					dry_run: body.dry_run === true,
					entries: 3,
					bytes: 4096,
					blobs: 3,
					blobs_deleted: body.dry_run === true ? 0 : 3,
				});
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
			<MemoryRouter initialEntries={[entry]}>
				<StoragePage />
			</MemoryRouter>
		</QueryClientProvider>,
	);
	return { calls, pruneBodies };
}

describe("StoragePage", () => {
	afterEach(() => vi.unstubAllGlobals());

	it("lists files and inspects artifact provenance", async () => {
		renderStorage("/storage");
		expect(await screen.findByText("dist.tar.gz")).toBeInTheDocument();
		const toggle = screen.getByRole("button", { name: "Provenance for dist.tar.gz" });
		expect(toggle).toHaveAttribute("aria-expanded", "false");
		fireEvent.click(toggle);
		expect(
			await screen.findByText(/Metadata attestation \(metadata\)\. It is not signed/),
		).toBeInTheDocument();
		expect(screen.getByText("deadbeefcafebabe")).toBeInTheDocument();
		expect(screen.getByText("kern-runner:r-1 (v1.2.3)")).toBeInTheDocument();
		const dl = screen.getByRole("link", { name: /Download JSON/ });
		expect(dl).toHaveAttribute("download", "dist.tar.gz.provenance.json");
	});

	it("switches tabs in one page", async () => {
		renderStorage("/storage");
		await screen.findByText("dist.tar.gz");
		fireEvent.click(screen.getByRole("tab", { name: "Releases" }));
		expect(await screen.findByText("v1.2.0")).toBeInTheDocument();
		expect(screen.getByText("published")).toBeInTheDocument();
		fireEvent.click(screen.getByRole("tab", { name: "Cache" }));
		expect(await screen.findByText("linux-build-v1")).toBeInTheDocument();
		expect(
			screen.getByRole("button", { name: "Evict cache entry linux-build-v1" }),
		).toBeInTheDocument();
		expect(screen.getByRole("meter", { name: "Cache size for linux-build-v1" })).toHaveAttribute(
			"aria-valuenow",
			"100",
		);
	});

	it("opens on the legacy cache link's tab", async () => {
		renderStorage("/storage?tab=cache");
		expect(await screen.findByText("linux-build-v1")).toBeInTheDocument();
	});

	it("filters files by project", async () => {
		renderStorage("/storage");
		await screen.findByText("dist.tar.gz");
		fireEvent.change(screen.getByRole("combobox", { name: "Project" }), {
			target: { value: "other" },
		});
		expect(await screen.findByText("No file matches")).toBeInTheDocument();
	});

	it("previews a bulk prune before deleting", async () => {
		const { pruneBodies } = renderStorage("/storage?tab=disk");
		expect(await screen.findByText(/used of/)).toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Prune artifacts" }));
		const dialog = await screen.findByRole("dialog", { name: "Prune artifacts" });
		fireEvent.click(withinButton(dialog, "Preview"));
		expect(await screen.findByText(/3 artifacts would go/)).toBeInTheDocument();
		fireEvent.click(withinButton(dialog, "Delete 3"));
		await waitFor(() => expect(pruneBodies.length).toBe(2));
		expect(pruneBodies[0]?.dry_run).toBe(true);
		expect(pruneBodies[1]?.dry_run).toBe(false);
		expect(pruneBodies[0]?.older_than_seconds).toBe(2_592_000);
	});

	it("keeps bulk cleanup usable when diagnostics need admin", async () => {
		renderStorage("/storage?tab=disk", { diagnostics: 403 });
		expect(await screen.findByText(/needs the admin role/)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Prune artifacts" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Prune cache entries" })).toBeInTheDocument();
	});
});

function withinButton(scope: HTMLElement, name: string): HTMLButtonElement {
	const el = Array.from(scope.querySelectorAll("button")).find(
		(b) => b.textContent?.trim() === name,
	);
	if (!el) throw new Error(`no button named ${name}`);
	return el;
}
