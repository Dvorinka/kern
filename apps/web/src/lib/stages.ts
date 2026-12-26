import type { Job } from "./types";

/**
 * Jobs in columns by what they wait for: the first column needs nothing, each
 * later one needs something in the column before it.
 */
export function stages(jobs: Job[]): Job[][] {
	const byKey = new Map<string, Job[]>();
	for (const j of jobs) byKey.set(j.job_key, [...(byKey.get(j.job_key) ?? []), j]);
	const depth = new Map<string, number>();
	const at = (key: string, path: string[]): number => {
		const known = depth.get(key);
		if (known != null) return known;
		// A cycle cannot compile, but a drawing must not hang on one.
		if (path.includes(key)) return 0;
		const needs = (byKey.get(key) ?? []).flatMap((j) => j.needs ?? []).filter((n) => byKey.has(n));
		const d = needs.length ? Math.max(...needs.map((n) => at(n, [...path, key]))) + 1 : 0;
		depth.set(key, d);
		return d;
	};
	const out: Job[][] = [];
	for (const j of jobs) (out[at(j.job_key, [])] ??= []).push(j);
	return out.filter(Boolean);
}
