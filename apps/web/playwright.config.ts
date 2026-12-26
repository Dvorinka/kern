import { defineConfig, devices } from "@playwright/test";

// E2E tests run against a live local kern-api + disposable Postgres instance.
// Configure the target and bootstrap credentials with KERN_E2E_* variables.
// KERN_E2E_CHROMIUM_PATH optionally points at an existing Chrome/Chromium
// binary when the Playwright browser download is unavailable.
const executablePath = process.env.KERN_E2E_CHROMIUM_PATH;
export default defineConfig({
	testDir: "./e2e",
	fullyParallel: false,
	workers: 1,
	retries: 0,
	timeout: 90_000,
	expect: { timeout: 12_000 },
	reporter: [["list"]],
	use: {
		baseURL: process.env.KERN_E2E_URL ?? "http://127.0.0.1:8080",
		trace: "retain-on-failure",
		screenshot: "only-on-failure",
		actionTimeout: 12_000,
		navigationTimeout: 25_000,
		permissions: ["clipboard-read", "clipboard-write"],
		launchOptions: {
			// The overview draws with WebGL2; headless machines rarely have a GPU.
			args: ["--use-angle=swiftshader", "--enable-unsafe-swiftshader"],
			...(executablePath ? { executablePath } : {}),
		},
		...devices["Desktop Chrome"],
	},
	projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
