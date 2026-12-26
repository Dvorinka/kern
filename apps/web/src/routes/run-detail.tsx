import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { marked } from "marked";
import DOMPurify from "dompurify";
import { AlertTriangle, ArrowLeft, Check } from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { client, unwrap } from "../lib/client";
import {
	fmtSecs,
	jobElapsedSeconds,
	jobFanState,
	nodeState,
	runFanState,
} from "../lib/fan-adapter";
import type { Annotation, Deployment, Job, Step } from "../lib/types";
import { useRunDetail } from "../lib/use-run-details";
import { useAuth } from "../lib/auth";
import { LogView } from "../components/log-view";
import { RunCompare } from "../components/run-compare";
import { JobGraph, jobNote } from "../components/fan/graph";
import { RunGantt } from "../components/gantt";
import { StateNode } from "../components/fan/marks";
import { CopyButton } from "../components/fan/dialog";
import { TestsPanel } from "../components/tests-panel";
import { Button, EmptyState, Spinner, cn } from "../components/ui";
import { listSearch } from "../lib/run-links";
import { bytes, duration, refName, relTime, shortSha } from "../lib/format";

type ConsoleTab = "logs" | "summary" | "annotations" | "tests" | "artifacts" | "details";

export function RunDetailPage({ id }: { id: string }) {
	const { canAdmin, canWrite } = useAuth();
	const qc = useQueryClient();
	const nav = useNavigate();
	const [params, setParams] = useSearchParams();
	const logRef = useRef<HTMLHeadingElement>(null);
	const [consoleTab, setConsoleTab] = useState<ConsoleTab>("logs");
	const [view, setView] = useState<"order" | "timing">("order");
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

	const { data, isLoading, error } = useRunDetail(id);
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
			if (!inPlace && res.run?.id && res.run.id !== id)
				nav({ pathname: `/runs/${res.run.id}`, search: listSearch(params) });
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

	const pick = (job: Job, stepNum: number | null = null) => {
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				n.set("job", job.job_key);
				if (stepNum != null) n.set("step", String(stepNum));
				else n.delete("step");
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
		pick(failedJob, failedStep?.number);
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
				pick(prev);
			} else if (e.key === "]") {
				const next = jobs[(idx + 1) % jobs.length]!;
				pick(next);
			} else if (e.key === "e") {
				jumpToError();
			} else if (e.key === "/") {
				const filterInput = document.querySelector<HTMLInputElement>(
					'.job input[aria-label="Filter log lines"]',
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

	if (isLoading) return <Spinner />;
	if (!data)
		return (
			<div className="pg">
				<EmptyState
					title="Run not found"
					hint={error?.message}
					action={
						<Link className="btn up" to="/runs">
							All runs
						</Link>
					}
				/>
			</div>
		);
	const { run } = data;
	const state = runFanState(run, jobs);
	const title = run.commit_message?.split("\n")[0] || `${run.workflow_name} #${run.run_number}`;
	const runnerNames = new Map((runnersData?.runners ?? []).map((r) => [r.id, r.name]));
	const failedJob = jobs.find((j) => j.conclusion === "failure");
	const siblings = (siblingsData?.runs ?? []).filter((r) => r.sha && r.sha === run.sha);
	const totalDur = duration(run.started_at ?? run.created_at, run.completed_at);

	const headline =
		state === "failed"
			? `Failed after ${totalDur}`
			: state === "live"
				? `Running for ${totalDur}`
				: state === "queued"
					? `Waiting for ${totalDur}`
					: state === "approval"
						? "Waiting for approval"
						: state === "cancelled"
							? `Cancelled after ${totalDur}`
							: `Passed in ${totalDur}`;

	const usedRunner =
		selectedJob && selectedJob.runner_id
			? runnersData?.runners.find((r) => r.id === selectedJob.runner_id)
			: runnersData?.runners.find((r) => r.name === selectedJob?.runner_name);
	const canRerunJob =
		Boolean(selectedJob) &&
		!live &&
		(selectedJob!.status === "completed" || selectedJob!.status === "cancelled");
	const allAnnotations = selectedStep?.annotations ?? [];

	const jobState = selectedJob && jobFanState(selectedJob);
	const jobFailedStep = selectedJob?.steps?.find((s) => s.conclusion === "failure");
	const why = jobFailedStep?.diagnosis;

	return (
		<div className="pg run">
			<Link className="back" to={{ pathname: "/runs", search: listSearch(params) }}>
				<ArrowLeft size={17} strokeWidth={2.4} aria-hidden="true" /> All runs
			</Link>
			<header className="ph">
				<div>
					<h1>{title}</h1>
					<p>
						<b className={state}>{headline}</b> on {refName(run.ref)}, started{" "}
						{relTime(run.created_at)} by {run.actor}
					</p>
					<ul className="facts run-facts">
						<li>
							<Link to={`/projects/${run.project_slug}`}>
								{run.project_name || run.project_slug}
							</Link>
						</li>
						<li>
							{run.workflow_name} #{run.run_number}
						</li>
						<li>
							<code>{shortSha(run.sha)}</code>
						</li>
						<li>{run.event.replaceAll("_", " ")}</li>
						{settings?.public_ci === "on" && (
							<li>
								<Link to={`/ci/${run.id}`}>Public page</Link>
							</li>
						)}
					</ul>
				</div>
				<div className="pha">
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
							title={!canWrite ? WRITE_ONLY_TITLE : undefined}
						>
							Cancel run
						</button>
					)}
					{failedJob && (
						<button
							type="button"
							className="btn solid"
							onClick={() => rerun.mutate({ failed: true })}
							disabled={rerun.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : undefined}
						>
							Re-run failed jobs
						</button>
					)}
					<button
						type="button"
						className={failedJob || live ? "btn" : "btn solid"}
						onClick={() => rerun.mutate(undefined)}
						disabled={rerun.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : undefined}
					>
						Re-run all jobs
					</button>
				</div>
			</header>

			{(rerun.error || cancel.error || approve.error) && (
				<p className="form-err">{(rerun.error ?? cancel.error ?? approve.error)?.message}</p>
			)}

			<ApprovalGate
				deployments={data.deployments ?? []}
				jobs={jobs}
				onDone={() => qc.invalidateQueries({ queryKey: ["run", id] })}
			/>

			<div className="run-bar">
				{siblings.length > 1 && (
					<nav className="chips" aria-label="Workflows in this push">
						{siblings.map((r) => (
							<Link
								key={r.id}
								to={{ pathname: `/runs/${r.id}`, search: listSearch(params) }}
								className={r.id === run.id ? "chip on" : "chip"}
								aria-current={r.id === run.id ? "page" : undefined}
							>
								<StateNode state={runFanState(r)} size={20} />
								{r.workflow_name} #{r.run_number}
							</Link>
						))}
					</nav>
				)}
				{jobs.length > 0 && (
					<div className="seg" role="group" aria-label="Show jobs by">
						<button type="button" aria-pressed={view === "order"} onClick={() => setView("order")}>
							Order
						</button>
						<button
							type="button"
							aria-pressed={view === "timing"}
							onClick={() => setView("timing")}
							title="When each job ran, and which ones the run waited for"
						>
							Timing
						</button>
					</div>
				)}
			</div>

			<RunCompare baseline={data.baseline} run={run} jobs={jobs} />

			{selectedJob && jobState && (
				<>
					{view === "order" ? (
						<section aria-label="Jobs">
							<JobGraph
								jobs={jobs}
								selected={selectedJob.id}
								hub={<code>{shortSha(run.sha).slice(0, 7)}</code>}
								onPick={(j) => {
									pick(j);
									setConsoleTab("logs");
								}}
							/>
						</section>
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
									pick(j);
									setConsoleTab("logs");
								}
							}}
						/>
					)}

					<section className="job panel" aria-label={`Job ${selectedJob.name}`}>
						<div className="job-side">
							<h2 ref={logRef} tabIndex={-1}>
								<StateNode state={nodeState(jobState)} decorative />
								{jobState === "failed" ? `${selectedJob.name} failed` : selectedJob.name}
							</h2>
							{jobState === "failed" && (
								<section className="job-why" aria-label="Why it failed">
									<code>
										{why?.summary || selectedJob.error || "The job exited with an error."}
									</code>
									{why?.suggestion && <p>{why.suggestion}</p>}
									{why?.remediation && jobFailedStep && (
										<RemediationBar job={selectedJob} step={jobFailedStep} />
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
								</section>
							)}
							<p className="job-facts">
								{selectedJob.started_at ? (
									<>
										{fmtSecs(jobElapsedSeconds(selectedJob))} on{" "}
										{usedRunner ? (
											<Link to={`/runners?runner=${usedRunner.id}`}>{usedRunner.name}</Link>
										) : (
											selectedJob.runner_name || "a removed machine"
										)}
										, waited {duration(selectedJob.queued_at, selectedJob.started_at)}
									</>
								) : (
									selectedJob.queue_reason || jobNote(selectedJob, jobState)
								)}
							</p>
							{steps.length > 0 && (
								<ol className="steps" aria-label="Job steps">
									{steps.map((s) => (
										<li
											key={s.id}
											className={
												s.conclusion === "failure"
													? "failed"
													: s.status === "running"
														? "live"
														: s.status === "completed"
															? "done"
															: ""
											}
										>
											<button
												type="button"
												aria-pressed={selectedStep?.id === s.id}
												title={s.name}
												onClick={() => {
													pick(selectedJob, s.number);
													setConsoleTab("logs");
												}}
											>
												<span>{s.name}</span>
												<small>{s.started_at ? duration(s.started_at, s.completed_at) : ""}</small>
											</button>
										</li>
									))}
								</ol>
							)}
							<div className="acts">
								{canRerunJob && (
									<button
										type="button"
										className="btn sm"
										disabled={rerun.isPending || !canWrite}
										title={!canWrite ? WRITE_ONLY_TITLE : undefined}
										onClick={() => rerun.mutate({ jobs: [selectedJob.key] })}
									>
										Re-run only this job
									</button>
								)}
								{jobState === "failed" && (
									<button type="button" className="btn sm" onClick={() => void copyDiagnosis()}>
										{diagCopied && <Check size={14} aria-hidden="true" />}
										<span aria-live="polite">{diagCopied ? "Copied" : "Copy diagnosis"}</span>
									</button>
								)}
							</div>
						</div>

						<div className="job-main">
							<div className="chips" role="tablist" aria-label="Job output">
								{(
									[
										["logs", "Log"],
										["summary", "Summary"],
										[
											"annotations",
											allAnnotations.length > 0 ? `Notes (${allAnnotations.length})` : "Notes",
										],
										["tests", "Tests"],
										["artifacts", "Artifacts and previews"],
										["details", "Details"],
									] as const
								).map(([key, label]) => (
									<button
										key={key}
										type="button"
										role="tab"
										className="chip"
										aria-selected={consoleTab === key}
										onClick={() => setConsoleTab(key)}
									>
										{label}
									</button>
								))}
							</div>

							{consoleTab === "logs" && (
								<>
									{(selectedJob.config_warnings?.length ?? 0) > 0 && (
										<p className="job-warn">
											<AlertTriangle size={17} aria-hidden="true" />
											<span>{selectedJob.config_warnings!.join(". ")}</span>
										</p>
									)}
									{selectedStep ? (
										<LogView
											key={selectedStep.id}
											stepId={selectedStep.id}
											active={live && selectedStep.status === "running"}
											header={selectedStep.name}
											focusErrorSeq={focusErrorSeq}
										/>
									) : (
										<p className="job-none">
											{selectedJob.status === "waiting_approval"
												? `Deploying to ${selectedJob.environment || "this environment"} needs an approval.`
												: selectedJob.queue_reason ||
													(jobState === "skipped"
														? "This job was skipped, so it has no output."
														: "Output appears once a machine starts this job.")}
										</p>
									)}
									{selectedStep && (
										<p className="shortcuts">
											<kbd>[</kbd> <kbd>]</kbd> switch job <kbd>e</kbd> go to the error <kbd>/</kbd>{" "}
											filter the log
										</p>
									)}
								</>
							)}
							{consoleTab === "summary" &&
								(selectedStep?.has_summary ? (
									<StepSummary stepId={selectedStep.id} />
								) : (
									<p className="job-none">
										This step wrote no summary. Steps add one through{" "}
										<code>GITHUB_STEP_SUMMARY</code>.
									</p>
								))}
							{consoleTab === "annotations" &&
								(allAnnotations.length > 0 ? (
									<AnnotationList annotations={allAnnotations} />
								) : (
									<p className="job-none">This step left no notes.</p>
								))}
							{consoleTab === "tests" && <TestsPanel runId={run.id} />}
							{consoleTab === "artifacts" && (
								<>
									<RunArtifacts runId={run.id} />
									<JobPreviews key={selectedJob.id} job={selectedJob} active={live} />
								</>
							)}
							{consoleTab === "details" && (
								<dl className="defs">
									<Def k="Runs on">{selectedJob.runs_on.join(", ") || "Any machine"}</Def>
									<Def k="Image">{selectedJob.image || "None, on the host"}</Def>
									<Def k="Environment">{selectedJob.environment || "None"}</Def>
									<Def k="Attempt">{selectedJob.attempt}</Def>
									{selectedJob.metrics?.cpu_pct_peak != null && (
										<Def k="Most CPU used">{Math.round(selectedJob.metrics.cpu_pct_peak)}%</Def>
									)}
									{selectedJob.metrics?.mem_bytes_peak != null && (
										<Def k="Most memory used">{bytes(selectedJob.metrics.mem_bytes_peak)}</Def>
									)}
									{selectedJob.metrics?.disk_bytes_peak != null && (
										<Def k="Most disk used">{bytes(selectedJob.metrics.disk_bytes_peak)}</Def>
									)}
									{selectedJob.outputs && Object.keys(selectedJob.outputs).length > 0 && (
										<Def k="Outputs" wide>
											<pre>{JSON.stringify(selectedJob.outputs, null, 2)}</pre>
										</Def>
									)}
									<Def k="Diagnosis bundle" wide>
										{bundleText ? (
											<CopyButton text={bundleText} label="Copy JSON" />
										) : (
											<button type="button" className="btn sm" onClick={() => void loadDiagnose()}>
												Load bundle
											</button>
										)}
									</Def>
								</dl>
							)}
						</div>
					</section>
				</>
			)}
		</div>
	);
}

