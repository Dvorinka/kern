import { expect, test, type Browser } from "@playwright/test";
import {
	ADMIN_EMAIL,
	ADMIN_PASSWORD,
	BASE_URL,
	login,
	registerRunner,
	seedProjectWithRun,
	type SeededProject,
} from "./helpers";

test.describe.configure({ mode: "serial" });

let seeded: SeededProject;
const browserErrors: string[] = [];
const unauthorizedConsoleErrors: string[] = [];
let unauthorizedProbes = 0;

test.beforeAll(async ({ request }) => {
	const res = await request.post("/api/v1/auth/login", {
		data: { email: ADMIN_EMAIL, password: ADMIN_PASSWORD },
	});
	expect(res.ok()).toBeTruthy();
	seeded = await seedProjectWithRun(request);
});

test.beforeEach(async ({ page }) => {
	await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
	page.on("pageerror", (err) => browserErrors.push(`pageerror: ${err.message}`));
	page.on("response", (res) => {
		if (res.status() === 401) unauthorizedProbes++;
	});
	page.on("console", (msg) => {
		if (msg.type() !== "error") return;
		const text = msg.text();
		// The auth provider probes /auth/me on the login route by design; its
		// 401 resource message is expected (counted against auth/me responses).
		if (text.includes("Failed to load resource: the server responded with a status of 401")) {
			unauthorizedConsoleErrors.push(text);
			return;
		}
		browserErrors.push(`console: ${text}`);
	});
});

test.afterEach(() => {
	expect(browserErrors, "browser console errors").toEqual([]);
	expect(unauthorizedConsoleErrors.length, "unexpected 401 resource errors").toBeLessThanOrEqual(
		unauthorizedProbes,
	);
	browserErrors.length = 0;
	unauthorizedConsoleErrors.length = 0;
	unauthorizedProbes = 0;
});

async function loginSecond(browser: Browser) {
	const context = await browser.newContext({
		baseURL: BASE_URL,
		viewport: { width: 1440, height: 900 },
	});
	const page = await context.newPage();
	await login(page);
	return { context, page };
}

test("login, logout, and second-session revocation work through the live API", async ({
	page,
	browser,
}) => {
	await login(page);
	await expect(page).toHaveURL(/\/$/);

	const second = await loginSecond(browser);
	await page.goto("/settings#s-sessions");
	const signOutOthers = page.getByRole("button", { name: "Sign out everywhere else" });
	await signOutOthers.click();
	const revoked = page.waitForResponse(
		(r) =>
			new URL(r.url()).pathname === "/api/v1/auth/sessions/revoke-others" &&
			r.request().method() === "POST",
	);
	await page.getByRole("dialog").getByRole("button", { name: "Sign out everywhere else" }).click();
	expect((await revoked).ok()).toBeTruthy();
	await second.page.goto("/runs");
	await expect(second.page).toHaveURL(/\/login/);
	await second.context.close();

	await page.getByLabel("Account", { exact: true }).click();
	await page.locator(".account-menu").getByRole("button", { name: "Sign out" }).click();
	await expect(page).toHaveURL(/\/login/);
	await page.goto("/");
	await expect(page).toHaveURL(/\/login/);
});

test("overview and runs filters preserve project and day query parameters", async ({ page }) => {
	await login(page);
	await page.goto("/");
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	await expect(page.getByRole("button", { name: "Run workflow", exact: true })).toBeVisible();

	await page.goto(`/runs?project=${encodeURIComponent(seeded.slug)}`);
	await expect(page.getByRole("heading", { name: "Runs", exact: true })).toBeVisible();
	await page.getByRole("button", { name: /^Failed/ }).click();
	let params = new URLSearchParams(await page.evaluate(() => location.search));
	expect(params.get("project")).toBe(seeded.slug);
	expect(params.get("tab")).toBe("failed");

	const today = new Date().toISOString();
	await page.goto(
		`/runs?project=${encodeURIComponent(seeded.slug)}&day=${encodeURIComponent(today)}`,
	);
	await page.getByRole("button", { name: /^Active/ }).click();
	params = new URLSearchParams(await page.evaluate(() => location.search));
	expect(params.get("project")).toBe(seeded.slug);
	expect(params.get("day")).toBe(today);
	expect(params.get("tab")).toBe("running");
});

