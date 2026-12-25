import { expect, type APIRequestContext, type Page } from "@playwright/test";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export const BASE_URL = process.env.KERN_E2E_URL ?? "http://127.0.0.1:8080";
export const ADMIN_EMAIL = process.env.KERN_E2E_EMAIL ?? "admin@kern.local";
export const ADMIN_PASSWORD = process.env.KERN_E2E_PASSWORD ?? "kern-admin-password";
export const RUNNER_JOIN_TOKEN = process.env.KERN_E2E_RUNNER_JOIN_TOKEN ?? "kern-runner-join";

export async function login(page: Page, email = ADMIN_EMAIL, password = ADMIN_PASSWORD) {
	await page.goto("/login");
	await page.getByLabel("Email").fill(email);
	// Use #pw since getByLabel("Password") also matches the "Show password"
	// toggle button's aria-label on the polished login page.
	await page.locator("#pw").fill(password);
	await page.getByRole("button", { name: "Sign in" }).click();
	await expect(page).toHaveURL(/\/$|\/\?/);
	await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
}

export interface SeededProject {
	slug: string;
	projectId: string;
	workflowId: string;
	runId?: string;
}

const WORKFLOW = `name: E2E CI
on: [workflow_dispatch]
jobs:
  build:
    runs-on: [self-hosted, linux]
    steps:
      - name: Compile
        run: echo compile
      - name: Test
        run: echo test
  lint:
    runs-on: [self-hosted, linux]
    steps:
      - name: Lint
        run: echo lint
`;

// seedProject creates a project backed by a temporary local checkout and
// syncs the E2E workflow through the real API.
export async function seedProject(
	request: APIRequestContext,
	prefix = "e2e",
): Promise<SeededProject> {
	const suffix = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
	const slug = `${prefix}-${suffix}`.toLowerCase();
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), "kern-e2e-repo-"));
	fs.mkdirSync(path.join(dir, ".github", "workflows"), { recursive: true });
	fs.writeFileSync(path.join(dir, ".github", "workflows", "e2e.yml"), WORKFLOW);
	const create = await request.post("/api/v1/projects", {
		data: { slug, name: `E2E ${suffix}`, local_path: dir },
	});
	expect(create.status(), await create.text()).toBe(201);
	const created = (await create.json()) as { project: { id: string } };
	const sync = await request.post(`/api/v1/projects/${slug}/sync`);
	expect(sync.ok(), await sync.text()).toBeTruthy();
	const wfs = (await (await request.get(`/api/v1/projects/${slug}/workflows`)).json()) as {
		workflows: { id: string }[];
	};
	expect(wfs.workflows.length).toBeGreaterThan(0);
	return { slug, projectId: created.project.id, workflowId: wfs.workflows[0]!.id };
}

export interface SeededRunner {
	id: string;
	name: string;
	token: string;
}

export async function registerRunner(
	request: APIRequestContext,
	name: string,
): Promise<SeededRunner> {
	const res = await request.post("/api/v1/runners/register", {
		data: {
			join_token: RUNNER_JOIN_TOKEN,
			name,
			hostname: `${name}.local`,
			os: "linux",
			arch: "amd64",
			cpus: 4,
			memory_bytes: 8 * 1024 ** 3,
			disk_bytes: 100 * 1024 ** 3,
			labels: ["linux"],
			version: "0.30.0",
			executor: "host",
			concurrency: 2,
		},
	});
	expect(res.status(), await res.text()).toBe(201);
	const body = (await res.json()) as { runner_id: string; name: string; token: string };
	return { id: body.runner_id, name: body.name, token: body.token };
}

async function runnerPost(
	request: APIRequestContext,
	token: string,
	pathname: string,
	data?: unknown,
	contentType = "application/json",
) {
	const payload =
		data === undefined ? undefined : typeof data === "string" ? data : JSON.stringify(data);
	const res = await request.post(`/api/v1${pathname}`, {
		headers: {
			Authorization: `Bearer ${token}`,
			...(payload !== undefined ? { "Content-Type": contentType } : {}),
		},
		...(payload !== undefined ? { data: payload } : {}),
	});
	expect(res.ok(), `${pathname} failed: ${res.status()} ${await res.text()}`).toBeTruthy();
	return res;
}

