import { describe, expect, it } from "vitest";
import { monogram } from "./project-color";

describe("project monogram", () => {
	it("shortens a slug to at most two letters", () => {
		expect(monogram("payments-api")).toBe("PA");
		expect(monogram("web_console_v2")).toBe("WC");
		expect(monogram("docs")).toBe("DO");
		expect(monogram("x")).toBe("X");
		expect(monogram("")).toBe("?");
	});
});
