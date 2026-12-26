import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useEffect, useMemo, useRef, useState } from "react";
import { marked } from "marked";
import DOMPurify from "dompurify";
import {
	AlertTriangle,
	ArrowDown,
	ArrowLeft,
	Check,
	Copy,
	Download,
	ExternalLink,
	Link2,
	RotateCw,
	Wrench,
	X,
} from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { client, unwrap } from "../lib/client";
import {
	fmtSecs,
	inferJobKind,
	jobElapsedSeconds,
	jobFanState,
	runFanState,
} from "../lib/fan-adapter";
import type { Annotation, Deployment, Job, Step } from "../lib/types";
import { useAuth } from "../lib/auth";
import { LogView } from "../components/log-view";
import { RunCompare } from "../components/run-compare";
import { FanTrace } from "../components/fan/trace";
import { RunGantt } from "../components/gantt";
import { KindLegend, ProjectTile, RunGlyph, StateNode, Swatch } from "../components/fan/marks";
import { CopyButton } from "../components/fan/dialog";
import { TestsPanel } from "../components/tests-panel";
import { Button, Spinner, cn } from "../components/ui";
import { bytes, duration, refName, relTime, shortSha } from "../lib/format";

type ConsoleTab = "logs" | "summary" | "annotations" | "tests" | "artifacts" | "details";