async function simulateJob(
	request: APIRequestContext,
	token: string,
	claim: {
		job: { id: string; key: string; name: string };
		steps: { number: number; name: string }[];
	},
) {
	const failingJob = `${claim.job.key} ${claim.job.name}`.toLowerCase().includes("build");
	const steps = claim.steps;
	for (let i = 0; i < steps.length; i++) {
		const step = steps[i]!;
		await runnerPost(request, token, `/runners/jobs/${claim.job.id}/steps/${step.number}/start`);
		const failStep = failingJob && i === steps.length - 1;
		const log = failStep
			? "Compile stage\nboom e2e failure\n##[error]boom e2e failure\n"
			: `${step.name} output\nplain success line\n`;
		await runnerPost(
			request,
			token,
			`/runners/jobs/${claim.job.id}/steps/${step.number}/logs`,
			log,
			"text/plain",
		);
		await runnerPost(request, token, `/runners/jobs/${claim.job.id}/steps/${step.number}/finish`, {
			conclusion: failStep ? "failure" : "success",
			...(failStep
				? {
						exit_code: 1,
						diagnosis: {
							kind: "script_failure",
							summary: "E2E injected failure",
							suggestion: "Fix the E2E fixture script",
							agent_prompt: "Fix the E2E fixture script",
							fixable: false,
						},
					}
				: { exit_code: 0 }),
		});
	}
	await runnerPost(request, token, `/runners/jobs/${claim.job.id}/finish`, {
		conclusion: failingJob ? "failure" : "success",
		error: failingJob ? "e2e injected failure" : "",
		outputs: {},
		metrics: {},
	});
}

// seedProjectWithRun triggers workflow_dispatch and drives the real runner
// claim/step/finish HTTP protocol so the run contains failed and passed jobs
// with persisted logs (no mocked backend responses).
export async function seedProjectWithRun(
	request: APIRequestContext,
	prefix = "e2e-run",
): Promise<SeededProject> {
	const project = await seedProject(request, prefix);
	const runnerName = `e2e-sim-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
	const runner = await registerRunner(request, runnerName);
	const trigger = await request.post(
		`/api/v1/projects/${project.slug}/workflows/${project.workflowId}/runs`,
		{
			data: {
				event: "workflow_dispatch",
				ref: "refs/heads/main",
				commit_message: "e2e smoke commit",
			},
		},
	);
	expect(trigger.status(), await trigger.text()).toBe(201);
	const runId = ((await trigger.json()) as { run: { id: string } }).run.id;
	let claimedForRun = 0;
	for (let attempt = 0; attempt < 60 && claimedForRun < 2; attempt++) {
		const res = await request.post("/api/v1/runners/claim?wait=0", {
			headers: { Authorization: `Bearer ${runner.token}` },
		});
		if (res.status() === 204) {
			await new Promise((r) => setTimeout(r, 200));
			continue;
		}
		expect(res.status(), await res.text()).toBe(200);
		const claim = (await res.json()) as {
			run: { id: string };
			job: { id: string; key: string; name: string };
			steps: { number: number; name: string }[];
		};
		if (claim.run.id !== runId) {
			// Drain a leftover queued job from an earlier run so it cannot starve
			// this fixture's jobs when the same disposable database is reused.
			await runnerPost(request, runner.token, `/runners/jobs/${claim.job.id}/finish`, {
				conclusion: "success",
				error: "",
				outputs: {},
				metrics: {},
			});
			continue;
		}
		claimedForRun++;
		await simulateJob(request, runner.token, claim);
	}
	expect(claimedForRun, "claimed both E2E jobs").toBe(2);
	await expect
		.poll(
			async () =>
				(
					(await (await request.get(`/api/v1/runs/${runId}`)).json()) as {
						run: { status: string };
					}
				).run.status,
			{ timeout: 20_000 },
		)
		.toBe("completed");
	return { ...project, runId };
}
