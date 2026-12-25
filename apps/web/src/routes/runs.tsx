import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState, type KeyboardEvent } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { Pause, Play, RotateCw, Search, X } from "lucide-react";
import { client, unwrap } from "../lib/client";
import {
	fmtSecs,
	groupRunsByPush,
	inferJobKind,
	isFanActive,
	jobFanState,
	pushFanState,
	runElapsedSeconds,
	runFanState,
	waitingReason,
	type FanState,
	type PushGroup,
} from "../lib/fan-adapter";
import { refName, relTime, shortSha } from "../lib/format";
import type { Job, Run } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../components/fingerprint";
import { ProjectTile, RunGlyph, StateNode, STATE_WORD, Swatch } from "../components/fan/marks";
import { Spinner } from "../components/ui";

type Tab = "" | "running" | "failed" | "cancelled";

const PAGE_SIZE = 60;
const DETAIL_CAP = 120;

const TABS: { key: Tab; label: string; status?: string; conclusion?: string }[] = [
	{ key: "", label: "All" },
	{ key: "running", label: "Active", status: "awaiting_approval,queued,in_progress" },
	{ key: "failed", label: "Failed", conclusion: "failure" },
	{ key: "cancelled", label: "Cancelled", status: "cancelled" },
];

const CLASSIFICATIONS = [
	"compile_error",
	"missing_binary",
	"oom",
	"disk_full",
	"network",
	"cache_permissions",
	"stale_lock",
	"pkg_lock",
	"npm_cache",
	"script_failure",
];