test("an overview issue opens the failing log in place and can be linked", async ({ page }) => {
	await login(page);
	const projects = page.getByRole("region", { name: "Projects" });
	const name = seeded.slug.replace("e2e-run-", "E2E ");
	const row = projects.locator(".s").filter({ hasText: name });
	await expect(row).toBeVisible();
	const closed = row.locator("button[aria-expanded=false]");
	if (await closed.count()) await closed.click();
	await expect(row.getByRole("heading", { level: 1 })).toBeVisible();
	await expect(row.getByRole("button", { name: "Re-run failed jobs" })).toBeEnabled();

	await row.getByRole("button", { name: "Show the log" }).click();
	await expect(page).toHaveURL(/[?&]job=/);
	const sheet = page.getByRole("dialog", { name: /^Job / });
	await expect(sheet.locator(".slog")).toContainText("boom e2e failure");

	// The address carries the open log, and closing it clears the address.
	await page.reload();
	await expect(sheet.locator(".slog")).toContainText("boom e2e failure");
	await page.keyboard.press("Escape");
	await expect(sheet).toHaveCount(0);
	await expect(page).not.toHaveURL(/[?&]job=/);
});

test("run detail selects jobs and steps, searches and copies logs, and reruns failed", async ({
	page,
}) => {
	await login(page);
	await page.goto(`/runs/${seeded.runId}`);
	await expect(page.getByRole("heading", { level: 1, name: "e2e smoke commit" })).toBeVisible();
	await expect(page.getByLabel("Why it failed")).toBeVisible();

	await page.locator(".graph button.pill").filter({ hasText: "lint" }).click();
	await expect(page).toHaveURL(/[?&]job=lint\b/);
	await expect(page.locator(".slog")).toContainText("Lint output");

	await page.locator(".graph button.pill").filter({ hasText: "build" }).click();
	await expect(page).toHaveURL(/[?&]job=build\b/);
	await page.locator(".steps button").filter({ hasText: "Test" }).click();
	await expect(page).toHaveURL(/[?&]step=2\b/);
	await expect(page.locator(".slog")).toContainText("boom e2e failure");

	await page.getByLabel("Filter log lines").fill("boom");
	await expect(page.locator(".slog")).toContainText("boom e2e failure");
	const copy = page.locator(".slog").getByRole("button", { name: "Copy", exact: true });
	await copy.click();
	await expect(page.locator(".slog button").filter({ hasText: /^Copied$/ })).toBeVisible();
	await expect
		.poll(() => page.evaluate(() => navigator.clipboard.readText()))
		.toContain("boom e2e failure");

	const rerun = page.waitForResponse(
		(r) =>
			new URL(r.url()).pathname === `/api/v1/runs/${seeded.runId}/rerun` &&
			r.request().method() === "POST",
	);
	await page.getByRole("button", { name: /Re-run failed/ }).click();
	expect((await rerun).ok()).toBeTruthy();
	await expect(page.locator(".form-err")).toHaveCount(0);
});