export function RunDetailPage() {
	const { id } = useParams<{ id: string }>();
	const { canAdmin, canWrite } = useAuth();
	const qc = useQueryClient();
	const nav = useNavigate();
	const [params, setParams] = useSearchParams();
	const logRef = useRef<HTMLHeadingElement>(null);
	const [consoleTab, setConsoleTab] = useState<ConsoleTab>("logs");
	const [traceView, setTraceView] = useState<"trace" | "gantt">("trace");
	const [share, setShare] = useState<number | null>(null);
	const [focusErrorSeq, setFocusErrorSeq] = useState(0);
	const [diagCopied, setDiagCopied] = useState(false);
	const diagTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
	const [bundleText, setBundleText] = useState("");
	const [tick, setTick] = useState(0);

	useEffect(
		() => () => {
			if (diagTimer.current != null) clearTimeout(diagTimer.current);
		},
		[],
	);

	const { data, isLoading } = useQuery({
		queryKey: ["run", id],
		queryFn: async () =>
			unwrap(await client.GET("/runs/{id}", { params: { path: { id: id ?? "" } } })),
		refetchInterval: (q) => {
			const s = q.state.data?.run.status;
			return s === "completed" || s === "cancelled" ? false : 2000;
		},
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
	});
	const { data: settings } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
		staleTime: 60_000,
	});
	const { data: siblingsData } = useQuery({
		queryKey: ["runs", "siblings", data?.run.project_slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/runs", {
					params: { query: { project: data!.run.project_slug, limit: 25 } },
				}),
			),
		enabled: Boolean(data?.run.project_slug && data?.run.sha),
		staleTime: 15_000,
	});

	const live =
		data?.run.status === "in_progress" ||
		data?.run.status === "queued" ||
		data?.run.status === "awaiting_approval";

	useEffect(() => {
		if (!live) return;
		const t = setInterval(() => setTick((n) => n + 1), 1000);
		return () => clearInterval(t);
	}, [live]);
	void tick;

	const cancel = useMutation({
		mutationFn: async () =>
			unwrap(await client.POST("/runs/{id}/cancel", { params: { path: { id: id ?? "" } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["run", id] }),
	});
	const approve = useMutation({
		mutationFn: async () =>
			unwrap(await client.POST("/runs/{id}/approve", { params: { path: { id: id ?? "" } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["run", id] }),
	});
	const rerun = useMutation({
		mutationFn: async (body?: { failed?: boolean; jobs?: string[] }) =>
			unwrap(
				await client.POST("/runs/{id}/rerun", {
					params: { path: { id: id ?? "" } },
					...(body ? { body } : {}),
				}),
			),
		onSuccess: (res, body) => {
			qc.invalidateQueries({ queryKey: ["run", id] });
			qc.invalidateQueries({ queryKey: ["runs"] });
			const inPlace = Boolean(body?.failed || (body?.jobs && body.jobs.length > 0));
			if (!inPlace && res.run?.id && res.run.id !== id) nav(`/runs/${res.run.id}`);
		},
	});

	const wantJob = params.get("job");
	const wantStep = params.get("step");

	const jobs = data?.jobs ?? [];
	const selectedJob: Job | undefined = useMemo(() => {
		if (!jobs.length) return undefined;
		if (wantJob) {
			const hit = jobs.find(
				(j) => j.job_key === wantJob || j.id === wantJob || j.key === wantJob || j.name === wantJob,
			);
			if (hit) return hit;
		}
		return (
			jobs.find((j) => j.conclusion === "failure") ??
			jobs.find((j) => j.status === "in_progress") ??
			jobs.find((j) => j.status === "waiting_approval") ??
			jobs[0]
		);
	}, [jobs, wantJob]);

	const steps = selectedJob?.steps ?? [];
	const selectedStep: Step | undefined = useMemo(() => {
		if (!steps.length) return undefined;
		if (wantStep) {
			const n = Number(wantStep);
			const hit = steps.find((s) => s.number === n);
			if (hit) return hit;
		}
		return (
			steps.find((s) => s.conclusion === "failure") ??
			steps.find((s) => s.status === "running") ??
			steps[steps.length - 1]
		);
	}, [steps, wantStep]);

	const pick = (job: Job, nextShare: number | null, stepNum?: number | null) => {
		setShare(nextShare);
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				n.set("job", job.job_key);
				if (stepNum != null) n.set("step", String(stepNum));
				else if (stepNum === null) n.delete("step");
				return n;
			},
			{ replace: true },
		);
	};

	// A failed step opens at its first error line instead of scrolling to the
	// bottom of the tail, so the relevant lines are visible without hunting.
	useEffect(() => {
		if (consoleTab === "logs" && selectedStep?.conclusion === "failure") {
			setFocusErrorSeq((n) => n + 1);
		}
	}, [selectedJob?.id, selectedStep?.id, selectedStep?.conclusion, consoleTab]);

	const focusLog = () => {
		setConsoleTab("logs");
		requestAnimationFrame(() => {
			logRef.current?.focus({ preventScroll: true });
			logRef.current?.scrollIntoView({
				block: matchMedia("(min-width: 1100px)").matches ? "nearest" : "start",
			});
		});
	};

	const jumpToError = () => {
		const failedJob = jobs.find((j) => j.conclusion === "failure") ?? selectedJob;
		if (!failedJob) return;
		const failedStep = failedJob.steps?.find((s) => s.conclusion === "failure");
		pick(failedJob, null, failedStep?.number ?? null);
		setFocusErrorSeq((n) => n + 1);
		focusLog();
	};

	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			const target = e.target as HTMLElement | null;
			if (target && ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName)) return;
			if (!jobs.length || !selectedJob) return;
			const idx = jobs.findIndex((j) => j.id === selectedJob.id);
			if (e.key === "[") {
				const prev = jobs[(idx - 1 + jobs.length) % jobs.length]!;
				pick(prev, null, null);
			} else if (e.key === "]") {
				const next = jobs[(idx + 1) % jobs.length]!;
				pick(next, null, null);
			} else if (e.key === "e") {
				jumpToError();
			} else if (e.key === "/") {
				const filterInput = document.querySelector<HTMLInputElement>(
					'.recorder-console input[aria-label="Filter log lines"]',
				);
				if (filterInput) {
					e.preventDefault();
					filterInput.focus();
				}
			}
		};
		window.addEventListener("keydown", onKey);
		return () => window.removeEventListener("keydown", onKey);
	});

	const loadDiagnose = async () => {
		if (!id) return "";
		const d = unwrap(await client.GET("/runs/{id}/diagnose", { params: { path: { id } } }));
		const text = JSON.stringify(d, null, 2);
		setBundleText(text);
		return text;
	};

	const copyDiagnosis = async () => {
		try {
			const text = bundleText || (await loadDiagnose());
			await navigator.clipboard.writeText(text);
			setDiagCopied(true);
			if (diagTimer.current != null) clearTimeout(diagTimer.current);
			diagTimer.current = setTimeout(() => setDiagCopied(false), 2000);
		} catch {
			// clipboard unavailable
		}
	};

	if (isLoading || !data) return <Spinner />;
	const { run } = data;
	const state = runFanState(run, jobs);
	const title = run.commit_message?.split("\n")[0] || `${run.workflow_name} #${run.run_number}`;
	const runnerNames = new Map((runnersData?.runners ?? []).map((r) => [r.id, r.name]));
	const failedJob = jobs.find((j) => j.conclusion === "failure");
	const failedStep = failedJob?.steps?.find((s) => s.conclusion === "failure" && s.diagnosis);
	const siblings = (siblingsData?.runs ?? []).filter((r) => r.sha && r.sha === run.sha);
	const totalDur = duration(run.started_at ?? run.created_at, run.completed_at);

	const counts = (["success", "failure", "skipped", "cancelled"] as const).flatMap((c) => {
		const n = jobs.filter((j) => j.conclusion === c).length;
		return n ? [`${n} ${c === "success" ? "passed" : c === "failure" ? "failed" : c}`] : [];
	});
	const headline =
		state === "failed" && failedJob
			? `${failedJob.name} failed`
			: state === "live"
				? `Running for ${totalDur}`
				: state === "queued"
					? `Waiting for ${totalDur}`
					: state === "approval"
						? "Waiting for approval"
						: state === "cancelled"
							? `Cancelled after ${totalDur}`
							: `Passed in ${totalDur}`;
	const subline =
		state === "failed"
			? `${counts.join(", ")} in ${totalDur}.`
			: state === "approval"
				? "Review pending environment gates before deployment continues."
				: `${jobs.length} ${jobs.length === 1 ? "job" : "jobs"} / ${run.event} by ${run.actor}`;

	const usedRunner =
		selectedJob && selectedJob.runner_id
			? runnersData?.runners.find((r) => r.id === selectedJob.runner_id)
			: runnersData?.runners.find((r) => r.name === selectedJob?.runner_name);
	const canRerunJob =
		Boolean(selectedJob) &&
		!live &&
		(selectedJob!.status === "completed" || selectedJob!.status === "cancelled");
	const allAnnotations = selectedStep?.annotations ?? [];

	return (
		<>
			<Link className="fan-back" to="/runs">
				<ArrowLeft size={15} aria-hidden="true" /> Runs
			</Link>
			<header className={failedJob ? "fan-head runhead failed-head" : "fan-head runhead"}>
				<div>
					<div className="runtitle">
						<ProjectTile slug={run.project_slug} size={40} />
						<div className="two">
							<b>{title}</b>
							<small>
								<Link to={`/projects/${run.project_slug}`}>{run.project_slug}</Link>
								<span>
									{run.workflow_name} #{run.run_number}
								</span>
								<span>{refName(run.ref)}</span>
								<code>{shortSha(run.sha)}</code>
								<span>
									{run.actor}, {relTime(run.created_at)}
								</span>
								{settings?.public_ci === "on" && (
									<Link to={`/ci/${run.id}`} className="public-link">
										Public page
									</Link>
								)}
							</small>
						</div>
					</div>
					{!failedJob && (
						<>
							<h1 className={state}>
								<StateNode state={state} size={34} decorative />
								{headline}
							</h1>
							<p>{subline}</p>
						</>
					)}
				</div>
				<div className="acts">
					{run.status === "awaiting_approval" && (
						<button
							type="button"
							className="btn solid"
							onClick={() => approve.mutate()}
							disabled={approve.isPending || !canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : "Approve this fork-held run"}
						>
							Approve run
						</button>
					)}
					{live && (
						<button
							type="button"
							className="btn"
							onClick={() => cancel.mutate()}
							disabled={cancel.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Cancel run"}
						>
							Cancel run
						</button>
					)}
					{failedJob && (
						<button
							type="button"
							className="btn"
							onClick={() => rerun.mutate({ failed: true })}
							disabled={rerun.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Re-run failed jobs"}
						>
							<RotateCw size={14} aria-hidden="true" /> Re-run failed
						</button>
					)}
					<button
						type="button"
						className={failedJob ? "btn" : "btn solid"}
						onClick={() => rerun.mutate(undefined)}
						disabled={rerun.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Re-run every job"}
					>
						<RotateCw size={14} aria-hidden="true" /> Re-run all jobs
					</button>
				</div>
			</header>

			{(rerun.error || cancel.error || approve.error) && (
				<p className="form-err">{(rerun.error ?? cancel.error ?? approve.error)?.message}</p>
			)}

			{siblings.length > 1 && (
				<nav className="siblings" aria-label="Workflows in this push">
					{siblings.map((r) => (
						<Link
							key={r.id}
							to={`/runs/${r.id}`}
							className={r.id === run.id ? "on" : ""}
							aria-current={r.id === run.id ? "page" : undefined}
						>
							<RunGlyph run={r} height={24} />
							<span>
								{r.workflow_name} #{r.run_number}
							</span>
						</Link>
					))}
				</nav>
			)}

			<ApprovalGate
				deployments={data.deployments ?? []}
				jobs={jobs}
				onDone={() => qc.invalidateQueries({ queryKey: ["run", id] })}
			/>

			<RunCompare baseline={data.baseline} run={run} jobs={jobs} />

			{failedJob && (
				<section className="answer" aria-label="Why it failed">
					<div className="failure-status">
						<h1>
							<StateNode state="failed" size={28} decorative /> {headline}
						</h1>
						<p>{subline}</p>
					</div>
					<div>
						<h2>
							{failedStep?.diagnosis?.summary ||
								failedJob.error ||
								`Job ${failedJob.name} exited with failure.`}
						</h2>
						<code>
							{failedStep?.diagnosis?.kind || failedJob.classification || "failure"}
							{failedStep ? ` / step ${failedStep.number}: ${failedStep.name}` : ""}
						</code>
						{failedStep?.diagnosis?.suggestion && <pre>{failedStep.diagnosis.suggestion}</pre>}
						{failedStep?.diagnosis?.remediation && (
							<RemediationBar job={failedJob} step={failedStep} />
						)}
						{(data.similar_failures?.length ?? 0) > 0 && (
							<div className="similar-failures">
								<b>Same failure seen recently</b>
								<ul>
									{data.similar_failures!.map((f) => (
										<li key={`${f.run_id}-${f.job_id}`}>
											<Link to={`/runs/${f.run_id}?job=${encodeURIComponent(f.job_id)}`}>
												{f.workflow_name} #{f.run_number} / {f.job_name}
											</Link>
											{f.failure_step ? ` / ${f.failure_step}` : ""} /{" "}
											{relTime(f.completed_at ?? undefined)}
										</li>
									))}
								</ul>
							</div>
						)}
					</div>
					<div>
						<p>
							Keys: <code>[</code> / <code>]</code> switch jobs, <code>e</code> jumps to error,{" "}
							<code>/</code> filters log lines.
						</p>
						<div className="acts">
							<button
								type="button"
								className="btn solid"
								onClick={() => rerun.mutate({ jobs: [failedJob.key] })}
								disabled={rerun.isPending}
							>
								<RotateCw size={14} aria-hidden="true" /> Re-run {failedJob.name}
							</button>
							<button type="button" className="btn" onClick={jumpToError}>
								<ArrowDown size={14} aria-hidden="true" /> Jump to error
							</button>
							<button type="button" className="btn" onClick={() => void copyDiagnosis()}>
								{diagCopied ? (
									<Check size={14} aria-hidden="true" />
								) : (
									<Copy size={14} aria-hidden="true" />
								)}{" "}
								<span aria-live="polite">{diagCopied ? "Copied" : "Copy diagnosis"}</span>
							</button>
						</div>
					</div>
				</section>
			)}

			{selectedJob && (
				<section className="run-recorder" aria-label="Run timeline and console">
					<div className="recorder-grid">
						<div className="recorder-trace">
							<div className="recorder-title">
								<h2>Timeline</h2>
								<div className="recorder-view-toggle" role="group" aria-label="Timeline view">
									<button
										type="button"
										className={traceView === "trace" ? "on" : ""}
										aria-pressed={traceView === "trace"}
										onClick={() => setTraceView("trace")}
									>
										Trace
									</button>
									<button
										type="button"
										className={traceView === "gantt" ? "on" : ""}
										aria-pressed={traceView === "gantt"}
										onClick={() => setTraceView("gantt")}
										title="Phase timing and critical path view"
									>
										Gantt
									</button>
								</div>
								<KindLegend tone="stage" />
							</div>
							{traceView === "trace" ? (
								<FanTrace
									key={run.id}
									run={run}
									jobs={jobs}
									selectedJob={selectedJob}
									runners={runnerNames}
									pickTime={share}
									onPick={(j, s, stepNum) => {
										pick(j, s, stepNum);
										setConsoleTab("logs");
									}}
								/>
							) : (
								<RunGantt
									key={run.id}
									run={run}
									jobs={jobs}
									runners={runnerNames}
									showHeader={false}
									onPickJob={(jobID) => {
										const j = jobs.find(
											(x) => x.id === jobID || x.job_key === jobID || x.key === jobID,
										);
										if (j) {
											pick(j, null, null);
											setConsoleTab("logs");
										}
									}}
								/>
							)}
							<button type="button" className="recorder-jump" onClick={focusLog}>
								Open {selectedJob.name} log <ArrowDown size={14} aria-hidden="true" />
							</button>
						</div>

						<div className="recorder-console">
							<div className="recorder-title">
								<h2 ref={logRef} tabIndex={-1}>
									<Swatch
										kind={inferJobKind(selectedJob.job_key, selectedJob.name)}
										tone={jobFanState(selectedJob) === "failed" ? "stage-fail" : "stage-live"}
										size={16}
									/>{" "}
									{selectedJob.name}
								</h2>
								<div className="recorder-head-acts">
									{usedRunner && (
										<Link to={`/runners?runner=${usedRunner.id}`}>{usedRunner.name}</Link>
									)}
									{canRerunJob && (
										<button
											type="button"
											className="btn ghost-stage tiny"
											disabled={rerun.isPending}
											onClick={() => rerun.mutate({ jobs: [selectedJob.key] })}
										>
											<RotateCw size={12} aria-hidden="true" /> Re-run job
										</button>
									)}
								</div>
							</div>
							<p className="recorder-job">
								{selectedJob.runner_version ? `${selectedJob.runner_version} / ` : ""}
								{selectedJob.image || "host executor"}
								{selectedJob.started_at
									? ` / waited ${duration(selectedJob.queued_at, selectedJob.started_at)} / ran ${fmtSecs(jobElapsedSeconds(selectedJob))}`
									: ` / ${selectedJob.queue_reason || jobFanState(selectedJob)}`}
							</p>

							{steps.length > 0 && (
								<ol className="recorder-steps" aria-label="Job steps">
									{steps.map((s) => {
										const stCls =
											s.conclusion === "failure"
												? "bad"
												: s.status === "running"
													? "live"
													: s.status === "completed"
														? "ok"
														: "";
										const active = selectedStep?.id === s.id;
										return (
											<li key={s.id}>
												<button
													type="button"
													aria-pressed={active}
													title={s.name}
													onClick={() => {
														pick(selectedJob, null, s.number);
														setConsoleTab("logs");
													}}
												>
													<i className={stCls} aria-hidden="true" />
													<span>{s.name}</span>
													<small>{duration(s.started_at, s.completed_at)}</small>
												</button>
											</li>
										);
									})}
								</ol>
							)}

							<div className="recorder-tabs" role="tablist" aria-label="Console panel">
								{(
									[
										["logs", "Logs"],
										["summary", "Summary"],
										["annotations", `Annotations (${allAnnotations.length})`],
										["tests", "Tests"],
										["artifacts", "Artifacts & Previews"],
										["details", "Details"],
									] as const
								).map(([key, label]) => (
									<button
										key={key}
										type="button"
										role="tab"
										aria-selected={consoleTab === key}
										onClick={() => setConsoleTab(key)}
									>
										{label}
									</button>
								))}
							</div>

							<div className="recorder-body">
								{consoleTab === "logs" && (
									<>
										{(selectedJob.config_warnings?.length ?? 0) > 0 && (
											<div className="recorder-warn">
												<AlertTriangle size={14} aria-hidden="true" />
												<span>{selectedJob.config_warnings!.join(" / ")}</span>
											</div>
										)}
										{selectedStep ? (
											<LogView
												key={selectedStep.id}
												stepId={selectedStep.id}
												active={live && selectedStep.status === "running"}
												header={selectedStep.name}
												focusErrorSeq={focusErrorSeq}
												seekShare={share}
											/>
										) : (
											<p className="recorder-empty">
												{selectedJob.status === "waiting_approval"
													? `Deployment to ${selectedJob.environment || "environment"} awaits approval.`
													: selectedJob.queue_reason
														? `Queued: ${selectedJob.queue_reason}`
														: "Log output appears once a runner starts this job."}
											</p>
										)}
									</>
								)}
								{consoleTab === "summary" &&
									(selectedStep?.has_summary ? (
										<StepSummary stepId={selectedStep.id} />
									) : (
										<p className="recorder-empty">No GITHUB_STEP_SUMMARY recorded for this step.</p>
									))}
								{consoleTab === "annotations" &&
									(allAnnotations.length > 0 ? (
										<AnnotationList annotations={allAnnotations} />
									) : (
										<p className="recorder-empty">No annotations emitted by this step.</p>
									))}
								{consoleTab === "tests" && <TestsPanel runId={run.id} />}
								{consoleTab === "artifacts" && (
									<div className="recorder-stack">
										<RunArtifacts runId={run.id} />
										<JobPreviews key={selectedJob.id} job={selectedJob} active={live} />
									</div>
								)}
								{consoleTab === "details" && (
									<dl className="recorder-details">
										<div>
											<dt>Runs on</dt>
											<dd>{selectedJob.runs_on.join(", ") || "any"}</dd>
										</div>
										<div>
											<dt>Image</dt>
											<dd>{selectedJob.image || "host"}</dd>
										</div>
										<div>
											<dt>Environment</dt>
											<dd>{selectedJob.environment || "none"}</dd>
										</div>
										<div>
											<dt>Peak CPU</dt>
											<dd>
												{selectedJob.metrics?.cpu_pct_peak != null
													? `${Math.round(selectedJob.metrics.cpu_pct_peak)}%`
													: "-"}
											</dd>
										</div>
										<div>
											<dt>Peak Memory</dt>
											<dd>
												{selectedJob.metrics?.mem_bytes_peak != null
													? bytes(selectedJob.metrics.mem_bytes_peak)
													: "-"}
											</dd>
										</div>
										<div>
											<dt>Peak Disk</dt>
											<dd>
												{selectedJob.metrics?.disk_bytes_peak != null
													? bytes(selectedJob.metrics.disk_bytes_peak)
													: "-"}
											</dd>
										</div>
										<div>
											<dt>Attempt</dt>
											<dd>{selectedJob.attempt}</dd>
										</div>
										{selectedJob.outputs && Object.keys(selectedJob.outputs).length > 0 && (
											<div className="wide">
												<dt>Outputs</dt>
												<dd>
													<pre>{JSON.stringify(selectedJob.outputs, null, 2)}</pre>
												</dd>
											</div>
										)}
										<div className="wide">
											<dt>Diagnosis bundle</dt>
											<dd>
												<CopyButton text={bundleText} label="Copy JSON" />
												{!bundleText && (
													<button
														type="button"
														className="btn ghost-stage tiny"
														onClick={() => void loadDiagnose()}
													>
														Load bundle
													</button>
												)}
											</dd>
										</div>
									</dl>
								)}
							</div>
						</div>
					</div>
				</section>
			)}
		</>
	);
}

function RemediationBar({ job, step }: { job: Job; step: Step }) {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const approve = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.POST("/jobs/{id}/remediate", {
					params: { path: { id: job.id } },
					body: { step: step.number },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["run"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	const dismiss = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.POST("/jobs/{id}/remediate-dismiss", {
					params: { path: { id: job.id } },
					body: { step: step.number },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["run"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	const rem = step.diagnosis?.remediation;
	if (!rem) return null;
	const pending = Boolean(
		step.diagnosis?.fixable && !rem.approved && !rem.applied && !rem.dismissed,
	);
	return (
		<div className="rem-bar">
			{rem.fix?.length > 0 && <code>{rem.fix.join(" && ")}</code>}
			{pending ? (
				<div className="acts">
					<Button
						size="sm"
						variant="primary"
						disabled={approve.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Approve and retry"}
						onClick={() => approve.mutate()}
					>
						<Wrench size={12} /> Approve and retry
					</Button>
					<Button
						size="sm"
						variant="ghost"
						disabled={dismiss.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Dismiss remediation"}
						onClick={() => dismiss.mutate()}
					>
						<X size={12} /> Dismiss
					</Button>
				</div>
			) : (
				<span className="rem-state">
					{rem.applied
						? "applied"
						: rem.approved
							? "approved"
							: rem.dismissed
								? "dismissed"
								: rem.result || "proposed"}
				</span>
			)}
		</div>
	);
}

function AnnotationList({ annotations }: { annotations: Annotation[] }) {
	const color = (l: string) =>
		l === "error"
			? "var(--stage-fail)"
			: l === "warning"
				? "var(--stage-hold)"
				: "var(--stage-dim)";
	return (
		<div className="ann-list">
			{annotations.map((a, i) => (
				<div key={i} className="ann-row">
					<span style={{ color: color(a.level) }}>{a.level}</span>
					<div>
						{a.title && <b>{a.title}: </b>}
						{a.file && (
							<code>
								{a.file}
								{a.line ? `:${a.line}` : ""}
								{a.col ? `:${a.col}` : ""}
							</code>
						)}
						<p>{a.message}</p>
					</div>
				</div>
			))}
		</div>
	);
}

function JobPreviews({ job, active }: { job: Job; active: boolean }) {
	const qc = useQueryClient();
	const [port, setPort] = useState("4173");
	const [createdURL, setCreatedURL] = useState("");
	const key = ["previews", job.id];
	const { data, error } = useQuery({
		queryKey: key,
		queryFn: async () =>
			unwrap(await client.GET("/jobs/{id}/previews", { params: { path: { id: job.id } } })),
		refetchInterval: active ? 3000 : false,
	});
	const create = useMutation({
		mutationFn: async (portN: number) =>
			unwrap(
				await client.POST("/jobs/{id}/previews", {
					params: { path: { id: job.id } },
					body: { port: portN },
				}),
			),
		onSuccess: (res) => {
			setCreatedURL(res.url);
			qc.invalidateQueries({ queryKey: key });
		},
	});
	const revoke = useMutation({
		mutationFn: async (previewID: string) =>
			unwrap(await client.DELETE("/previews/{id}", { params: { path: { id: previewID } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: key }),
	});
	const visible = (data?.previews ?? []).filter((p) => p.state !== "revoked");
	const portN = Number(port);
	const jobActive =
		job.status === "waiting" ||
		job.status === "waiting_approval" ||
		job.status === "queued" ||
		job.status === "in_progress";
	const canCreate = jobActive && Number.isInteger(portN) && portN >= 1 && portN <= 65535;
	return (
		<div className="recorder-subbox" data-testid="job-previews">
			<div className="recorder-subhead">
				<h3>Live previews</h3>
				{jobActive && (
					<div className="acts">
						<input
							value={port}
							onChange={(e) => setPort(e.target.value)}
							inputMode="numeric"
							aria-label="Preview port"
							className="port-input"
						/>
						<button
							type="button"
							className="btn stage-btn"
							disabled={!canCreate || create.isPending}
							onClick={() => create.mutate(portN)}
						>
							<Link2 size={12} aria-hidden="true" /> Expose port
						</button>
					</div>
				)}
			</div>
			{createdURL && (
				<div className="preview-created">
					<code>{createdURL}</code>
					<a className="btn ghost-stage tiny" href={createdURL} target="_blank" rel="noreferrer">
						<ExternalLink size={12} aria-hidden="true" /> Open
					</a>
					<CopyButton text={createdURL} />
				</div>
			)}
			{(create.error || revoke.error || error) && (
				<p className="form-err">{(create.error ?? revoke.error ?? error)?.message}</p>
			)}
			{visible.length === 0 ? (
				<p className="recorder-empty">No live previews for this job.</p>
			) : (
				visible.map((p) => (
					<div key={p.id} className="preview-row">
						<span
							className={cn(
								"rpill",
								p.state === "live" ? "ok" : p.state === "pending" ? "warn" : "",
							)}
						>
							{p.state}
						</span>
						<code>port {p.port}</code>
						<small>created {relTime(p.created_at)}</small>
						{p.state !== "revoked" && p.state !== "ended" && (
							<button
								type="button"
								className="btn ghost-stage tiny"
								onClick={() => revoke.mutate(p.id)}
							>
								Revoke
							</button>
						)}
					</div>
				))
			)}
		</div>
	);
}

function RunArtifacts({ runId }: { runId: string }) {
	const { data } = useQuery({
		queryKey: ["artifacts", runId],
		queryFn: async () =>
			unwrap(await client.GET("/artifacts", { params: { query: { run_id: runId } } })),
	});
	const list = data?.artifacts ?? [];
	return (
		<div className="recorder-subbox">
			<div className="recorder-subhead">
				<h3>Artifacts ({list.length})</h3>
			</div>
			{list.length === 0 ? (
				<p className="recorder-empty">No artifacts uploaded for this run.</p>
			) : (
				list.map((a) => (
					<div key={a.id} className="preview-row">
						<code className="truncate">{a.name}</code>
						<small>{bytes(a.size_bytes)}</small>
						<a
							href={`/api/v1/artifacts/${a.id}/download`}
							download
							className="btn ghost-stage tiny"
						>
							<Download size={12} aria-hidden="true" /> Download
						</a>
					</div>
				))
			)}
		</div>
	);
}

function StepSummary({ stepId }: { stepId: string }) {
	const { data } = useQuery({
		queryKey: ["step-summary", stepId],
		queryFn: async () =>
			unwrap(await client.GET("/steps/{stepID}/summary", { params: { path: { stepID: stepId } } })),
	});
	if (!data?.text) return <p className="recorder-empty">Summary is empty.</p>;
	return (
		<div
			className="prose-kern stage-prose"
			dangerouslySetInnerHTML={{
				__html: DOMPurify.sanitize(marked.parse(data.text, { async: false }), {
					USE_PROFILES: { html: true },
				}),
			}}
		/>
	);
}

function ApprovalGate({
	deployments,
	jobs,
	onDone,
}: {
	deployments: Deployment[];
	jobs: Job[];
	onDone: () => void;
}) {
	const { user } = useAuth();
	const pending = deployments.filter((d) =>
		jobs.some((j) => j.id === d.job_id && j.status === "waiting_approval"),
	);
	if (pending.length === 0) return null;
	return (
		<section className="sheet approval-sheet">
			<div className="sheethead">
				<h2>Deployment approval ({pending.length})</h2>
			</div>
			{pending.map((d) => (
				<ApprovalRow
					key={d.id}
					d={d}
					email={user?.email ?? ""}
					role={user?.role ?? ""}
					onDone={onDone}
				/>
			))}
		</section>
	);
}

function ApprovalRow({
	d,
	email,
	role,
	onDone,
}: {
	d: Deployment;
	email: string;
	role: string;
	onDone: () => void;
}) {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const approvals = d.approvals ?? [];
	const mine = approvals.some((a) => a.email === email);
	const list = d.reviewer_emails ?? [];
	const allowed = role === "owner" || role === "admin" || list.length === 0 || list.includes(email);
	const act = useMutation({
		mutationFn: async (op: "approve" | "reject") => {
			if (op === "approve") {
				return unwrap(
					await client.POST("/jobs/{id}/approve", {
						params: { path: { id: d.job_id } },
					}),
				);
			}
			return unwrap(
				await client.POST("/jobs/{id}/reject", {
					params: { path: { id: d.job_id } },
				}),
			);
		},
		onSuccess: () => {
			onDone();
			qc.invalidateQueries({ queryKey: ["deployments"] });
		},
	});
	return (
		<div className="approval-row">
			<code>{d.environment_name}</code>
			<span>{d.job_name}</span>
			<small>
				{approvals.length}/{d.required_approvals}
				{approvals.length > 0 ? ` / ${approvals.map((a) => a.email).join(", ")}` : ""}
			</small>
			<div className="acts">
				{allowed ? (
					<>
						<Button
							size="sm"
							variant="primary"
							disabled={act.isPending || mine || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Approve deployment"}
							onClick={() => act.mutate("approve")}
						>
							{mine ? "Approved" : "Approve"}
						</Button>
						<Button
							size="sm"
							variant="danger"
							disabled={act.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Reject deployment"}
							onClick={() => act.mutate("reject")}
						>
							Reject
						</Button>
					</>
				) : (
					<small>reviewers only</small>
				)}
			</div>
			{act.error && <p className="form-err">{act.error.message}</p>}
		</div>
	);
}