function Def({ k, wide, children }: { k: string; wide?: boolean; children: ReactNode }) {
	return (
		<div className={wide ? "wide" : undefined}>
			<dt>{k}</dt>
			<dd>{children}</dd>
		</div>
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
						Approve and retry
					</Button>
					<Button
						size="sm"
						variant="ghost"
						disabled={dismiss.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Dismiss remediation"}
						onClick={() => dismiss.mutate()}
					>
						Dismiss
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
	return (
		<div className="ann-list">
			{annotations.map((a, i) => (
				<div key={i} className="ann-row">
					<span
						className={a.level === "error" ? "tag err" : a.level === "warning" ? "tag warn" : "tag"}
					>
						{a.level}
					</span>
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
		<div className="sub" data-testid="job-previews">
			<div className="sub-head">
				<h3>Live previews</h3>
				{jobActive && (
					<div className="acts">
						<input
							value={port}
							onChange={(e) => setPort(e.target.value)}
							inputMode="numeric"
							aria-label="Preview port"
							className="fld port"
						/>
						<button
							type="button"
							className="btn"
							disabled={!canCreate || create.isPending}
							onClick={() => create.mutate(portN)}
						>
							Expose port
						</button>
					</div>
				)}
			</div>
			{createdURL && (
				<div className="copyline">
					<code>{createdURL}</code>
					<a className="btn sm" href={createdURL} target="_blank" rel="noreferrer">
						Open
					</a>
					<CopyButton text={createdURL} />
				</div>
			)}
			{(create.error || revoke.error || error) && (
				<p className="form-err">{(create.error ?? revoke.error ?? error)?.message}</p>
			)}
			{visible.length === 0 ? (
				<p className="job-none">No live previews for this job.</p>
			) : (
				visible.map((p) => (
					<div key={p.id} className="sub-row">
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
							<button type="button" className="btn sm" onClick={() => revoke.mutate(p.id)}>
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
		<div className="sub">
			<div className="sub-head">
				<h3>Artifacts ({list.length})</h3>
			</div>
			{list.length === 0 ? (
				<p className="job-none">No artifacts uploaded for this run.</p>
			) : (
				list.map((a) => (
					<div key={a.id} className="sub-row">
						<code className="truncate">{a.name}</code>
						<small>{bytes(a.size_bytes)}</small>
						<a href={`/api/v1/artifacts/${a.id}/download`} download className="btn sm">
							Download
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
	if (!data?.text) return <p className="job-none">Summary is empty.</p>;
	return (
		<div
			className="prose-kern"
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
		<section className="gate" aria-label="Waiting for approval">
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
			<StateNode state="approval" size={44} decorative />
			<div>
				<h2>
					{d.job_name} wants to deploy to {d.environment_name}
				</h2>
				<p>
					{approvals.length} of {d.required_approvals} approvals
					{approvals.length > 0 ? `, from ${approvals.map((a) => a.email).join(", ")}` : ""}
				</p>
			</div>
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
					<small>Only its reviewers can approve this.</small>
				)}
			</div>
			{act.error && <p className="form-err">{act.error.message}</p>}
		</div>
	);
}
