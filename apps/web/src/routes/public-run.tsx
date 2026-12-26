import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import { ApiError, client, unwrap } from "../lib/client";
import type { PublicRunResponse } from "../lib/types";
import { Mark, STATE_WORD, StateNode } from "../components/fan/marks";
import { Branch, Leaf, Tree } from "../components/fan/tree";
import { EmptyState, Spinner } from "../components/ui";
import { fmtSecs, jobFanState, nodeState, runFanState } from "../lib/fan-adapter";
import { duration, relTime, refName, shortSha } from "../lib/format";

export function PublicRunPage() {
	const { id } = useParams<{ id: string }>();
	const { data, isLoading, error } = useQuery({
		queryKey: ["public-run", id],
		queryFn: async () =>
			unwrap(await client.GET("/public/runs/{id}", { params: { path: { id: id ?? "" } } })),
		retry: false,
		refetchInterval: (q) => {
			const s = q.state.data?.run.status;
			return s === "completed" || s === "cancelled" ? false : 2000;
		},
	});

	const missing = error instanceof ApiError && (error.status === 404 || error.status === 400);

	return (
		<main className="pg public">
			<nav>
				<Mark size={34} />
				<b>KERN</b>
				<Link
					to={data ? `/login?next=${encodeURIComponent(`/runs/${id}`)}` : "/login"}
					className="btn up"
				>
					Sign in
				</Link>
			</nav>
			{isLoading && <Spinner />}
			{!isLoading && error && (
				<EmptyState
					title={missing ? "Run not found" : "Could not load this run"}
					hint={
						missing
							? "It may have been deleted, or its page is only open to people who are signed in."
							: error.message
					}
				/>
			)}
			{data && <PublicBody data={data} />}
		</main>
	);
}

// useNow ticks once a second while the run is live so the elapsed readout
// moves; terminal runs render a static duration instead.
function useNow(active: boolean) {
	const [now, setNow] = useState(() => Date.now());
	useEffect(() => {
		if (!active) return;
		const t = setInterval(() => setNow(Date.now()), 1000);
		return () => clearInterval(t);
	}, [active]);
	return now;
}

function PublicBody({ data }: { data: PublicRunResponse }) {
	const { run, jobs } = data;
	const live = run.status === "in_progress" || run.status === "queued";
	const now = useNow(live);
	const state = runFanState(run);
	const time = run.started_at
		? fmtSecs(
				((run.completed_at ? Date.parse(run.completed_at) : now) - Date.parse(run.started_at)) /
					1000,
			)
		: "";
	return (
		<>
			<header className="ph">
				<div className="ph-id">
					<StateNode state={state} size={64} />
					<div>
						<h1>{run.commit_message.split("\n")[0] || run.workflow_name}</h1>
						<p>
							{run.project_slug} {run.workflow_name} #{run.run_number} on {refName(run.ref)}
							{run.actor && ` by ${run.actor}`}, <code>{shortSha(run.sha)}</code>
						</p>
					</div>
				</div>
				<p className="public-time">
					<b>
						{STATE_WORD[state]}
						{time && (live ? ` for ${time}` : ` in ${time}`)}
					</b>
					{run.started_at && <span>Started {relTime(run.started_at)}</span>}
				</p>
			</header>
			{jobs.length === 0 ? (
				<EmptyState title="No jobs yet" hint="They show up here as soon as the run starts." />
			) : (
				<Tree cols="22px minmax(0, 1fr) auto">
					{jobs.map((job, i) => {
						const js = nodeState(jobFanState(job));
						return (
							<Branch
								key={`${job.name}-${i}`}
								title={job.name}
								node={<StateNode state={js} size={40} />}
								note={job.started_at ? duration(job.started_at, job.completed_at) : STATE_WORD[js]}
							>
								{job.steps.map((step) => {
									const ss = nodeState(jobFanState(step));
									return (
										<Leaf
											key={step.number}
											tone={ss === "failed" || ss === "live" ? ss : undefined}
										>
											<StateNode state={ss} size={22} />
											<div>
												<b>{step.name}</b>
												{step.diagnosis && (
													<small>
														{step.diagnosis.summary}. {step.diagnosis.suggestion}
													</small>
												)}
											</div>
											<span className="num">
												{step.started_at && duration(step.started_at, step.completed_at)}
											</span>
										</Leaf>
									);
								})}
							</Branch>
						);
					})}
				</Tree>
			)}
			<p className="muted-note public-end">Sign in to read the logs.</p>
		</>
	);
}
