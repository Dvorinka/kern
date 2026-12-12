import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useEffect, useState } from "react";
import { marked } from "marked";
import DOMPurify from "dompurify";
import { AlertTriangle, Copy, Download, ExternalLink, Link2, RotateCcw, Wrench, X } from "lucide-react";
import { api } from "../lib/api";
import type { Annotation, Artifact, Deployment, Job, Preview, RunDetail, Runner, Step } from "../lib/types";
import { Button, Spinner, cn } from "../components/ui";

import { useAuth } from "../lib/auth";
import { LogView } from "../components/log-view";
import { RunGantt } from "../components/gantt";
import { jobTint } from "../components/fingerprint";
import { bytes, catColor, duration, projectColor, refName, relTime, shortSha } from "../lib/format";

export function RunDetailPage() {
	const { id } = useParams<{ id: string }>();
		const qc = useQueryClient();
	const nav = useNavigate();
	const { data, isLoading } = useQuery({
		queryKey: ["run", id],
		queryFn: () => api.get<RunDetail>(`/runs/${id}`),
		refetchInterval: (q) => {
			const s = q.state.data?.run.status;
			return s === "completed" || s === "cancelled" ? false : 2000;
		},
	});
	const { data: runners } = useQuery({
		queryKey: ["runners"],
		queryFn: () => api.get<{ runners: Runner[] }>("/runners"),
	});
	const { data: settings } = useQuery({
		queryKey: ["settings"],
		queryFn: () => api.get<{ public_ci: string }>("/settings"),
		staleTime: 60_000,
	});
	const cancel = useMutation({
		mutationFn: () => api.post(`/runs/${id}/cancel`),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["run", id] }),
	});
	const rerun = useMutation({
		mutationFn: (body?: { failed?: boolean; jobs?: string[] }) =>
			api.post<{ run: { id: string } }>(`/runs/${id}/rerun`, body),
		onSuccess: (res, body) => {
			qc.invalidateQueries({ queryKey: ["run", id] });
			qc.invalidateQueries({ queryKey: ["runs"] });
			// A fresh run navigates to it; an in-place failed/targeted rerun
			// stays on this run.
			const inPlace = Boolean(body?.failed || (body?.jobs && body.jobs.length > 0));
			if (!inPlace && res.run?.id && res.run.id !== id) nav(`/runs/${res.run.id}`);
		},
	});
	const approve = useMutation({
		mutationFn: () => api.post(`/runs/${id}/approve`),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["run", id] }),
	});

	const [jobId, setJobId] = useState<string | null>(null);
	const [stepN, setStepN] = useState<number | null>(null);
	const [bundleCopied, setBundleCopied] = useState(false);
	// ?job=<key|id>&step=<n> deep links — trace lanes and queue rows land on
	// a specific job's log; picking a job/step writes the URL back so the
	// selection is shareable and survives reload.
	const [params, setParams] = useSearchParams();
	const wantJob = params.get("job");
	const wantStep = params.get("step");
	useEffect(() => {
		if (!data) return;
		if (wantJob) {
			const j = data.jobs.find(
				(j) => j.job_key === wantJob || j.id === wantJob || j.name === wantJob,
			);
			if (j) setJobId(j.id);
		}
		if (wantStep) setStepN(Number(wantStep) || null);
	}, [wantJob, wantStep, data]);
	const syncParams = (jid: string | null, n: number | null) =>
		setParams(
			(prev) => {
				const p = new URLSearchParams(prev);
				if (jid) p.set("job", jid); else p.delete("job");
				if (n != null) p.set("step", String(n)); else p.delete("step");
				return p;
			},
			{ replace: true },
		);
	const pickJob = (jid: string) => {
		setJobId(jid);
		setStepN(null);
		syncParams(jid, null);
	};
	const pickStep = (n: number | null) => {
		setStepN(n);
		const js = data?.jobs ?? [];
		const j =
			js.find((j) => j.id === jobId) ??
			js.find((j) => j.status === "in_progress") ??
			js.find((j) => j.conclusion === "failure") ??
			js[0];
		syncParams(j?.id ?? null, n);
	};

	const runnerNames = new Map((runners?.runners ?? []).map((r) => [r.id, r.name]));

	// duration() resolves "now" itself — a 1s tick while live turns the
	// header clock into a real elapsed timer.
	const live =
		data?.run.status === "in_progress" ||
		data?.run.status === "queued" ||
		data?.run.status === "awaiting_approval";
	const [tick, setTick] = useState(0);
	useEffect(() => {
		if (!live) return;
		const t = setInterval(() => setTick((n) => n + 1), 1000);
		return () => clearInterval(t);
	}, [live]);
	void tick;
	const copyBundle = async () => {
		const d = await api.get(`/runs/${id}/diagnose`);
		await navigator.clipboard.writeText(JSON.stringify(d, null, 2));
		setBundleCopied(true);
		setTimeout(() => setBundleCopied(false), 2000);
	};

	if (isLoading || !data) return <Spinner />;
	const { run, jobs } = data;
	const title = run.commit_message?.split("\n")[0] || `${run.workflow_name} #${run.run_number}`;
	const job =
		jobs.find((j) => j.id === jobId) ??
		jobs.find((j) => j.status === "in_progress") ??
		jobs.find((j) => j.conclusion === "failure") ??
		jobs[0];

	return (
		<div className="page">
			<Link to="/runs" className="back">
				← All runs
			</Link>
			<div className="rtag">
				<b>
					<span style={{ color: jobTint(run.workflow_name) }}>{run.workflow_name}</span> #
					{run.run_number}
				</b>
				<span>{refName(run.ref)}</span>
				<code>{shortSha(run.sha)}</code>
				<span>
					<span style={{ color: catColor(run.event) }}>{run.event}</span> by {run.actor}
				</span>
				<Link
					to={`/projects/${run.project_slug}`}
					className="lnk"
					style={{ color: projectColor(run.project_slug) }}
				>
					{run.project_name || run.project_slug}
				</Link>
				<Link to={`/runs?project=${run.project_slug}`} className="lnk">
					project runs
				</Link>
				{settings?.public_ci === "on" && (
					<Link to={`/ci/${run.id}`} className="lnk" title="Open the public run page">
						public
					</Link>
				)}
			</div>
			<h2 className="rhead-h">{title}</h2>
			<div
				className={`clock ${live ? "live" : run.conclusion === "failure" || run.status === "cancelled" ? "fail" : ""}`}
			>
				<b>{duration(run.started_at ?? run.created_at, run.completed_at)}</b>
				<span className="cst">
					<i className={`sq ${live ? "live" : run.conclusion === "failure" || run.status === "cancelled" ? "bad" : "ok"}`} />
					{live
						? "running"
						: run.conclusion === "failure"
							? "failed"
							: run.status === "cancelled"
								? "cancelled"
								: "passed"}
					<span className="acts">
						{run.status === "awaiting_approval" && (
							<button className="pill solid" onClick={() => approve.mutate()} disabled={approve.isPending}>
								Approve
							</button>
						)}
						{live && (
							<button className="pill" onClick={() => cancel.mutate()} disabled={cancel.isPending}>
								Cancel
							</button>
						)}
						{jobs.some((j) => j.conclusion === "failure") && (
							<button className="pill" onClick={() => rerun.mutate({ failed: true })} disabled={rerun.isPending}>
								Re-run failed
							</button>
						)}
						<button className="pill solid" onClick={() => rerun.mutate()} disabled={rerun.isPending}>
							Re-run
						</button>
						<button
							className="pill"
							title="Copy the run, failed-step log tails, and runner context as JSON for an AI diagnosis"
							onClick={() => void copyBundle()}
						>
							{bundleCopied ? "Copied" : "Copy diagnosis"}
						</button>
					</span>
				</span>
			</div>
			{(rerun.error || cancel.error) && (
				<div className="text-xs text-[var(--err)]">
					{(rerun.error ?? cancel.error)?.message}
				</div>
			)}
			<dl className="rkv">
				<div>
					<dt>Trigger</dt>
					<dd style={{ color: catColor(run.event) }}>{run.event}</dd>
				</div>
				<div>
					<dt>Branch</dt>
					<dd>{refName(run.ref)}</dd>
				</div>
				<div>
					<dt>Runner</dt>
					<dd>
						{[
							...new Set(
								jobs
									.map((j) => (j.runner_id && runnerNames.get(j.runner_id)) || j.runner_name)
									.filter(Boolean),
							),
						].join(", ") || "—"}
					</dd>
				</div>
				<div>
					<dt>Image</dt>
					<dd>{jobs.find((j) => j.image)?.image ?? "—"}</dd>
				</div>
				<div>
					<dt>Started</dt>
					<dd>{relTime(run.started_at ?? run.created_at)}</dd>
				</div>
				<div>
					<dt>Jobs</dt>
					<dd>{jobs.length}</dd>
				</div>
			</dl>
			<ApprovalGate
				deployments={data.deployments ?? []}
				jobs={jobs}
				onDone={() => qc.invalidateQueries({ queryKey: ["run", id] })}
			/>
			<RunGantt
				run={run}
				jobs={jobs}
				runners={runnerNames}
				onPickJob={pickJob}
			/>
			{job && (
				<StepsPanel
					jobs={jobs}
					job={job}
					runners={runnerNames}
					onPickJob={pickJob}
					stepN={stepN}
					onPickStep={pickStep}
					onRerunJob={(key) => rerun.mutate({ jobs: [key] })}
					rerunning={rerun.isPending}
					live={live}
				/>
			)}
			{job && <JobPreviews key={job.id} job={job} active={live} />}
			<RunArtifacts runId={run.id} />
		</div>
	);
}

