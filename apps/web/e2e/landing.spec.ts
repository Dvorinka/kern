import { expect, test } from "@playwright/test";
import { ADMIN_EMAIL, ADMIN_PASSWORD } from "./helpers";

// Landing/sign-in E2E runs against a live kern-api serving the built
// apps/web/dist (KERN_WEB_DIR). No mocked API responses: /meta badges,
// auth errors, and theme persistence all exercise the real backend.

const browserErrors: string[] = [];
const unauthorizedConsoleErrors: string[] = [];
let unauthorizedProbes = 0;

test.describe.configure({ mode: "serial" });

test.beforeEach(async ({ page }) => {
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

test("login page renders hero, legend, features, and live /meta badges", async ({
	page,
	request,
}) => {
	// Read the real /meta response so the test asserts against live data,
	// not hardcoded expectations that could drift from the backend.
	const metaRes = await request.get("/api/v1/meta");
	expect(metaRes.ok()).toBeTruthy();
	const meta = (await metaRes.json()) as { version: string; env: string; name: string };

	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	// Hero fan mark with three interactive output nodes.
	await expect(page.getByRole("img", { name: /fan mark/i })).toBeVisible();
	await expect(page.getByRole("button", { name: "check jobs" })).toBeVisible();
	await expect(page.getByRole("button", { name: "test jobs" })).toBeVisible();
	await expect(page.getByRole("button", { name: "build jobs" })).toBeVisible();

	// Interactive kind legend with all four kinds.
	for (const label of ["Check", "Test", "Build", "Ship"]) {
		await expect(page.getByRole("button", { name: label, exact: true })).toBeVisible();
	}

	// Feature highlight cards (scoped to the features container to avoid
	// matching the form tagline "Your workflows, on your machines.").
	const features = page.locator(".fan-signin-features");
	await expect(features.getByText("Your workflows, unchanged")).toBeVisible();
	await expect(features.getByText("Your machines", { exact: true })).toBeVisible();
	await expect(features.getByText("One binary + Postgres")).toBeVisible();

	// Live /meta badges on the stage and in the form footer. Use exact text
	// matching: version "dev" is a substring of env "development".
	const stage = page.locator(".fan-signin-stage");
	await expect(stage.getByText(meta.version, { exact: true })).toBeVisible();
	await expect(stage.getByText(meta.env, { exact: true })).toBeVisible();
	await expect(
		page.locator(".fan-signin-foot").getByText(meta.version, { exact: true }),
	).toBeVisible();
});

test("hero node and legend hover/click sync aria-pressed state", async ({ page }) => {
	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	const legendTest = page.getByRole("button", { name: "Test", exact: true });
	const heroTest = page.getByRole("button", { name: "test jobs" });

	// Hover is transient: pressed while hovering, released on leave.
	await expect(legendTest).toHaveAttribute("aria-pressed", "false");
	await legendTest.hover({ force: true });
	await expect(legendTest).toHaveAttribute("aria-pressed", "true");
	await page.mouse.move(0, 0);
	await expect(legendTest).toHaveAttribute("aria-pressed", "false");

	// Click pins the highlight: stays pressed after the pointer leaves.
	await legendTest.click({ force: true });
	await page.mouse.move(0, 0);
	await expect(legendTest).toHaveAttribute("aria-pressed", "true");

	// Click again unpins: released once the pointer leaves.
	await legendTest.click({ force: true });
	await page.mouse.move(0, 0);
	await expect(legendTest).toHaveAttribute("aria-pressed", "false");

	// Hero SVG node behaves the same way. Playwright's hover() cannot
	// reliably target SVG <g> elements, so dispatch native events directly
	// via the DOM. React synthesizes mouseenter/mouseleave from
	// mouseover/mouseout at the root listener.
	await expect(heroTest).toHaveAttribute("aria-pressed", "false");
	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
	});
	await expect(heroTest).toHaveAttribute("aria-pressed", "true");
	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
	});
	await expect(heroTest).toHaveAttribute("aria-pressed", "false");

	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
	});
	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
	});
	await expect(heroTest).toHaveAttribute("aria-pressed", "true");

	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
	});
	await heroTest.evaluate((el) => {
		el.dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
	});
	await expect(heroTest).toHaveAttribute("aria-pressed", "false");

	// Keyboard: focus highlights (transient), Enter toggles the pin.
	// Blur by focusing the email input deterministically (Tab would move
	// focus to the next hero node, changing hoverKind).
	await heroTest.focus();
	await expect(heroTest).toHaveAttribute("aria-pressed", "true");
	await page.keyboard.press("Enter");
	await page.getByLabel("Email").focus();
	// Pin persists after blur.
	await expect(heroTest).toHaveAttribute("aria-pressed", "true");
	await heroTest.focus();
	await page.keyboard.press("Enter");
	await page.getByLabel("Email").focus();
	await expect(heroTest).toHaveAttribute("aria-pressed", "false");
});

