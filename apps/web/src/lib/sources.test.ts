import { describe, expect, it } from "vitest";
import { attentionItems } from "./attention";
import { projectSources, typicalSeconds } from "./sources";
import type { Job, Project, Run } from "./types";

const project = (slug: string) => ({ id: slug, slug, name: slug }) as Project;
const run = (id: string, slug: string, over: Partial<Run> = {}) =>
	({
		id,
		project_slug: slug,
		workflow_name: "CI",
		run_number: 1,
		ref: "refs/heads/main",
		status: "completed",
		conclusion: "success",
		created_at: "2026-01-01T00:00:00Z",
		completed_at: "2026-01-01T00:05:00Z",
		...over,
	}) as Run;

const build = (runs: Run[], webhooks = 0) => {
	const items = attentionItems(runs, new Map(), [], [], { failed_24h: webhooks });
	return projectSources(["a", "b", "c", "d"].map(project), {}, runs, new Map(), items);
};

describe("projectSources", () => {
	it("puts failures first, then approvals, running work, and quiet projects", () => {
		const rows = build([
			run("1", "a"),
			run("2", "b", { status: "in_progress", conclusion: "" }),
			run("3", "c", { status: "awaiting_approval", conclusion: "" }),
			run("4", "d", { conclusion: "failure" }),
		]);
		expect(rows.map((r) => [r.id, r.state])).toEqual([
			["d", "failed"],
			["c", "approval"],
			["b", "live"],
			["a", "done"],
		]);
	});

	it("does not call a project broken when only a branch failed", () => {
		const [row] = build([run("1", "a", { conclusion: "failure", ref: "refs/heads/fix" })]).filter(
			(r) => r.id === "a",
		);
		expect(row!.state).toBe("done");
		expect(row!.note).toContain("main is fine");
	});

	it("gives trouble that belongs to no project its own row", () => {
		const rows = build([run("1", "a")], 2);
		expect(rows[0]).toMatchObject({ name: "Webhooks", state: "failed" });
	});
});

describe("typicalSeconds", () => {
	it("takes the median of the passed jobs only", () => {
		const job = (secs: number, conclusion = "success") =>
			({
				name: "Test",
				conclusion,
				started_at: "2026-01-01T00:00:00Z",
				completed_at: new Date(Date.parse("2026-01-01T00:00:00Z") + secs * 1000).toISOString(),
			}) as Job;
		const jobs = new Map([["1", [job(10), job(30), job(20), job(900, "failure")]]]);
		expect(typicalSeconds([run("1", "a")], jobs).get("a/Test")).toBe(20);
	});
});