function StepsPanel({
	jobs,
	job,
	runners,
	onPickJob,
	stepN,
	onPickStep,
	onRerunJob,
	rerunning,
	live,
}: {
	jobs: Job[];
	job: Job;
	runners: Map<string, string>;
	onPickJob: (id: string) => void;
	stepN: number | null;
	onPickStep: (n: number | null) => void;
	onRerunJob: (key: string) => void;
	rerunning: boolean;
	live: boolean;
}) {
	const steps = job.steps ?? [];
	const sel =
		steps.find((s) => s.number === stepN) ??
		steps.find((s) => s.status === "running") ??
		steps.find((s) => s.conclusion === "failure") ??
		steps[steps.length - 1];
	const runnerLabel = (job.runner_id && runners.get(job.runner_id)) || job.runner_name;
	const canRerunJob = !live && (job.status === "completed" || job.status === "cancelled");
	return (
		<div className="tsec gap">
			<div className="sec2">
				<h3>Log</h3>
				<span>
					<span style={{ color: jobTint(job.job_key || job.name) }}>{job.name}</span>
					{jobs.length > 1 &&
						` · job ${jobs.findIndex((j) => j.id === job.id) + 1} of ${jobs.length}`}
					{runnerLabel && ` · on ${runnerLabel}${job.runner_version ? ` (${job.runner_version})` : ""}`}
					{job.environment && (
						<>
							{" · "}
							<span style={{ color: catColor(job.environment) }}>{job.environment}</span>
						</>
					)}
					{job.classification && (
						<>
							{" · "}
							<span style={{ color: catColor(job.classification) }}>{job.classification}</span>
						</>
					)}
					{job.metrics?.cpu_pct_peak != null &&
						` · cpu ${Math.round(job.metrics.cpu_pct_peak)}%`}
					{job.metrics?.mem_bytes_peak != null &&
						` · mem ${bytes(job.metrics.mem_bytes_peak)}`}
					{job.metrics?.disk_bytes_peak != null &&
						` · disk ${bytes(job.metrics.disk_bytes_peak)}`}
				</span>
				{jobs.length > 1 && (
					<span className="jpick">
						{jobs.map((j) => (
							<button
								key={j.id}
								onClick={() => {
									onPickJob(j.id);
									onPickStep(null);
								}}
								className={j.id === job.id ? "on" : ""}
							>
								<i style={{ background: jobTint(j.job_key || j.name) }} />
								{j.name}
							</button>
						))}
					</span>
				)}
				<span className="r flex items-center gap-2.5">
					<span>
						{sel ? `step ${sel.number} of ${steps.length}` : `${steps.length} steps`}
						{job.started_at && ` · ${duration(job.started_at, job.completed_at)}`}
						{job.started_at && job.queued_at &&
							` · queued ${duration(job.queued_at, job.started_at)}`}
					</span>
					{canRerunJob && (
						<button
							className="pill"
							style={{ height: 26, padding: "0 10px", fontSize: 11 }}
							disabled={rerunning}
							title={`Re-run only ${job.name} (and downstream dependents)`}
							onClick={() => onRerunJob(job.key)}
						>
							<RotateCcw size={11} /> Re-run job
						</button>
					)}
				</span>
			</div>
			{(job.config_warnings?.length ?? 0) > 0 && (
				<div className="mb-3 flex flex-wrap items-start gap-2 rounded-xl border border-[var(--warn)]/40 bg-[var(--warn)]/10 px-3.5 py-2 text-[11.5px] text-[var(--warn)]">
					<AlertTriangle size={13} className="mt-0.5 shrink-0" />
					<div className="min-w-0 flex-1 space-y-0.5">
						{job.config_warnings!.map((w, i) => (
							<div key={i}>{w}</div>
						))}
					</div>
				</div>
			)}
			<div className="lg">
				<div className="steps">
					{steps.length === 0 && (
						<div className="px-4 py-3 text-[11px] text-[var(--faint)]">
							{job.queue_reason
								? `Queued: ${job.queue_reason} (runs-on: ${job.runs_on.join(", ")}).`
								: job.status === "waiting_approval"
									? "Waiting for deployment approval."
									: "No steps yet."}
						</div>
					)}
					{job.queue_reason && steps.length > 0 && (
						<div className="px-4 py-2 text-[11px] text-[var(--warn)]">
							Re-queued: {job.queue_reason} (runs-on: {job.runs_on.join(", ")}).
						</div>
					)}
					{steps.map((s) => (
						<StepButton
							key={s.id}
							step={s}
							sel={sel?.id === s.id}
							onClick={() => onPickStep(s.number)}
						/>
					))}
				</div>
				{sel ? (
					<StepLog key={sel.id} job={job} step={sel} live={live && sel.status === "running"} />
				) : (
					<div className="logwait">
						{job.status === "waiting_approval"
							? `Deployment to ${job.environment || "this environment"} is waiting for approval.`
							: "Waiting for the first step."}
					</div>
				)}
			</div>
		</div>
	);
}

