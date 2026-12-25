import { describe, expect, it } from "vitest";
import { hasAdminAccess, hasWriteAccess } from "./access";

describe("access helpers", () => {
	it("requires admin/owner role and admin scope for API tokens", () => {
		expect(hasAdminAccess("member", null)).toBe(false);
		expect(hasAdminAccess("admin", null)).toBe(true);
		expect(hasAdminAccess("owner", null)).toBe(true);
		expect(hasAdminAccess("admin", { scopes: ["read", "write"] })).toBe(false);
		expect(hasAdminAccess("admin", { scopes: ["read", "write", "admin"] })).toBe(true);
		expect(hasAdminAccess("member", { scopes: ["admin"] })).toBe(false);
	});

	it("requires write or admin scope for writes", () => {
		expect(hasWriteAccess(null)).toBe(true);
		expect(hasWriteAccess({ scopes: ["read"] })).toBe(false);
		expect(hasWriteAccess({ scopes: ["read", "write"] })).toBe(true);
		expect(hasWriteAccess({ scopes: ["admin"] })).toBe(true);
	});
});