test("projects list, detail, settings, and invites card work against the live API", async ({
	page,
}) => {
	await login(page);
	await page.goto("/projects");
	await page.getByPlaceholder("Name, repository or branch").fill(seeded.slug);
	await page.locator(`.pj-name a[href="/projects/${seeded.slug}"]`).click();
	await expect(page).toHaveURL(new RegExp(`/projects/${seeded.slug}$`));
	await expect(page.getByRole("heading", { level: 1, name: /E2E/ })).toBeVisible();

	await page.getByRole("tab", { name: "Settings" }).click();
	const forkGate = page.locator("select").filter({
		has: page.locator('option[value="first-time"]'),
	});
	await expect(forkGate).toBeVisible();
	const saveSettings = page.waitForResponse(
		(r) =>
			new URL(r.url()).pathname === `/api/v1/projects/${seeded.slug}/settings` &&
			r.request().method() === "PUT",
	);
	await forkGate.selectOption("all");
	expect((await saveSettings).ok()).toBeTruthy();
	await expect(forkGate).toHaveValue("all");

	await page.getByRole("tab", { name: "Invites" }).click();
	const actor = `invitee${Date.now()}`;
	await page.getByLabel("GitHub login").fill(actor);
	await page.getByLabel("PR #").fill("7");
	await page.getByRole("button", { name: "Create invite" }).click();
	const created = page.getByTestId("invite-created");
	await expect(created).toBeVisible();
	await expect(created).toContainText(actor);
	await expect(created).toContainText("/invite/");
	await expect(created).toContainText("kern invite accept");

	const row = page.getByTestId(/^invite-row-/).filter({ hasText: actor });
	await expect(row).toContainText("pending");
	await row.getByRole("button", { name: "Revoke" }).click();
	const revoked = page.waitForResponse(
		(r) =>
			/\/api\/v1\/projects\/.+\/invites\/.+/.test(new URL(r.url()).pathname) &&
			r.request().method() === "DELETE",
	);
	await page.getByRole("button", { name: "Revoke invite" }).click();
	expect((await revoked).ok()).toBeTruthy();
	await expect(page.getByTestId(/^invite-row-/).filter({ hasText: actor })).toContainText(
		"revoked",
	);
});

test("fleet filters, pausing a machine, and variable validation work for a registered runner", async ({
	page,
}) => {
	await login(page);
	const runnerName = `e2e-ui-${Date.now()}`;
	const runner = await registerRunner(page.request, runnerName);
	try {
		await page.goto("/runners");
		const machine = page.getByRole("article", { name: runnerName });
		await expect(machine).toBeVisible();

		await page.getByRole("button", { name: /^Online/ }).click();
		await expect(machine).toBeVisible();
		const search = page.getByPlaceholder("Name, label or host");
		await search.fill(runnerName);
		await expect(machine).toBeVisible();
		await search.fill("");
		await page.getByRole("button", { name: /^All/ }).click();
		await machine.locator(".mc-head").click();
		await expect(page).toHaveURL(new RegExp(`runner=${runner.id}`));

		const drain = page.waitForResponse(
			(r) =>
				new URL(r.url()).pathname === `/api/v1/runners/${runner.id}/drain` &&
				r.request().method() === "POST",
		);
		await machine.getByRole("button", { name: "Stop taking jobs" }).click();
		expect((await drain).ok()).toBeTruthy();
		await expect(machine).toContainText("Takes no jobs");

		const undrain = page.waitForResponse(
			(r) =>
				new URL(r.url()).pathname === `/api/v1/runners/${runner.id}/drain` &&
				r.request().method() === "POST",
		);
		await machine.getByRole("button", { name: "Take jobs again" }).click();
		expect((await undrain).ok()).toBeTruthy();
		await expect(machine).not.toContainText("Takes no jobs");

		await machine.getByRole("button", { name: `Edit ${runnerName}` }).click();
		const dialog = page.getByRole("dialog", { name: `Edit ${runnerName}` });
		await dialog.getByRole("tab", { name: "Variables" }).click();
		const textarea = dialog.locator("textarea");
		await textarea.fill("NOTVALID");
		await dialog.getByRole("button", { name: "Save variables" }).click();
		await expect(dialog).toContainText("Line 1: expected KEY=value");

		await textarea.fill("NODE_ENV=e2e");
		const saved = page.waitForResponse(
			(r) =>
				new URL(r.url()).pathname === `/api/v1/runners/${runner.id}` &&
				r.request().method() === "PATCH",
		);
		await dialog.getByRole("button", { name: "Save variables" }).click();
		expect((await saved).ok()).toBeTruthy();
		await expect(dialog).toHaveCount(0);
		await expect(machine.locator(".facts")).toContainText("NODE_ENV");
	} finally {
		await page.request.delete(`/api/v1/runners/${runner.id}`).catch(() => {});
	}
});

