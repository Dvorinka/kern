import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { ApiError, client, unwrap } from "./client";
import type { Run, RunDetail } from "./types";

// useRunDetails resolves job state for every visible run through GET /runs/jobs,
// which takes up to 200 ids. Settled runs are asked for once; only the active
// ones are polled. A new run keeps the others on screen while its jobs load.
export function useRunDetails(runs: Run[] | undefined) {
	const list = useMemo(() => runs ?? [], [runs]);
	const active = (r: Run) => r.status !== "completed" && r.status !== "cancelled";
	const live = useRunJobs(list.filter(active), 4000);
	const settled = useRunJobs(
		list.filter((r) => !active(r)),
		false,
	);
	return list.map((r) => {
		const q = active(r) ? live : settled;
		// A run that has just finished is still in the active answer for a moment.
		const jobs = q.data?.jobs?.[r.id] ?? live.data?.jobs?.[r.id];
		return { data: { run: r, jobs } as RunDetail, isLoading: q.isLoading };
	});
}

function useRunJobs(runs: Run[], refetchInterval: number | false) {
	const key = runs.map((r) => r.id).join(",");
	return useQuery({
		queryKey: ["runs-jobs", key],
		queryFn: async () =>
			unwrap(await client.GET("/runs/jobs", { params: { query: { ids: key } } })),
		enabled: runs.length > 0,
		staleTime: refetchInterval ? 0 : Number.POSITIVE_INFINITY,
		refetchInterval,
		placeholderData: keepPreviousData,
	});
}

/** One run with its jobs' steps, which the job lists above leave out. */
export function useRunDetail(id: string | undefined, active = false) {
	return useQuery({
		queryKey: ["run", id],
		queryFn: async () =>
			unwrap(await client.GET("/runs/{id}", { params: { path: { id: id ?? "" } } })),
		enabled: Boolean(id),
		refetchInterval: (q) => {
			if (q.state.error instanceof ApiError && q.state.error.status === 404) return false;
			const s = q.state.data?.run.status;
			return !active && (s === "completed" || s === "cancelled") ? false : 2000;
		},
	});
}
