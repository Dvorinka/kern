import { afterEach, describe, expect, it } from "vitest";
import { assignColors, colorIndex, monogram } from "./project-color";

describe("project colour", () => {
	const slugs = Array.from({ length: 400 }, (_, i) => `project-${i}`);

	afterEach(() => assignColors([]));

	it("is stable and stays inside the eight-colour palette", () => {
		for (const s of slugs) {
			expect(colorIndex(s)).toBe(colorIndex(s));
			expect(colorIndex(s)).toBeGreaterThanOrEqual(1);
			expect(colorIndex(s)).toBeLessThanOrEqual(8);
		}
		expect(new Set(slugs.map(colorIndex)).size).toBe(8);
	});

	it("gives the first eight projects eight different colours, whatever order they arrive in", () => {
		const projects = slugs
			.slice(0, 8)
			.map((slug, i) => ({ slug, created_at: `2026-01-0${i + 1}` }));
		assignColors(projects);
		const first = projects.map((p) => colorIndex(p.slug));
		expect(new Set(first).size).toBe(8);
		assignColors([...projects].reverse());
		expect(projects.map((p) => colorIndex(p.slug))).toEqual(first);
	});

	it("shortens a slug to at most two letters", () => {
		expect(monogram("payments-api")).toBe("PA");
		expect(monogram("web_console_v2")).toBe("WC");
		expect(monogram("docs")).toBe("DO");
		expect(monogram("x")).toBe("X");
		expect(monogram("")).toBe("?");
	});
});
