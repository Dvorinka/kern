import { expect, test } from "@playwright/test";
import fs from "node:fs";
import path from "node:path";
import { login } from "./helpers";

test.describe.configure({ mode: "serial" });

const shotDir = process.env.KERN_CONNECT_SHOT_DIR;
function shot(
	testInfo: { outputPath: (name: string) => string },
	name: string,
): string | undefined {
	if (!shotDir) return undefined;
	fs.mkdirSync(shotDir, { recursive: true });
	return path.join(shotDir, `${name}.png`);
}

test("Connect page creates a scoped token, shows the snippet, and records last connected", async ({
	page,
}, testInfo) => {
	await login(page);
	// Ctrl+K finds and opens Connect.
	await page.keyboard.press("Control+k");
	await page.getByPlaceholder("Page, project, machine, commit title or #number").fill("connect");
	await page.getByRole("button", { name: /Connect/ }).click();
	await expect(page.getByRole("heading", { level: 1, name: "Connect an agent" })).toBeVisible();
	await expect(page.getByText("Manual HTTP JSON").first()).toBeVisible();
	await expect(page.getByText(/KERN_TOKEN/).first()).toBeVisible();
	// Closed cards keep their content height instead of stretching the short
	// Create token card to the tall Agent connection card.
	const closedCardHeights = await page
		.locator('section[aria-label="Agent connection"], section[aria-label="Create a scoped token"]')
		.evaluateAll((els) => els.map((el) => el.getBoundingClientRect().height));
	expect(closedCardHeights[1]).toBeLessThan(closedCardHeights[0]! - 20);

	const name = `agent-e2e-${Date.now()}`;
	await page.getByRole("button", { name: /New token/ }).click();
	await page.getByPlaceholder("agent session").fill(name);
	const created = page.waitForResponse(
		(r) => new URL(r.url()).pathname === "/api/v1/auth/tokens" && r.request().method() === "POST",
	);
	await page.getByRole("button", { name: "Create token" }).click();
	const response = await created;
	expect(response.status()).toBe(201);
	const body = (await response.json()) as { token: string; record: { id: string } };
	expect(body.token).toMatch(/^kern_/);

	await expect(page.getByText(body.token).first()).toBeVisible();
	// The minted token wraps fully (no clipped scroll region) and there is a
	// single copy control for the active client snippet.
	const tokenCode = page.locator(".copyline code").first();
	await expect(tokenCode).toHaveText(body.token);
	const tokenLayout = await tokenCode.evaluate((el) => ({
		scrollWidth: el.scrollWidth,
		clientWidth: el.clientWidth,
		whiteSpace: getComputedStyle(el).whiteSpace,
	}));
	expect(tokenLayout.scrollWidth).toBeLessThanOrEqual(tokenLayout.clientWidth + 1);
	expect(tokenLayout.whiteSpace).not.toBe("nowrap");
	await expect(page.getByRole("button", { name: /^Copy JSON$/ })).toHaveCount(1);
	// The JSON snippet is scoped to the selected client and uses the streamable HTTP endpoint.
	await page.getByRole("button", { name: "VS Code" }).click();
	await expect(page.locator("pre")).toContainText("/api/v1/mcp");
	await expect(page.locator("pre")).toContainText(`Bearer ${body.token}`);
	await expect(page.locator("pre")).toContainText('"servers"');
	await page.getByRole("button", { name: "Codex" }).click();
	await expect(page.locator("pre")).toContainText("mcp_servers.kern");
	await expect(page.locator("pre")).not.toContainText(body.token);
	await expect(page.locator("pre")).not.toContainText("Authorization");
	await expect(page.getByRole("button", { name: "Copy TOML" }).first()).toBeVisible();

	// Initialize MCP with the minted token: last_used_at refreshes immediately.
	const init = await page.request.post("/api/v1/mcp", {
		headers: { Authorization: `Bearer ${body.token}`, "Content-Type": "application/json" },
		data: {
			jsonrpc: "2.0",
			id: 1,
			method: "initialize",
			params: {
				protocolVersion: "2025-06-18",
				capabilities: {},
				clientInfo: { name: "connect-e2e", version: "1" },
			},
		},
	});
	expect(init.status(), await init.text()).toBe(200);
	expect(init.headers()["mcp-session-id"]).toBeTruthy();

	await page.reload();
	const row = page.locator("div.flex.items-center").filter({ hasText: name }).last();
	await expect(row).toContainText(name);
	await expect(row).toContainText(/last connected/i);
	await expect(row).toContainText(/never expires/i);
	const shotPath = shot(testInfo, "connect-1440-paper-created");
	if (shotPath) await page.screenshot({ path: shotPath, fullPage: true });

	// Revoke requires confirmation; cancelling leaves the token intact.
	const revoked = page.waitForResponse(
		(r) =>
			new URL(r.url()).pathname === `/api/v1/auth/tokens/${body.record.id}` &&
			r.request().method() === "DELETE",
	);
	await page.getByRole("button", { name: `Revoke token ${name}` }).click();
	const ask = page.getByRole("dialog", { name: `Revoke ${name}?` });
	await expect(ask).toBeVisible();
	await ask.getByRole("button", { name: "Cancel" }).click();
	await expect(ask).toHaveCount(0);
	await expect(row).toContainText(name);
	await page.getByRole("button", { name: `Revoke token ${name}` }).click();
	await page
		.getByRole("dialog", { name: `Revoke ${name}?` })
		.getByRole("button", { name: "Revoke token" })
		.click();
	expect((await revoked).ok()).toBeTruthy();
	await expect(page.getByText(name, { exact: true })).toHaveCount(0);
	await expect(page.getByRole("status")).toContainText(`Token ${name} revoked.`);
	const revokedShot = shot(testInfo, "connect-revoked-1440-paper");
	if (revokedShot) await page.screenshot({ path: revokedShot, fullPage: true });
});