function StepButton({ step, sel, onClick }: { step: Step; sel: boolean; onClick: () => void }) {
	const cls =
		step.conclusion === "failure"
			? "err"
			: step.status === "running"
				? "r"
				: step.status === "completed"
					? "done"
					: step.status === "skipped" || step.status === "cancelled"
						? "skip"
						: "q";
	return (
		<button className={cn("st", cls, sel && "sel")} onClick={onClick}>
			<span className="g">
				{cls === "done" && (
					<svg viewBox="0 0 10 10" fill="none" stroke="currentColor" strokeWidth="1.8">
						<path d="M1.5 5.5l2.4 2.4 4.6-5" />
					</svg>
				)}
				{cls === "err" && (
					<svg viewBox="0 0 10 10" fill="none" stroke="currentColor" strokeWidth="1.8">
						<path d="M2 2l6 6M8 2l-6 6" />
					</svg>
				)}
			</span>
			<span className="min-w-0 flex-1 truncate">{step.name}</span>
			{(() => {
				const anns = step.annotations ?? [];
				const bad = anns.filter((a) => a.level === "error" || a.level === "warning").length;
				return bad > 0 ? (
					<span
						className="shrink-0 font-mono text-[10px]"
						style={{ color: anns.some((a) => a.level === "error") ? "var(--err)" : "var(--warn)" }}
						title={`${bad} annotation${bad === 1 ? "" : "s"}`}
					>
						{bad}
					</span>
				) : null;
			})()}
			<span className="tm">{duration(step.started_at, step.completed_at)}</span>
		</button>
	);
}

