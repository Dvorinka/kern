import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../../lib/access";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";
import {
	fmtSecs,
	pushFanState,
	runElapsedSeconds,
	runFanState,
	type FanState,
	type PushGroup,
} from "../../lib/fan-adapter";
import { refName, relTime, shortSha } from "../../lib/format";
import type { Job, Run } from "../../lib/types";
import { ProjectTile, RunGlyph, StateNode, STATE_WORD } from "../fan/marks";

/** One push: what changed on the left, what it set off on the right. */
export function LedgerPush({
	push,
	preferred,
	showProject = true,
}: {
	push: PushGroup;
	preferred?: FanState;
	showProject?: boolean;
}) {
	const ts = new Date(push.at);
	const st = pushFanState(push);
	const run =
		push.runs.find((r) => runFanState(r, push.jobsByRun.get(r.id)) === (preferred ?? st)) ??
		push.runs[0]!;
	return (
		<li className={showProject ? "push" : "push solo"}>
			{showProject && <ProjectTile slug={push.project} size={32} />}
			<div className="push-id">
				<Link className="push-title" to={`/runs/${run.id}`}>
					{push.title}
				</Link>
				<p>
					{showProject && <Link to={`/projects/${push.project}`}>{push.project}</Link>}
					<span>{refName(push.ref)}</span>
					<code>{shortSha(push.sha)}</code>
					<span>
						{push.actor},{" "}
						<time dateTime={ts.toISOString()} title={ts.toLocaleString()}>
							{relTime(ts.toISOString())}
						</time>
					</span>
				</p>
			</div>
			<ul className="push-runs" aria-label="Workflows">
				{push.runs.map((r) => (
					<WorkflowRun key={r.id} run={r} jobs={push.jobsByRun.get(r.id) ?? []} />
				))}
			</ul>
		</li>
	);
}

function WorkflowRun({ run, jobs }: { run: Run; jobs: Job[] }) {
	const state = runFanState(run, jobs);
	const failure = jobs.find((j) => j.conclusion === "failure");
	const seconds = runElapsedSeconds(run);
	return (
		<li className={state}>
			<Link to={`/runs/${run.id}`}>
				<b>
					{run.workflow_name} <small>#{run.run_number}</small>
				</b>
				<RunGlyph run={run} jobs={jobs} height={16} width={208} />
				<span className="push-state">
					<StateNode state={state} size={16} decorative />
					<span>
						{state === "failed" && failure
							? `${failure.name} failed`
							: state === "failed" && run.classification
								? run.classification
								: STATE_WORD[state]}
						<time>{seconds > 0 ? fmtSecs(seconds) : ""}</time>
					</span>
				</span>
			</Link>
			<RunAction run={run} />
		</li>
	);
}

// RunAction offers the one thing a run in this state is waiting for.
function RunAction({ run }: { run: Run }) {
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const kind =
		run.status === "awaiting_approval"
			? "approve"
			: run.status === "in_progress" || run.status === "queued"
				? "cancel"
				: run.conclusion === "failure"
					? "rerun"
					: null;
	const act = useMutation({
		mutationFn: async () => {
			const params = { path: { id: run.id } };
			if (kind === "approve") {
				unwrap(await client.POST("/runs/{id}/approve", { params }));
			} else if (kind === "cancel") {
				unwrap(await client.POST("/runs/{id}/cancel", { params }));
			} else {
				unwrap(await client.POST("/runs/{id}/rerun", { params, body: { failed: true } }));
			}
		},
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["overview"] });
			qc.invalidateQueries({ queryKey: ["queue"] });
		},
	});
	if (!kind) return null;
	const allowed = kind === "approve" ? canAdmin : canWrite;
	const label = { approve: "Approve run", cancel: "Cancel run", rerun: "Re-run failed" }[kind];
	const denied = kind === "approve" ? ADMIN_ONLY_TITLE : WRITE_ONLY_TITLE;
	return (
		<button
			type="button"
			className="btn push-act"
			disabled={act.isPending || !allowed}
			title={act.error?.message ?? (allowed ? undefined : denied)}
			aria-label={`${label}: ${run.workflow_name} #${run.run_number}`}
			onClick={() => act.mutate()}
		>
			{act.error ? `${label} (retry)` : label}
		</button>
	);
}
