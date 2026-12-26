import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo, useState } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { client, unwrap } from "../../lib/client";
import { HOUR, toClips } from "../../lib/timeline";
import type { Job, Runner } from "../../lib/types";
import { useRunDetails } from "../../lib/use-run-details";
import type { ShellContext } from "../layout";
import { Floor } from "../floor/floor";
import { ClipFacts, Timeline, type View } from "./timeline";

/** What one machine has been doing. Same history as the overview, one track. */
export function MachineTimeline({ runner, now }: { runner: Runner; now: number }) {
	const nav = useNavigate();
	const { pollMs, reduceMotion, paused } = useOutletContext<ShellContext>();
	const [view, setView] = useState<View>({ span: HOUR, end: null });
	const [head, setHead] = useState<number | null>(null);
	const [flat, setFlat] = useState(false);
	const noFloor = useCallback(() => setFlat(true), []);
	const trackOf = useCallback(() => runner.name, [runner.name]);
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
	const off = runner.status === "offline";
	const slots = Math.max(1, runner.concurrency || 1);
	const heads = useMemo(
		() => [{ id: runner.name, name: runner.name, off, slots }],
		[runner.name, off, slots],
	);
	const open = (id: string | null) => {
		const c = clips.find((x) => x.id === id);
		if (c) nav(`/runs/${c.run.id}?job=${encodeURIComponent(c.job.job_key)}`);
	};
	if (!flat)
		return (
			<section className="machine-floor" aria-label={`Jobs on ${runner.name}`}>
				<Floor
					solo
					clips={clips}
					heads={heads}
					trackOf={trackOf}
					now={now}
					at={view.end}
					span={view.span}
					onMove={(end) => setView((v) => ({ ...v, end }))}
					onSpan={(span) => setView((v) => ({ ...v, span }))}
					selected={null}
					onSelect={open}
					steps={[]}
					step={null}
					lit={null}
					pins={[]}
					reduceMotion={reduceMotion}
					paused={paused}
					card={(c) => <ClipFacts clip={c} now={now} />}
					onFail={noFloor}
				/>
				{view.end != null && (
					<button
						type="button"
						className="btn"
						onClick={() => setView((v) => ({ ...v, end: null }))}
					>
						Back to live
					</button>
				)}
			</section>
		);
	return (
		<section className="machine-time" aria-label={`Jobs on ${runner.name}`}>
			<Timeline
				clips={clips}
				heads={heads}
				trackOf={trackOf}
				now={now}
				view={view}
				onView={setView}
				head={head}
				onHead={setHead}
				selected={null}
				onSelect={open}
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