test("settings appearance controls persist across reloads", async ({ page }) => {
	await login(page);
	await page.goto("/settings");
	const theme = page.getByRole("group", { name: "Theme" });
	const prefsSaved = page.waitForResponse(
		(r) => new URL(r.url()).pathname === "/api/v1/auth/me/prefs" && r.request().method() === "PUT",
	);
	await theme.getByRole("button", { name: "Dark" }).click();
	expect((await prefsSaved).ok()).toBeTruthy();
	await expect(page.locator("html")).toHaveAttribute("data-theme", "ink");

	await page
		.getByRole("group", { name: "Interface density" })
		.getByRole("button", { name: "Compact" })
		.click();
	await expect(page.locator("html")).toHaveAttribute("data-density", "compact");

	await page.getByLabel(/Reduce interface motion/).check();
	await expect(page.locator("html")).toHaveAttribute("data-reduce-motion", "");

	await page
		.getByRole("group", { name: "Live refresh cadence" })
		.getByRole("button", { name: "Manual" })
		.click();

	await page.reload();
	await expect(page.locator("html")).toHaveAttribute("data-theme", "ink");
	await expect(page.locator("html")).toHaveAttribute("data-density", "compact");
	await expect(page.locator("html")).toHaveAttribute("data-reduce-motion", "");
	await expect(
		page.getByRole("group", { name: "Theme" }).getByRole("button", { name: "Dark" }),
	).toHaveAttribute("aria-pressed", "true");
	await expect(
		page.getByRole("group", { name: "Interface density" }).getByRole("button", { name: "Compact" }),
	).toHaveAttribute("aria-pressed", "true");
	await expect(
		page
			.getByRole("group", { name: "Live refresh cadence" })
			.getByRole("button", { name: "Manual" }),
	).toHaveAttribute("aria-pressed", "true");
	await expect(page.getByLabel(/Reduce interface motion/)).toBeChecked();
});

test("an address with nothing behind it says so and leads back", async ({ page }) => {
	await login(page);
	await page.goto("/nope");
	await expect(page.getByRole("heading", { name: "There is no page here" })).toBeVisible();
	await page.goto("/runs/00000000-0000-4000-8000-000000000000");
	await expect(page.getByText("Run not found")).toBeVisible();
	// The browser reports the 404 this asks for; it must be the only complaint.
	expect(browserErrors.splice(0)).toEqual([
		"console: Failed to load resource: the server responded with a status of 404 (Not Found)",
	]);
	await page.getByRole("link", { name: "All runs" }).click();
	await expect(page).toHaveURL(/\/runs$/);
});

test("responsive layout has zero horizontal overflow at desktop and mobile in both themes", async ({
	page,
}) => {
	test.setTimeout(180_000);
	await login(page);
	const routes = [
		"/",
		"/runs",
		"/projects",
		`/projects/${seeded.slug}?tab=invites`,
		"/runners",
		"/settings",
		"/secrets",
		"/environments",
		"/deliveries",
		"/usage",
		"/storage",
		"/storage?tab=cache",
		"/storage?tab=releases",
		"/storage?tab=disk",
		"/artifacts",
		"/cache",
		`/projects/${seeded.slug}`,
		`/runs/${seeded.runId}`,
	];
	for (const viewport of [
		{ width: 1440, height: 900 },
		{ width: 390, height: 844 },
	]) {
		await page.setViewportSize(viewport);
		for (const theme of ["paper", "ink"] as const) {
			const pref = await page.request.put("/api/v1/auth/me/prefs", {
				data: { prefs: { theme } },
			});
			expect(pref.ok()).toBeTruthy();
			await page.goto("/");
			await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
			for (const route of routes) {
				await page.goto(route);
				await page.locator("main").waitFor();
				await page.waitForLoadState("networkidle");
				const overflow = await page.evaluate(() => ({
					scrollWidth: document.documentElement.scrollWidth,
					bodyWidth: document.body.scrollWidth,
					innerWidth: window.innerWidth,
				}));
				expect(
					overflow.scrollWidth,
					`${route} at ${viewport.width}x${viewport.height} (${theme})`,
				).toBeLessThanOrEqual(overflow.innerWidth);
				expect(
					overflow.bodyWidth,
					`${route} body at ${viewport.width}x${viewport.height} (${theme})`,
				).toBeLessThanOrEqual(overflow.innerWidth);
			}
		}
	}
});