test("Connect page has zero horizontal overflow at desktop and mobile in Paper and Ink", async ({
	page,
}, testInfo) => {
	test.setTimeout(120_000);
	await login(page);
	await page.goto("/connect");
	await expect(page.getByRole("heading", { level: 1, name: "Connect an agent" })).toBeVisible();
	// Create a token so the full token list and minted banner are in the layout.
	await page.getByRole("button", { name: /New token/ }).click();
	await page.getByPlaceholder("agent session").fill(`layout-${Date.now()}`);
	await page.getByRole("button", { name: "Create token" }).click();
	await expect(page.locator("pre")).toContainText("/api/v1/mcp");

	for (const viewport of [
		{ width: 1440, height: 900, label: "1440" },
		{ width: 390, height: 844, label: "390" },
	]) {
		await page.setViewportSize({ width: viewport.width, height: viewport.height });
		for (const theme of ["paper", "ink"] as const) {
			const pref = await page.request.put("/api/v1/auth/me/prefs", {
				data: { prefs: { theme } },
			});
			expect(pref.ok()).toBeTruthy();
			await page.goto("/connect");
			await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
			await page.locator("main").waitFor();
			await page.waitForLoadState("networkidle");
			// Technical definition rows span the card and do not split mid-token
			// at desktop width.
			if (viewport.width === 1440) {
				const rowRects = await page
					.locator(".defs dd code")
					.evaluateAll((els) => els.slice(0, 2).map((el) => el.getClientRects().length));
				expect(rowRects).toEqual([1, 1]);
			}
			const overflow = await page.evaluate(() => ({
				scrollWidth: document.documentElement.scrollWidth,
				bodyWidth: document.body.scrollWidth,
				innerWidth: window.innerWidth,
			}));
			expect(overflow.scrollWidth, `${viewport.label} ${theme}`).toBeLessThanOrEqual(
				overflow.innerWidth,
			);
			expect(overflow.bodyWidth, `${viewport.label} ${theme} body`).toBeLessThanOrEqual(
				overflow.innerWidth,
			);
			// Text contrast sanity on the primary snippet and page header.
			const contrast = await page
				.locator("pre")
				.first()
				.evaluate((el) => {
					const cs = getComputedStyle(el);
					return { color: cs.color, background: cs.backgroundColor };
				});
			expect(contrast.color).not.toBe(contrast.background);
			const shotPath = shot(testInfo, `connect-${viewport.label}-${theme}`);
			if (shotPath) await page.screenshot({ path: shotPath, fullPage: true });
		}
	}
});
