// Typed client generated from openapi.yaml (src/lib/api.gen.ts).
import createClient from "openapi-fetch";
import type { paths } from "./api.gen";

export class ApiError extends Error {
	status: number;
	code: string;
	constructor(status: number, code: string, message: string) {
		super(message);
		this.status = status;
		this.code = code;
	}
}

const origin = typeof window !== "undefined" && window.location?.origin;
const baseUrl = origin && origin !== "null" ? `${origin}/api/v1` : "/api/v1";

export const client = createClient<paths>({
	baseUrl,
	credentials: "same-origin",
	// Resolve the global at call time so tests can stub fetch after import
	// and production keeps the browser's native fetch.
	fetch: (input: Request) => globalThis.fetch(input),
});

type FetchResult<T> = { data?: T; error?: unknown; response: Response };

// unwrap converts openapi-fetch's {data,error,response} result into a
// throw-on-error value. The spec's Error schema types `error` already.
export function unwrap<T>(r: FetchResult<T>): T {
	if (r.error !== undefined || !r.response.ok) {
		const e = (r.error as { error?: { code?: string; message?: string } } | undefined)?.error;
		throw new ApiError(r.response.status, e?.code ?? "error", e?.message ?? r.response.statusText);
	}
	return r.data as T;
}
