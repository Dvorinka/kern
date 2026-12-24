import type { AuthGrant } from "./types";

type GrantLike = Pick<AuthGrant, "scopes"> | null | undefined;

export const ADMIN_ONLY_TITLE = "Requires admin role and admin token scope";
export const WRITE_ONLY_TITLE = "Token lacks write scope";

// Sessions carry no grant and are full-power; API tokens carry their scopes.
export function hasWriteAccess(grant: GrantLike): boolean {
	if (!grant) return true;
	const scopes = grant.scopes ?? [];
	return scopes.includes("write") || scopes.includes("admin");
}

export function hasAdminAccess(role: string | null | undefined, grant: GrantLike): boolean {
	if (role !== "admin" && role !== "owner") return false;
	if (!grant) return true;
	return (grant.scopes ?? []).includes("admin");
}