// StepLog renders the selected step's stream plus its diagnosis row when the
// doctor flagged it — same wiring as before, restyled.
function StepLog({ job, step, live }: { job: Job; step: Step; live: boolean }) {
	const qc = useQueryClient();
	const approve = useMutation({
		mutationFn: () => api.post(`/jobs/${job.id}/remediate`, { step: step.number }),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["run"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	const dismiss = useMutation({
		mutationFn: () => api.post(`/jobs/${job.id}/remediate-dismiss`, { step: step.number }),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["run"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	const rem = step.diagnosis?.remediation;
	const fixPending =
		!!step.diagnosis?.fixable &&
		!!rem &&
		!rem.approved &&
		!rem.applied &&
		!rem.dismissed;
	const remStatus = rem
		? rem.applied
			? "applied"
			: rem.approved
				? "approved"
				: rem.dismissed
					? "dismissed"
					: rem.result || "proposed"
		: null;
	return (
		<div className="flex min-w-0 flex-col">
			{step.diagnosis && (
				<div className="heal-card">
					<div className="flex flex-wrap items-center gap-2">
						<span className="rpill err">{step.diagnosis.kind}</span>
						{step.diagnosis.fixable && (
							<span className="rpill ok">autohealable</span>
						)}
						{remStatus && (
							<span className={cn("rpill", rem?.applied ? "ok" : rem?.dismissed ? "" : "warn")}>
								{remStatus}
							</span>
						)}
						<span className="min-w-0 flex-1 text-xs font-medium text-[var(--ink)]">
							{step.diagnosis.summary}
						</span>
						{fixPending && (
							<div className="flex items-center gap-1.5">
								<Button
									size="sm"
									variant="primary"
									disabled={approve.isPending || dismiss.isPending}
									onClick={() => approve.mutate()}
								>
									<Wrench size={12} /> Approve &amp; retry
								</Button>
								<Button
									size="sm"
									variant="ghost"
									disabled={approve.isPending || dismiss.isPending}
									onClick={() => dismiss.mutate()}
								>
									<X size={12} /> Dismiss
								</Button>
							</div>
						)}
					</div>
					{step.diagnosis.suggestion && (
						<p className="mt-1.5 text-[11.5px] text-[var(--dim)]">{step.diagnosis.suggestion}</p>
					)}
					{fixPending && (rem?.fix?.length ?? 0) > 0 && (
						<div className="mt-2 rounded-lg border border-[var(--line)] bg-[var(--bg)] px-3 py-2 font-mono text-[11px] text-[var(--dim)]">
							<span className="mr-1.5 text-[10px] uppercase tracking-wider text-[var(--faint)]">
								fix command:
							</span>
							{rem!.fix!.join(" && ")}
						</div>
					)}
					{(approve.error || dismiss.error) && (
						<div className="mt-1.5 text-xs text-[var(--err)]">
							{(approve.error ?? dismiss.error)?.message}
						</div>
					)}
				</div>
			)}
			{step.has_summary && <StepSummary stepId={step.id} />}
			{step.annotations && step.annotations.length > 0 && <AnnotationList annotations={step.annotations} />}
			<LogView stepId={step.id} active={live} header={step.name} />
		</div>
	);
}

// AnnotationList renders the ::error::/::warning::/::notice:: workflow
// commands a step emitted, above its log. Color carries level only.
function AnnotationList({ annotations }: { annotations: Annotation[] }) {
	const color = (l: string) =>
		l === "error" ? "var(--err)" : l === "warning" ? "var(--warn)" : "var(--faint)";
	return (
		<div className="max-h-48 overflow-y-auto border-b border-[var(--line)]">
			{annotations.map((a, i) => (
				<div key={i} className="flex items-baseline gap-2 px-3.5 py-1.5 text-[11px]">
					<span
						className="w-14 shrink-0 font-mono text-[10px] uppercase"
						style={{ color: color(a.level) }}
					>
						{a.level}
					</span>
					<span className="min-w-0 flex-1 whitespace-pre-wrap">
						{a.title && <span className="font-medium">{a.title}: </span>}
						{a.file && (
							<span className="font-mono text-[10px] text-[var(--faint)]">
								{a.file}
								{a.line ? `:${a.line}` : ""}
								{a.col ? `:${a.col}` : ""}
								{" — "}
							</span>
						)}
						{a.message}
					</span>
				</div>
			))}
		</div>
	);
}

function JobPreviews({ job, active }: { job: Job; active: boolean }) {
	const qc = useQueryClient();
	const [port, setPort] = useState("4173");
	const [createdURL, setCreatedURL] = useState("");
	const [copied, setCopied] = useState(false);
	const key = ["previews", job.id];
	const { data, error } = useQuery({
		queryKey: key,
		queryFn: () => api.get<{ previews: Preview[] }>(`/jobs/${job.id}/previews`),
		refetchInterval: active ? 3000 : false,
	});
	const create = useMutation({
		mutationFn: (portN: number) =>
			api.post<{ preview: Preview; url: string }>(`/jobs/${job.id}/previews`, { port: portN }),
		onSuccess: (res) => {
			setCreatedURL(res.url);
			qc.invalidateQueries({ queryKey: key });
		},
	});
	const revoke = useMutation({
		mutationFn: (previewID: string) => api.del(`/previews/${previewID}`),
		onSuccess: () => qc.invalidateQueries({ queryKey: key }),
	});
	const previews = data?.previews ?? [];
	const visible = previews.filter((p) => p.state !== "revoked");
	const portN = Number(port);
	const jobActive = job.status === "waiting" || job.status === "waiting_approval" || job.status === "queued" || job.status === "in_progress";
	const canCreate = jobActive && Number.isInteger(portN) && portN >= 1 && portN <= 65535;
	const copyURL = async () => {
		await navigator.clipboard.writeText(createdURL);
		setCopied(true);
		setTimeout(() => setCopied(false), 1600);
	};
	return (
		<div className="tsec gap" data-testid="job-previews">
			<div className="sec2">
				<h3>Live previews</h3>
				<span>{job.name}</span>
				{jobActive && (
					<span className="r flex items-center gap-2">
						<input
							value={port}
							onChange={(e) => setPort(e.target.value)}
							inputMode="numeric"
							aria-label="Preview port"
							className="h-7 w-20 rounded-lg border border-[var(--line)] bg-[var(--bg)] px-2 font-mono text-xs text-[var(--ink)]"
						/>
						<Button
							size="sm"
							variant="primary"
							disabled={!canCreate || create.isPending}
							onClick={() => create.mutate(portN)}
						>
							<Link2 size={12} /> Expose port
						</Button>
					</span>
				)}
			</div>
			<div className="plate px-4 py-3">
				{createdURL && (
					<div className="mb-3 flex flex-wrap items-center gap-2 rounded-xl border border-[var(--ok)]/35 bg-[var(--ok)]/10 px-3 py-2">
						<span className="min-w-0 flex-1 truncate font-mono text-xs text-[var(--ink)]">{createdURL}</span>
						<a className="pill" href={createdURL} target="_blank" rel="noreferrer">
							<ExternalLink size={11} /> Open
						</a>
						<button className="pill" onClick={() => void copyURL()}>
							<Copy size={11} /> {copied ? "Copied" : "Copy"}
						</button>
					</div>
				)}
				{(create.error || revoke.error || error) && (
					<div className="mb-2 text-xs text-[var(--err)]">
						{(create.error ?? revoke.error ?? error)?.message}
					</div>
				)}
				{visible.length === 0 ? (
					<div className="py-2 text-[11px] text-[var(--faint)]">
						No previews yet. Expose a port while the job runs; the URL is shown once at creation.
					</div>
				) : (
					visible.map((p) => (
						<div key={p.id} className="flex flex-wrap items-center gap-3 border-b border-[var(--line)] py-2 text-xs last:border-0">
							<span className={cn("rpill", p.state === "live" ? "ok" : p.state === "pending" ? "warn" : "")}>{p.state}</span>
							<span className="font-mono">port {p.port}</span>
							<span className="text-[var(--faint)]">
								created {relTime(p.created_at)}
								{p.last_seen_at ? ` · tunnel ${relTime(p.last_seen_at)}` : ""}
							</span>
							{p.state !== "revoked" && p.state !== "ended" && (
								<button
									className="pill ml-auto"
									disabled={revoke.isPending}
									onClick={() => revoke.mutate(p.id)}
								>
									Revoke
								</button>
							)}
						</div>
					))
				)}
			</div>
		</div>
	);
}

function RunArtifacts({ runId }: { runId: string }) {
	const { data } = useQuery({
		queryKey: ["artifacts", runId],
		queryFn: () => api.get<{ artifacts: Artifact[] }>(`/artifacts?run_id=${runId}`),
	});
	if (!data || data.artifacts.length === 0) return null;
	return (
		<div className="tsec gap">
			<div className="sec2">
				<h3>Artifacts</h3>
			</div>
			<div className="plate" style={{ padding: "6px 22px" }}>
			{data.artifacts.map((a) => (
				<div
					key={a.id}
					className="flex items-center gap-3 border-b border-[var(--line)] px-4 py-2.5 last:border-0"
				>
					<span className="min-w-0 flex-1 truncate font-mono text-xs">{a.name}</span>
					<span className="w-16 shrink-0 text-right text-xs text-[var(--faint)]">
						{bytes(a.size_bytes)}
					</span>
					<a
						href={`/api/v1/artifacts/${a.id}/download`}
						download
						className="shrink-0 rounded p-1.5 text-[var(--dim)] hover:bg-[var(--raise2)] hover:text-[var(--ink)]"
						title={`Download ${a.name}.tar.gz`}
					>
						<Download size={14} />
					</a>
				</div>
			))}
			</div>
		</div>
	);
}

// StepSummary renders a step's GITHUB_STEP_SUMMARY markdown, sanitized before
// it reaches the DOM.
function StepSummary({ stepId }: { stepId: string }) {
	const { data } = useQuery({
		queryKey: ["step-summary", stepId],
		queryFn: () => api.get<{ text: string }>(`/steps/${stepId}/summary`),
	});
	if (!data?.text) return null;
	return (
		<div className="border-b border-[var(--line)] p-3">
			<div className="mb-2 text-[11px] text-[var(--faint)]">Step summary</div>
			<div
				className="prose-kern text-[13px]"
				dangerouslySetInnerHTML={{
					__html: DOMPurify.sanitize(marked.parse(data.text, { async: false }), {
						USE_PROFILES: { html: true },
					}),
				}}
			/>
		</div>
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
		<div className="plate" style={{ padding: "10px 22px", marginBottom: 30 }}>
			<div className="sec2" style={{ marginTop: 6 }}>
				<h3>Deployment approval</h3>
				<span>{pending.length} waiting</span>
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
		</div>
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
	const qc = useQueryClient();
	const approvals = d.approvals ?? [];
	const mine = approvals.some((a) => a.email === email);
	const list = d.reviewer_emails ?? [];
	const allowed = role === "owner" || role === "admin" || list.length === 0 || list.includes(email);
	const timer =
		d.wait_until && new Date(d.wait_until).getTime() > Date.now()
			? `wait ${Math.max(1, Math.round((new Date(d.wait_until).getTime() - Date.now()) / 60000))}m`
			: "";
	const act = useMutation({
		mutationFn: (op: "approve" | "reject") => api.post(`/jobs/${d.job_id}/${op}`),
		onSuccess: () => {
			onDone();
			qc.invalidateQueries({ queryKey: ["deployments"] });
		},
	});
	return (
		<div className="flex flex-wrap items-center gap-3 border-b border-[var(--line)] px-4 py-2.5 last:border-0">
			<span className="font-mono text-[13px]">{d.environment_name}</span>
			<span className="text-xs text-[var(--dim)]">{d.job_name}</span>
			<span className="font-mono text-xs text-[var(--faint)]">
				{approvals.length}/{d.required_approvals}
				{timer ? ` · ${timer}` : ""}
				{approvals.length > 0 ? ` · ${approvals.map((a) => a.email).join(", ")}` : ""}
			</span>
			<span className="ml-auto flex items-center gap-2">
				{allowed ? (
					<>
						<Button
							size="sm"
							variant="primary"
							disabled={act.isPending || mine}
							onClick={() => act.mutate("approve")}
						>
							{mine ? "Approved" : "Approve"}
						</Button>
						<Button
							size="sm"
							variant="danger"
							disabled={act.isPending}
							onClick={() => act.mutate("reject")}
						>
							Reject
						</Button>
					</>
				) : (
					<span className="text-xs text-[var(--faint)]">reviewers only</span>
				)}
			</span>
			{act.error && <span className="w-full text-xs text-[var(--err)]">{act.error.message}</span>}
		</div>
	);
}
