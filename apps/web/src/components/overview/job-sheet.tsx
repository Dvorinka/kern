import { useState } from "react";
import { Link } from "react-router-dom";
import { X } from "lucide-react";
import {
	fmtSecs,
	jobElapsedSeconds,
	jobFanState,
	nodeState,
	type FanJobState,
} from "../../lib/fan-adapter";
import { useRunDetail } from "../../lib/use-run-details";
import type { Step } from "../../lib/types";
import { Dialog } from "../fan/dialog";
import { StateNode } from "../fan/marks";
import { LogView } from "../log-view";
import { RunAction } from "../runs/run-action";

const VERB: Record<FanJobState, string> = {
	live: "Running for",
	queued: "Waiting for",
	approval: "Waiting for approval",
	done: "Passed in",
	failed: "Failed after",
	cancelled: "Cancelled after",
	blocked: "Waiting for other jobs",
	skipped: "Skipped",
};

const running = (s: Step) => s.status === "in_progress" || s.status === "running";

/** The step worth reading first: the failure, else where the job is now. */
const mainStep = (steps: Step[]): Step | undefined =>
	steps.find((s) => s.conclusion === "failure") ??
	steps.find(running) ??
	[...steps].reverse().find((s) => s.started_at);

/** One job's steps and log, over the overview, so a failure is read where it was seen. */
export function JobSheet({
	runId,
	jobId,
	onPick,
	onClose,
}: {
	runId: string;
	jobId: string;
	onPick: (jobId: string) => void;
	onClose: () => void;
}) {
	const detail = useRunDetail(runId);
	const [picked, setPicked] = useState<string | null>(null);
	const run = detail.data?.run;
	const jobs = detail.data?.jobs ?? [];
	const job = jobs.find((j) => j.id === jobId);
	const steps = job?.steps ?? [];
	const step = steps.find((s) => s.id === picked) ?? mainStep(steps);
	const state = job ? jobFanState(job) : "queued";
	const diagnosis = steps.find((s) => s.conclusion === "failure")?.diagnosis;
	const timed =
		job?.started_at && state !== "skipped" && state !== "blocked" && state !== "approval";

	return (
		<Dialog title={job ? `Job ${job.name}` : "Job"} onClose={onClose} sheet wide>
			<header className="js-head">
				<StateNode state={nodeState(state)} size={36} decorative />
				<div>
					<h2>{job?.name ?? "Loading job"}</h2>
					{run && job && (
						<p>
							{VERB[state]}
							{timed ? ` ${fmtSecs(jobElapsedSeconds(job))}` : ""}
							{job.runner_name ? ` on ${job.runner_name}` : ""}, {run.project_slug}{" "}
							{run.workflow_name} #{run.run_number}
						</p>
					)}
				</div>
				<div className="acts">
					{run && <RunAction run={run} />}
					{run && job && (
						<Link
							className="btn"
							to={`/runs/${run.id}?job=${encodeURIComponent(job.job_key)}${step ? `&step=${step.number}` : ""}`}
						>
							Open run
						</Link>
					)}
					<form method="dialog">
						<button className="icon-btn" aria-label="Close job">
							<X size={20} aria-hidden="true" />
						</button>
					</form>
				</div>
			</header>
			{jobs.length > 1 && (
				<ul className="js-jobs" aria-label="Jobs in this run">
					{jobs.map((j) => (
						<li key={j.id}>
							<button
								type="button"
								aria-pressed={j.id === jobId}
								onClick={() => {
									setPicked(null);
									onPick(j.id);
								}}
							>
								<StateNode state={nodeState(jobFanState(j))} size={22} />
								{j.name}
							</button>
						</li>
					))}
				</ul>
			)}
			{diagnosis && (
				<div className="js-why">
					<b>{diagnosis.summary}</b>
					{diagnosis.suggestion && <p>{diagnosis.suggestion}</p>}
				</div>
			)}
			<div className="js-body">
				{steps.length > 0 && job?.started_at && (
					<ol className="js-steps" aria-label="Steps">
						{steps.map((s) => (
							<li
								key={s.id}
								className={s.conclusion === "failure" ? "failed" : running(s) ? "live" : ""}
							>
								<button
									type="button"
									aria-pressed={s.id === step?.id}
									disabled={!s.started_at}
									onClick={() => setPicked(s.id)}
								>
									<span>{s.name}</span>
									<small>{s.started_at ? stepTime(s) : ""}</small>
								</button>
							</li>
						))}
					</ol>
				)}
				{step?.started_at ? (
					<LogView
						key={step.id}
						stepId={step.id}
						active={!step.completed_at && state === "live"}
						header={step.name}
						focusErrorSeq={step.conclusion === "failure" ? 1 : undefined}
					/>
				) : (
					<p className="js-note">
						{detail.isLoading
							? "Loading steps"
							: detail.isError
								? "The steps could not be loaded."
								: job?.queue_reason ||
									(state === "approval"
										? `Deploying to ${job?.environment || "this environment"} needs an approval.`
										: job?.started_at
											? "This job has no output."
											: "Output appears once a machine starts this job.")}
					</p>
				)}
			</div>
		</Dialog>
	);
}

function stepTime(s: Step): string {
	const end = s.completed_at ? Date.parse(s.completed_at) : Date.now();
	return fmtSecs((end - Date.parse(s.started_at!)) / 1000);
}
