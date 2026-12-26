import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { client, unwrap } from "../../lib/client";
import { HOUR, toClips } from "../../lib/timeline";
import type { Job, Runner } from "../../lib/types";
import { useRunDetails } from "../../lib/use-run-details";
import type { ShellContext } from "../layout";
import { Timeline, type View } from "./timeline";

/** What one machine has been doing. Same history as the overview, one track. */
export function MachineTimeline({ runner, now }: { runner: Runner; now: number }) {
	const nav = useNavigate();
	const { pollMs, reduceMotion } = useOutletContext<ShellContext>();
	const [view, setView] = useState<View>({ span: 2 * HOUR, end: null });
	const [head, setHead] = useState<number | null>(null);
	const { data } = useQuery({
		queryKey: ["runs", "timeline"],
		queryFn: async () => unwrap(await client.GET("/runs", { params: { query: { limit: 200 } } })),
		refetchInterval: pollMs(4000),
	});
	const runs = useMemo(() => data?.runs ?? [], [data]);
	const details = useRunDetails(runs);
	const clips = useMemo(() => {
		const jobs = new Map<string, Job[]>();
		for (const d of details) if (d.data.jobs) jobs.set(d.data.run.id, d.data.jobs);
		return toClips(runs, jobs).filter((c) => !c.waiting && c.job.runner_name === runner.name);
	}, [runs, details, runner.name]);
	const heads = useMemo(() => [{ id: runner.name, name: runner.name }], [runner.name]);
	return (
		<section className="machine-time" aria-label={`Jobs on ${runner.name}`}>
			<Timeline
				clips={clips}
				heads={heads}
				trackOf={() => runner.name}
				now={now}
				view={view}
				onView={setView}
				head={head}
				onHead={setHead}
				selected={null}
				onSelect={(id) => {
					const c = clips.find((x) => x.id === id);
					if (c) nav(`/runs/${c.run.id}?job=${encodeURIComponent(c.job.job_key)}`);
				}}
				loadedFrom={
					data && data.total > runs.length && runs.length > 0
						? Date.parse(runs[runs.length - 1]!.created_at)
						: null
				}
				reduceMotion={reduceMotion}
				emphasis={null}
			/>
		</section>
	);
}