export function RunsPage() {
	const qc = useQueryClient();
	const { openRun, paused, togglePlayback, pollMs } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const tab = (params.get("tab") ?? "") as Tab;
	const project = params.get("project") ?? "";
	const day = params.get("day") ?? "";
	const classification = params.get("classification") ?? "";
	const [branch, setBranch] = useState("");
	const [search, setSearch] = useState("");
	const [pickedPushId, setPickedPushId] = useState<string | null>(null);

	const active = TABS.find((t) => t.key === tab) ?? TABS[0]!;
	const { data, isLoading, fetchNextPage, hasNextPage, isFetchingNextPage } = useInfiniteQuery({
		queryKey: ["runs", "all", tab, project, day, classification],
		queryFn: async ({ pageParam }) => {
			const query: {
				limit: number;
				offset: number;
				status?: string;
				conclusion?: string;
				project?: string;
				day?: string;
				classification?: string;
			} = { limit: PAGE_SIZE, offset: pageParam };
			if (active.status) query.status = active.status;
			if (active.conclusion) query.conclusion = active.conclusion;
			if (project) query.project = project;
			if (day) query.day = day;
			if (classification) query.classification = classification;
			return unwrap(await client.GET("/runs", { params: { query } }));
		},
		initialPageParam: 0,
		getNextPageParam: (last, pages) => {
			const loaded = pages.reduce((n, p) => n + p.runs.length, 0);
			return loaded < last.total ? loaded : undefined;
		},
		refetchInterval: pollMs(4000),
	});
	const { data: projectList } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(8000),
	});
	const { data: queueData } = useQuery({
		queryKey: ["queue"],
		queryFn: async () =>
			unwrap(await client.GET("/jobs", { params: { query: { status: "queued" } } })),
		refetchInterval: pollMs(4000),
	});

	const runs = useMemo(() => {
		const seen = new Set<string>();
		const out: Run[] = [];
		for (const p of data?.pages ?? []) {
			for (const r of p.runs) {
				if (!seen.has(r.id)) {
					seen.add(r.id);
					out.push(r);
				}
			}
		}
		return out;
	}, [data]);

	const counts = data?.pages[0]?.counts;
	const total = data?.pages[0]?.total ?? 0;
	const branches = useMemo(() => [...new Set(runs.map((r) => refName(r.ref)))].sort(), [runs]);
	const projects = useMemo(
		() => (projectList?.projects ?? []).map((p) => p.slug).sort(),
		[projectList],
	);

	const terms = search.trim().toLowerCase().split(/\s+/).filter(Boolean);
	const visibleRuns = useMemo(
		() =>
			runs.filter((r) => {
				if (branch && refName(r.ref) !== branch) return false;
				if (terms.length > 0) {
					const hay =
						`${r.commit_message} ${r.workflow_name} #${r.run_number} ${r.actor} ${r.sha} ${r.project_slug} ${refName(r.ref)}`.toLowerCase();
					if (!terms.every((t) => hay.includes(t))) return false;
				}
				return true;
			}),
		[runs, branch, terms],
	);

	const detailRuns = useMemo(() => visibleRuns.slice(0, DETAIL_CAP), [visibleRuns]);
	const details = useRunDetails(detailRuns);
	const jobsByRun = useMemo(() => {
		const m = new Map<string, Job[]>();
		detailRuns.forEach((r, i) => {
			const jobs = details[i]?.data?.jobs;
			if (jobs) m.set(r.id, jobs);
		});
		return m;
	}, [detailRuns, details]);

	const pushes = useMemo(() => groupRunsByPush(visibleRuns, jobsByRun), [visibleRuns, jobsByRun]);
	const recent = pushes.slice(0, 12);
	const selected = recent.find((p) => p.id === pickedPushId) ?? recent[0] ?? null;

	const runners = runnersData?.runners ?? [];
	const queued = queueData?.jobs ?? [];

	const clearCancelled = useMutation({
		mutationFn: async () => {
			if (project) {
				return unwrap(
					await client.POST("/runs/clear-cancelled", {
						params: { query: { project } },
					}),
				);
			}
			return unwrap(await client.POST("/runs/clear-cancelled"));
		},
		onSuccess: () => qc.invalidateQueries({ queryKey: ["runs"] }),
	});
	const approveRun = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.POST("/runs/{id}/approve", { params: { path: { id } } })),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["overview"] });
		},
	});
	const cancelRun = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.POST("/runs/{id}/cancel", { params: { path: { id } } })),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["queue"] });
		},
	});
	const rerunFailed = useMutation({
		mutationFn: async (id: string) =>
			unwrap(
				await client.POST("/runs/{id}/rerun", {
					params: { path: { id } },
					body: { failed: true },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["overview"] });
		},
	});

	const groups = useMemo(() => {
		const out: { key: string; label: string; pushes: PushGroup[] }[] = [];
		const activePushes = pushes.filter((p) => isFanActive(pushFanState(p)));
		if (activePushes.length > 0) out.push({ key: "active", label: "Active", pushes: activePushes });
		const rest = pushes.filter((p) => !isFanActive(pushFanState(p)));
		for (const p of rest) {
			const d = new Date(p.at);
			const key = `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
			const label = dayLabel(d);
			if (out[out.length - 1]?.key !== key) out.push({ key, label, pushes: [] });
			out[out.length - 1]!.pushes.push(p);
		}
		return out;
	}, [pushes]);

	const setParam = (k: string, v: string) =>
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				if (v) n.set(k, v);
				else n.delete(k);
				return n;
			},
			{ replace: true },
		);

	const jobCountOf = (p: PushGroup) =>
		Math.max(
			1,
			p.runs.reduce((n, r) => n + Math.max(1, p.jobsByRun.get(r.id)?.length ?? 1), 0),
		);
	const ceiling = Math.max(1, ...recent.map(jobCountOf));

	const onStripKey = (e: KeyboardEvent<HTMLDivElement>) => {
		if (!recent.length) return;
		const idx = Math.max(
			0,
			recent.findIndex((p) => p.id === selected?.id),
		);
		if (e.key === "ArrowRight") {
			e.preventDefault();
			setPickedPushId(recent[(idx + 1) % recent.length]!.id);
		} else if (e.key === "ArrowLeft") {
			e.preventDefault();
			setPickedPushId(recent[(idx - 1 + recent.length) % recent.length]!.id);
		}
	};

	const preferredState: FanState | undefined =
		tab === "failed"
			? "failed"
			: tab === "running"
				? "live"
				: tab === "cancelled"
					? "cancelled"
					: undefined;

	return (
		<>
			<section className="dispatch-shell">
				<header className="dispatch-heading">
					<div>
						<h1>Runs</h1>
						<p>
							{visibleRuns.length} workflow {visibleRuns.length === 1 ? "run" : "runs"} across{" "}
							{pushes.length} {pushes.length === 1 ? "push" : "pushes"}
							{total > runs.length ? ` (${total} total)` : ""}
						</p>
					</div>
					<div className="acts">
						<button
							type="button"
							className={paused ? "stage-live-btn paused" : "stage-live-btn"}
							onClick={togglePlayback}
						>
							<i aria-hidden="true" />
							{paused ? (
								<Play size={13} aria-hidden="true" />
							) : (
								<Pause size={13} aria-hidden="true" />
							)}
							{paused ? "Resume" : "Pause"}
						</button>
						{tab === "cancelled" && (counts?.cancelled ?? 0) > 0 && (
							<button
								type="button"
								className="btn ghost-stage"
								disabled={clearCancelled.isPending}
								onClick={() => clearCancelled.mutate()}
							>
								{clearCancelled.isPending ? "Clearing..." : `Clear ${counts?.cancelled} cancelled`}
							</button>
						)}
						<button
							type="button"
							className="btn solid"
							onClick={() => openRun(project || undefined)}
						>
							<Play size={15} aria-hidden="true" /> Run a workflow
						</button>
					</div>
				</header>

				{selected && (
					<div className="dispatch-strip">
						<div className="dispatch-activity">
							<h2 id="latest-pushes">Latest pushes</h2>
							<div
								className="dispatch-marks"
								role="group"
								aria-labelledby="latest-pushes"
								onKeyDown={onStripKey}
							>
								{recent.map((push) => {
									const st = pushFanState(push);
									const count = jobCountOf(push);
									return (
										<button
											key={push.id}
											type="button"
											aria-pressed={selected.id === push.id}
											aria-controls="dispatch-selection"
											aria-label={`${push.project}: ${push.title}, ${STATE_WORD[st]}, ${count} jobs`}
											title={push.title}
											onMouseEnter={() => setPickedPushId(push.id)}
											onClick={() => setPickedPushId(push.id)}
										>
											<span
												className="dispatch-signal"
												aria-hidden="true"
												style={{ height: `${Math.max(12, (count / ceiling) * 100)}%` }}
											>
												{push.runs.map((run) => (
													<i
														key={run.id}
														className={runFanState(run, push.jobsByRun.get(run.id))}
														style={{
															flexGrow: Math.max(1, push.jobsByRun.get(run.id)?.length ?? 1),
														}}
													/>
												))}
											</span>
											<StateNode state={st} size={15} decorative />
										</button>
									);
								})}
							</div>
							<div className="dispatch-axis">
								<span>Newest first (Arrow keys navigate)</span>
								<span>Height shows job count</span>
							</div>
						</div>
						<div id="dispatch-selection" className="dispatch-selection">
							<div className="dispatch-meta">
								<ProjectTile slug={selected.project} size={24} />
								<Link to={`/projects/${selected.project}`}>{selected.project}</Link>
								<span>{refName(selected.ref)}</span>
								<code>{shortSha(selected.sha)}</code>
								<small>{relTime(new Date(selected.at).toISOString())}</small>
							</div>
							<h3>{selected.title}</h3>
							<DispatchBranches push={selected} showBeads />
							<div className="dispatch-quick-acts">
								{selected.runs.some((r) => r.status === "awaiting_approval") && (
									<button
										type="button"
										className="btn stage-btn"
										onClick={() => {
											const target = selected.runs.find((r) => r.status === "awaiting_approval");
											if (target) approveRun.mutate(target.id);
										}}
									>
										Approve run
									</button>
								)}
								{selected.runs.some((r) => r.conclusion === "failure") && (
									<button
										type="button"
										className="btn stage-btn"
										onClick={() => {
											const target = selected.runs.find((r) => r.conclusion === "failure");
											if (target) rerunFailed.mutate(target.id);
										}}
									>
										<RotateCw size={13} aria-hidden="true" /> Re-run failed
									</button>
								)}
								{selected.runs.some((r) => r.status === "in_progress" || r.status === "queued") && (
									<button
										type="button"
										className="btn ghost-stage"
										onClick={() => {
											const target = selected.runs.find(
												(r) => r.status === "in_progress" || r.status === "queued",
											);
											if (target) cancelRun.mutate(target.id);
										}}
									>
										<X size={13} aria-hidden="true" /> Cancel active
									</button>
								)}
							</div>
						</div>
					</div>
				)}

				{queued.length > 0 && (
					<div className="dispatch-queue-dock" aria-label="Queued jobs">
						<div className="dispatch-queue-head">
							<b>Queue ({queued.length})</b>
							<span>{queued[0]?.queue_reason || waitingReason(queued, runners)}</span>
						</div>
						<div className="dispatch-queue-list">
							{queued.slice(0, 8).map((q) => (
								<Link
									key={q.id}
									to={`/runs/${q.run_id}?job=${encodeURIComponent(q.job_key)}`}
									className="dispatch-queue-item"
								>
									<Swatch kind={inferJobKind(q.job_key, q.name)} tone="stage" size={14} />
									<b>{q.name}</b>
									<small>
										{q.project_slug} #{q.run_number}
									</small>
									<code>{q.runs_on.join(", ") || "any"}</code>
									<span>{relTime(q.queued_at)}</span>
									{q.queue_reason && <em className="queue-reason">{q.queue_reason}</em>}
								</Link>
							))}
						</div>
					</div>
				)}
			</section>

			<div className="filters dispatch-filters">
				<div className="seg big" role="group" aria-label="State">
					{TABS.map((t) => (
						<button
							key={t.key || "all"}
							type="button"
							aria-pressed={tab === t.key}
							onClick={() => setParam("tab", t.key)}
						>
							{t.label}
							<small>{counts?.[t.key || "all"] ?? "-"}</small>
						</button>
					))}
				</div>
				<select
					aria-label="Project"
					value={project}
					onChange={(e) => setParam("project", e.target.value)}
				>
					<option value="">Every project</option>
					{projects.map((p) => (
						<option key={p} value={p}>
							{p}
						</option>
					))}
				</select>
				<select aria-label="Branch" value={branch} onChange={(e) => setBranch(e.target.value)}>
					<option value="">All branches</option>
					{branches.map((b) => (
						<option key={b} value={b}>
							{b}
						</option>
					))}
				</select>
				<select
					aria-label="Failure cause"
					value={classification}
					onChange={(e) => setParam("classification", e.target.value)}
				>
					<option value="">All causes</option>
					{CLASSIFICATIONS.map((c) => (
						<option key={c} value={c}>
							{c}
						</option>
					))}
				</select>
				{day && (
					<button
						type="button"
						className="btn"
						onClick={() => setParam("day", "")}
						title="Clear day filter"
					>
						{new Date(day).toLocaleDateString(undefined, { month: "short", day: "numeric" })} x
					</button>
				)}
				<label className="find">
					<Search size={15} aria-hidden="true" />
					<input
						value={search}
						onChange={(e) => setSearch(e.target.value)}
						placeholder="Project, workflow, branch, SHA or #number"
						aria-label="Search runs"
					/>
				</label>
			</div>

			{isLoading ? (
				<Spinner />
			) : pushes.length === 0 ? (
				<section className="sheet empty-sheet">
					<h2>No runs match</h2>
					<p>Try clearing filters or triggering a new workflow run.</p>
					<button
						type="button"
						className="btn"
						onClick={() => {
							setSearch("");
							setBranch("");
							setParams({}, { replace: true });
						}}
					>
						Clear filters
					</button>
				</section>
			) : (
				<div className="dispatch-ledger">
					{groups.map((g) => (
						<section className="dispatch-group" key={g.key}>
							<div className="dispatch-group-head">
								<h2>{g.label}</h2>
								<span>
									{g.pushes.length} {g.pushes.length === 1 ? "push" : "pushes"}
								</span>
							</div>
							<ol>
								{g.pushes.map((p) => (
									<LedgerPush key={p.id} push={p} preferred={preferredState} />
								))}
							</ol>
						</section>
					))}
					{hasNextPage && (
						<div className="ledger-more">
							<button
								type="button"
								className="btn"
								disabled={isFetchingNextPage}
								onClick={() => fetchNextPage()}
							>
								{isFetchingNextPage
									? "Loading..."
									: `Load older runs (${total - runs.length} left)`}
							</button>
						</div>
					)}
				</div>
			)}
		</>
	);
}

function DispatchBranches({ push, showBeads }: { push: PushGroup; showBeads?: boolean }) {
	return (
		<ul className="run-branches" aria-label="Workflows">
			{push.runs.map((run) => {
				const jobs = push.jobsByRun.get(run.id) ?? [];
				const state = runFanState(run, jobs);
				const failure = jobs.find((j) => j.conclusion === "failure");
				return (
					<li key={run.id}>
						<div className={`branch-row ${state}`}>
							<Link to={`/runs/${run.id}`} className={`branch-main ${state}`}>
								<b>
									{run.workflow_name} <small>#{run.run_number}</small>
								</b>
								<RunGlyph run={run} jobs={jobs} height={26} />
								<span className="branch-state">
									<StateNode state={state} size={14} decorative />
									{state === "failed" && failure
										? `${failure.name} failed`
										: state === "failed" && run.classification
											? run.classification
											: STATE_WORD[state]}
								</span>
								<time>{fmtSecs(runElapsedSeconds(run))}</time>
							</Link>
							{showBeads && jobs.length > 0 && (
								<div className="branch-beads" aria-label={`Jobs in ${run.workflow_name}`}>
									{jobs.slice(0, 8).map((j) => {
										const js = jobFanState(j);
										return (
											<Link
												key={j.id}
												to={`/runs/${run.id}?job=${encodeURIComponent(j.job_key)}`}
												className={`job-bead-link ${js}`}
												title={`${j.name}: ${js}`}
											>
												<Swatch
													kind={inferJobKind(j.job_key, j.name)}
													tone={
														js === "live" ? "stage-live" : js === "failed" ? "stage-fail" : "stage"
													}
													size={13}
												/>
												<span>{j.name}</span>
											</Link>
										);
									})}
								</div>
							)}
						</div>
					</li>
				);
			})}
		</ul>
	);
}

function LedgerPush({ push, preferred }: { push: PushGroup; preferred?: FanState }) {
	const ts = new Date(push.at);
	const st = pushFanState(push);
	const run =
		push.runs.find((r) => runFanState(r, push.jobsByRun.get(r.id)) === (preferred ?? st)) ??
		push.runs[0]!;
	return (
		<li className="dispatch-entry">
			<div className="dispatch-time">
				<time dateTime={ts.toISOString()} title={ts.toLocaleString()}>
					{ts.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}
				</time>
				<StateNode state={st} size={16} />
			</div>
			<div className="dispatch-commit">
				<ProjectTile slug={push.project} size={32} />
				<div>
					<Link className="dispatch-title" to={`/runs/${run.id}`}>
						{push.title}
					</Link>
					<p>
						<Link to={`/projects/${push.project}`}>{push.project}</Link>
						<span>{refName(push.ref)}</span>
						<code>{shortSha(push.sha)}</code>
						<small>{push.actor}</small>
					</p>
				</div>
			</div>
			<DispatchBranches push={push} />
		</li>
	);
}

function dayLabel(d: Date): string {
	const now = new Date();
	const today = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
	const target = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
	const diff = Math.round((today - target) / 86_400_000);
	if (diff === 0) return "Today";
	if (diff === 1) return "Yesterday";
	return d.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric" });
}