test("theme toggle switches paper<->ink and persists across reload", async ({ page }) => {
	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	const html = page.locator("html");
	const initial = await html.getAttribute("data-theme");
	expect(["paper", "ink"]).toContain(initial);

	// Toggle to the opposite theme.
	const target = initial === "ink" ? "paper" : "ink";
	await page.getByRole("button", { name: new RegExp(`switch to ${target} theme`, "i") }).click();
	await expect(html).toHaveAttribute("data-theme", target);

	// Persisted in localStorage under kern-theme.
	const stored = await page.evaluate(() => localStorage.getItem("kern-theme"));
	expect(stored).toBe(target);

	// Survives a full reload (theme-init.js reads localStorage pre-paint).
	await page.reload();
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await expect(html).toHaveAttribute("data-theme", target);

	// Toggle back restores the original.
	await page.getByRole("button", { name: new RegExp(`switch to ${initial} theme`, "i") }).click();
	await expect(html).toHaveAttribute("data-theme", initial);
});

test("password visibility toggle and error wiring (aria-invalid, role=alert)", async ({ page }) => {
	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	// Password visibility toggle. Use #pw since getByLabel("Password")
	// also matches the "Show password" toggle button's aria-label.
	const pwInput = page.locator("#pw");
	await expect(pwInput).toHaveAttribute("type", "password");
	await page.getByRole("button", { name: "Show password" }).click();
	await expect(pwInput).toHaveAttribute("type", "text");
	await page.getByRole("button", { name: "Hide password" }).click();
	await expect(pwInput).toHaveAttribute("type", "password");

	// Submit wrong credentials against the live API -> error with role=alert
	// and aria-invalid on both fields.
	await page.getByLabel("Email").fill(ADMIN_EMAIL);
	await pwInput.fill("definitely-wrong-password");
	await page.getByRole("button", { name: "Sign in" }).click();

	const alert = page.getByRole("alert");
	await expect(alert).toBeVisible();
	await expect(alert).toContainText("Invalid email or password.");
	await expect(page.getByLabel("Email")).toHaveAttribute("aria-invalid", "true");
	await expect(pwInput).toHaveAttribute("aria-invalid", "true");

	// Correct credentials clear the error and navigate away from /login.
	await pwInput.fill(ADMIN_PASSWORD);
	await page.getByRole("button", { name: "Sign in" }).click();
	await expect(page).toHaveURL(/\/$/);
	await expect(page.getByRole("alert")).toHaveCount(0);
});

test("responsive layout has zero horizontal overflow at four viewports in both themes", async ({
	page,
}) => {
	test.setTimeout(180_000);
	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	const viewports = [
		{ width: 390, height: 844 },
		{ width: 768, height: 1024 },
		{ width: 1024, height: 768 },
		{ width: 1440, height: 900 },
	];

	for (const viewport of viewports) {
		await page.setViewportSize(viewport);
		for (const theme of ["paper", "ink"] as const) {
			// Set the theme via localStorage + reload so theme-init.js applies it
			// before first paint, exactly as a returning visitor would experience.
			await page.evaluate((t) => localStorage.setItem("kern-theme", t), theme);
			await page.goto("/login");
			await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
			await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
			// Let hero entrance animations settle before measuring.
			await page.waitForTimeout(2000);

			const overflow = await page.evaluate(() => ({
				scrollWidth: document.documentElement.scrollWidth,
				bodyWidth: document.body.scrollWidth,
				innerWidth: window.innerWidth,
			}));
			expect(
				overflow.scrollWidth,
				`document at ${viewport.width}x${viewport.height} (${theme})`,
			).toBeLessThanOrEqual(overflow.innerWidth);
			expect(
				overflow.bodyWidth,
				`body at ${viewport.width}x${viewport.height} (${theme})`,
			).toBeLessThanOrEqual(overflow.innerWidth);
		}
	}
});

test("reduced-motion disables hero animations and shows final state", async ({ browser }) => {
	const context = await browser.newContext({
		reducedMotion: "reduce",
		viewport: { width: 1440, height: 900 },
	});
	const page = await context.newPage();
	await page.goto("/login");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	// Under prefers-reduced-motion: reduce, hero cords, flow dashes, halos,
	// hubs, output nodes, and the check mark all have animation: none and
	// opacity: 1 (final state, no entrance transition).
	const styles = await page.evaluate(() => {
		const pick = (sel: string) => {
			const el = document.querySelector(sel);
			if (!el) return null;
			const cs = getComputedStyle(el);
			return { animationName: cs.animationName, opacity: cs.opacity };
		};
		return {
			cord: pick(".hero-cord"),
			flow: pick(".hero-flow"),
			halo: pick(".hero-halo"),
			hub: pick(".hero-hub"),
			out: pick(".hero-out"),
			check: pick(".hero-check"),
		};
	});

	for (const [key, val] of Object.entries(styles)) {
		expect(val, `${key} should exist`).not.toBeNull();
		expect(val!.animationName, `${key} animation disabled`).toBe("none");
		expect(val!.opacity, `${key} fully visible`).toBe("1");
	}

	// Flow dashes and halos are display:none under reduced motion.
	const hidden = await page.evaluate(() => {
		const flow = document.querySelector(".hero-flow");
		const halo = document.querySelector(".hero-halo");
		return {
			flowDisplay: flow ? getComputedStyle(flow).display : null,
			haloDisplay: halo ? getComputedStyle(halo).display : null,
		};
	});
	expect(hidden.flowDisplay).toBe("none");
	expect(hidden.haloDisplay).toBe("none");

	// The page is still fully functional: form renders and is submittable.
	await expect(page.getByLabel("Email")).toBeVisible();
	await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible();

	await context.close();
});
