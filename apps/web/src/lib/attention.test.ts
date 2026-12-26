import { describe, expect, it } from "vitest";
import { attentionItems } from "./attention";
import { listSearch } from "./run-links";
import type { Job, Notification, Run, Runner } from "./types";

const run = (id: string, over: Partial<Run> = {}) =>
	({
		id,
		project_slug: "api",
		workflow_name: "CI",
		run_number: 1,
		ref: "refs/heads/main",
		status: "completed",
		conclusion: "success",
		created_at: "2026-12-26T10:00:00Z",
		...over,
	}) as Run;
const failed = { conclusion: "failure" } as const;
const none = new Map<string, Job[]>();

describe("attentionItems", () => {
	it("reports a default branch only while its newest finished run is failing", () => {
		expect(attentionItems([run("a", failed), run("b")], none, [], [])).toHaveLength(1);
		expect(attentionItems([run("a"), run("b", failed)], none, [], [])).toEqual([]);
	});

	it("looks past a run that has not finished yet", () => {
		const items = attentionItems(
			[run("new", { status: "in_progress", conclusion: "" }), run("old", failed)],
			none,
			[],
			[],
		);
		expect(items.map((i) => i.run?.id)).toEqual(["old"]);
	});

	it("leaves failures on other branches to their authors", () => {
		expect(attentionItems([run("a", { ...failed, ref: "refs/heads/wip" })], none, [], [])).toEqual(
			[],
		);
	});

	it("puts what is broken before what is waiting, and runners last", () => {
		const items = attentionItems(
			[
				run("wait", { status: "awaiting_approval", conclusion: "", project_slug: "web" }),
				run("bad", failed),
			],
			none,
			[{ id: "r1", name: "win-01", status: "offline" } as Runner],
			[{ id: "n1", kind: "remediation", job_id: "j1", title: "Clear it" } as Notification],
		);
		expect(items.map((i) => i.id)).toEqual(["fail-bad", "appr-wait", "n1", "off-r1"]);
	});

	it("folds several offline runners into one item", () => {
		const off = ["a", "b", "c"].map((name) => ({ id: name, name, status: "offline" }) as Runner);
		expect(attentionItems([], none, off, [])).toMatchObject([
			{ title: "3 machines are offline", why: "a, b, c", to: "/runners" },
		]);
		expect(attentionItems([], none, off.slice(1), [])).toHaveLength(2);
	});

	it("counts failed webhooks once", () => {
		const hook = { id: "w", kind: "webhook_failed", title: "Webhook failed" } as Notification;
		const seen = { failed_24h: 2 };
		expect(attentionItems([], none, [], [hook], seen)).toHaveLength(1);
		expect(attentionItems([], none, [], [], seen)[0]!.title).toBe("2 webhooks failed today");
	});
});

describe("listSearch", () => {
	it("keeps the list's filters and drops the open job and step", () => {
		const q = new URLSearchParams("tab=failed&project=api&job=build&step=2");
		expect(listSearch(q)).toBe("tab=failed&project=api");
	});
});
