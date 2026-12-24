import { createContext, useContext, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { hasAdminAccess, hasWriteAccess } from "./access";
import { client, unwrap } from "./client";
import type { AuthGrant, User } from "./types";

interface AuthState {
	user: User | null;
	prefs: Record<string, unknown> | null;
	grant: AuthGrant | null;
	canAdmin: boolean;
	canWrite: boolean;
	loading: boolean;
	login: (email: string, password: string) => Promise<void>;
	logout: () => Promise<void>;
}

const AuthCtx = createContext<AuthState>({
	user: null,
	prefs: null,
	grant: null,
	canAdmin: false,
	canWrite: false,
	loading: true,
	login: async () => {},
	logout: async () => {},
});

export function AuthProvider({ children }: { children: ReactNode }) {
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["me"],
		queryFn: async () => {
			try {
				const res = unwrap(await client.GET("/auth/me"));
				return { user: res.user, prefs: res.prefs ?? {}, grant: res.grant ?? null };
			} catch {
				return null;
			}
		},
		retry: false,
		staleTime: 60_000,
	});

	const user = data?.user ?? null;
	const grant = data?.grant ?? null;
	const state: AuthState = {
		user,
		prefs: data?.prefs ?? null,
		grant,
		canAdmin: hasAdminAccess(user?.role, grant),
		canWrite: hasWriteAccess(grant),
		loading: isLoading,
		login: async (email, password) => {
			unwrap(await client.POST("/auth/login", { body: { email, password } }));
			await qc.invalidateQueries({ queryKey: ["me"] });
		},
		logout: async () => {
			unwrap(await client.POST("/auth/logout"));
			qc.clear();
		},
	};
	return <AuthCtx.Provider value={state}>{children}</AuthCtx.Provider>;
}

export const useAuth = () => useContext(AuthCtx);