test("accessible dock and hub labels, mobile overview summary and settings wrapping", async ({
	page,
}) => {
	await login(page);
	await page.goto("/");
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	const dock = page.locator(".dock");
	expect(await dock.evaluate((el) => el.tagName)).toBe("FOOTER");
	const run = page.getByRole("button", { name: "Run workflow", exact: true });
	await expect(run).toBeVisible();
	expect(await run.getAttribute("aria-label")).toBeNull();
	const hub = page.locator(".hub");
	await expect(hub).toBeVisible();
	expect(await hub.getAttribute("aria-label")).toBeNull();
	await expect(hub).toHaveAccessibleName(/\d+\s*running/);

	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto("/");
	await expect(page.locator(".hub")).toBeHidden();
	const mobileHub = page.locator(".hub-mobile");
	await expect(mobileHub).toBeVisible();
	await expect(mobileHub).toHaveAttribute("href", "/runs?tab=running");
	await expect(mobileHub).toContainText(/\d+\s*running/);
	await expect(mobileHub).toContainText(/\d+\s*waiting/);
	await expect(mobileHub).toContainText("Open active runs");
	await expect(mobileHub).toHaveAccessibleName(/\d+\s*running.*\d+\s*waiting.*Open active runs/);

	for (const theme of ["paper", "ink"] as const) {
		const pref = await page.request.put("/api/v1/auth/me/prefs", { data: { prefs: { theme } } });
		expect(pref.ok()).toBeTruthy();
		await page.goto("/settings");
		await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
		await expect(page.locator(".settings-pg .leaf-row b").first()).toBeVisible();
		const labels = await page.locator(".settings-pg .leaf-row b").evaluateAll((els) =>
			els.map((el) => ({
				whiteSpace: getComputedStyle(el).whiteSpace,
				scrollWidth: el.scrollWidth,
				clientWidth: el.clientWidth,
			})),
		);
		expect(labels.length).toBeGreaterThan(5);
		for (const label of labels) {
			expect(label.whiteSpace, `${theme} settings label should wrap`).not.toBe("nowrap");
			expect(label.scrollWidth, `${theme} settings label clipped`).toBeLessThanOrEqual(
				label.clientWidth + 1,
			);
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
});

test("command palette handles keyboard open, arrows, focus trap, and escape", async ({ page }) => {
	await login(page);
	await page.goto("/");
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	const modifier = process.platform === "darwin" ? "Meta" : "Control";
	await page.keyboard.press(`${modifier}+k`);
	const dialog = page.getByRole("dialog", { name: "Search" });
	await expect(dialog).toBeVisible();
	const input = dialog.getByLabel("Search");
	await expect(input).toBeFocused();
	await expect(dialog.locator(".found-list li button").first()).toBeVisible();
	const before = await dialog.locator(".found-list li button.on").textContent();
	await page.keyboard.press("ArrowDown");
	await expect
		.poll(async () => dialog.locator(".found-list li button.on").textContent())
		.not.toBe(before);
	for (let i = 0; i < 6; i++) {
		await page.keyboard.press("Tab");
		const inside = await page.evaluate(() => {
			const el = document.querySelector<HTMLDialogElement>("dialog[open]");
			return Boolean(el && document.activeElement && el.contains(document.activeElement));
		});
		expect(inside, `focus escapes dialog after Tab ${i + 1}`).toBe(true);
	}
	await page.keyboard.press("Escape");
	await expect(dialog).toHaveCount(0);
});
