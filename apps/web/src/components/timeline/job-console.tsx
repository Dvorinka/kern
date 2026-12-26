import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { X } from "lucide-react";
import { client, unwrap } from "../../lib/client";
import {
	fmtSecs,
	jobElapsedSeconds,
	jobFanState,
	nodeState,
	type FanJobState,
} from "../../lib/fan-adapter";
import { refName, relTime } from "../../lib/format";
import type { Clip } from "../../lib/timeline";
import { useRunDetail } from "../../lib/use-run-details";
import type { Job, Step } from "../../lib/types";
import { StateNode } from "../fan/marks";
import { RunAction } from "../runs/ledger";

const ANSI = /\u001b\[[0-9;]*[A-Za-z]/g;
const TAIL_BYTES = 6000;
const TAIL_LINES = 40;

const VERB: Record<FanJobState, string> = {
	live: "Running for",
	queued: "Waiting for",
	approval: "Waiting for approval for",
	done: "Passed in",
	failed: "Failed after",
	cancelled: "Cancelled after",
	blocked: "Waiting for",
	skipped: "Skipped after",
};

/** The step worth reading first: the failure, else where the job is now. */
export const mainStep = (steps: Step[]): Step | null =>
	steps.find((s) => s.conclusion === "failure") ??
	steps.find((s) => s.status === "in_progress" || s.status === "running") ??
	[...steps].reverse().find((s) => s.started_at) ??
	null;

/** The job picked on the timeline: its run, steps and log, side by side. */
export function JobConsole({
	clip,
	jobs,
	now,
	picked,
	onStep,
	onPick,
	onClose,
}: {
	clip: Clip;
	jobs: Job[];
	now: number;
	/** The step to show, or null for the one that matters. */
	picked: string | null;
	onStep: (id: string) => void;
	onPick: (jobId: string) => void;
	onClose: () => void;
}) {
	const { run, job } = clip;
	const detail = useRunDetail(run.id, clip.end == null);
	const steps = detail.data?.jobs.find((j) => j.id === job.id)?.steps ?? [];
	const step = steps.find((s) => s.id === picked) ?? mainStep(steps);
	const seconds = ((clip.end ?? now) - clip.start) / 1000;
	const diagnosis = steps.find((s) => s.conclusion === "failure")?.diagnosis;
	const longest = Math.max(1, ...steps.map((s) => stepSeconds(s, now)));

	const open = `/runs/${run.id}?job=${encodeURIComponent(job.job_key)}${step ? `&step=${step.number}` : ""}`;

	return (
		<section className="con" aria-label={`Job ${job.name}`}>
			<header className="con-head">
				<StateNode state={nodeState(clip.state)} size={22} decorative />
				<h2>{job.name}</h2>
				<p className={`state-word ${clip.state}`}>
					{VERB[clip.state]} {fmtSecs(seconds)}
					{job.runner_name ? ` on ${job.runner_name}` : ""}
				</p>
				<div className="con-acts">
					<RunAction run={run} />
					<Link className="btn" to={open}>
						Open run
					</Link>
					<button
						type="button"
						className="icon-btn"
						aria-label="Close job"
						title="Close (Esc)"
						onClick={onClose}
					>
						<X size={18} aria-hidden="true" />
					</button>
				</div>
			</header>

			<div className="con-run">
				<b>{run.commit_message?.split("\n")[0] || `${run.workflow_name} #${run.run_number}`}</b>
				<p>
					<Link to={`/projects/${run.project_slug}`}>{run.project_slug}</Link>
					<span>
						{run.workflow_name} #{run.run_number}
					</span>
					<span>{refName(run.ref)}</span>
					<span>
						{run.actor}, {relTime(run.created_at)}
					</span>
				</p>
				<ol aria-label="Jobs in this run">
					{jobs.map((j) => {
						const s = jobFanState(j);
						const drawn = j.started_at != null || s === "queued" || s === "approval";
						return (
							<li key={j.id}>
								<button
									type="button"
									aria-pressed={j.id === job.id}
									disabled={!drawn}
									title={drawn ? undefined : s === "skipped" ? "Skipped" : "Has not started"}
									onClick={() => onPick(j.id)}
								>
									<StateNode state={nodeState(s)} size={16} decorative />
									<span>{j.name}</span>
									<small>{j.started_at ? fmtSecs(jobElapsedSeconds(j, now)) : ""}</small>
								</button>
							</li>
						);
					})}
				</ol>
			</div>

			{steps.length > 0 && job.started_at && (
				<ol className="con-steps" aria-label="Steps">
					{steps.map((s) => {
						const secs = stepSeconds(s, now);
						const cls =
							s.conclusion === "failure"
								? "failed"
								: s.status === "in_progress" || s.status === "running"
									? "live"
									: "done";
						return (
							<li key={s.id}>
								<button
									type="button"
									className={cls}
									aria-pressed={s.id === step?.id}
									disabled={!s.started_at}
									onClick={() => onStep(s.id)}
								>
									<span>{s.name}</span>
									<small>{s.started_at ? fmtSecs(secs) : ""}</small>
									<i style={{ width: `${(secs / longest) * 100}%` }} aria-hidden="true" />
								</button>
							</li>
						);
					})}
				</ol>
			)}

			{diagnosis && (
				<div className="con-why">
					<b>{diagnosis.summary}</b>
					{diagnosis.suggestion && <p>{diagnosis.suggestion}</p>}
				</div>
			)}
			{step?.started_at ? (
				<LogTail key={step.id} step={step} live={!step.completed_at && clip.state === "live"} />
			) : (
				<p className="con-note">
					{detail.isLoading
						? "Loading steps"
						: detail.isError
							? "The steps could not be loaded."
							: job.queue_reason ||
								(clip.state === "approval"
									? `Deploying to ${job.environment || "this environment"} needs an approval.`
									: job.started_at
										? "This job has no output."
										: "Output appears once a runner starts this job.")}
				</p>
			)}
		</section>
	);
}

function stepSeconds(s: Step, now: number): number {
	if (!s.started_at) return 0;
	const end = s.completed_at ? Date.parse(s.completed_at) : now;
	return Math.max(0, (end - Date.parse(s.started_at)) / 1000);
}

/** The end of one step's log, following along while it runs. */
function LogTail({ step, live }: { step: Step; live: boolean }) {
	const ref = useRef<HTMLPreElement>(null);
	const { data, isError } = useQuery({
		queryKey: ["log-tail", step.id, live],
		queryFn: async () => {
			const params = { path: { stepID: step.id } };
			const first = unwrap(
				await client.GET("/steps/{stepID}/logs", {
					params: { ...params, query: { limit: TAIL_BYTES } },
				}),
			);
			if (first.size <= first.next_offset) return first.text;
			// Longer than one page: skip to the end.
			const last = unwrap(
				await client.GET("/steps/{stepID}/logs", {
					params: {
						...params,
						query: { offset: Math.max(0, first.size - TAIL_BYTES), limit: TAIL_BYTES },
					},
				}),
			);
			return last.text.slice(last.text.indexOf("\n") + 1);
		},
		refetchInterval: live ? 2000 : false,
	});
	const lines = (data ?? "")
		.replace(ANSI, "")
		.split("\n")
		.filter((l) => l.trim() && !l.startsWith("##[endgroup]"))
		.slice(-TAIL_LINES);
	const count = lines.length;
	useEffect(() => {
		const el = ref.current;
		if (el) el.scrollTop = el.scrollHeight;
	}, [count, data]);
	return (
		<pre className="con-log" ref={ref} tabIndex={0} aria-label={`End of the ${step.name} log`}>
			{isError ? (
				<span className="err">The log could not be loaded.</span>
			) : count === 0 ? (
				<span className="dim">{data == null ? "Loading log" : "No output yet"}</span>
			) : (
				lines.map((l, i) => {
					const m = /^##\[(\w+)\](.*)$/.exec(l);
					const cls =
						m?.[1] === "error" || /^(--- )?FAIL\b/.test(l)
							? "err"
							: m?.[1] === "warning"
								? "warn"
								: m?.[1] === "group"
									? "grp"
									: undefined;
					return (
						<span key={i} className={cls}>
							{m ? m[2] : l}
						</span>
					);
				})
			)}
		</pre>
	);
}
