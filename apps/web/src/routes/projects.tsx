import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState, type FormEvent } from "react";
import { Link, useNavigate, useOutletContext, useParams, useSearchParams } from "react-router-dom";
import {
	ArrowUpRight,
	FolderGit2,
	GitBranch,
	Pause,
	Play,
	Plus,
	RefreshCw,
	SlidersHorizontal,
} from "lucide-react";
import { client, unwrap } from "../lib/client";
import { connectGitHubApp } from "../lib/github";
import type { Project, ProjectSummary, ProjectSettingsWrite, Run, Runner } from "../lib/types";
import type { ShellContext } from "../components/layout";
import {
	BigGlyph,
	KindLegend,
	ProjectTile,
	RunGlyph,
	STATE_WORD,
	StateNode,
} from "../components/fan/marks";
import {
	fmtSecs,
	groupRunsByPush,
	pushFanState,
	runElapsedSeconds,
	runFanState,
	type FanState,
} from "../lib/fan-adapter";
import { Button, EmptyState, Input, KV, Spinner } from "../components/ui";
import { refName, relTime, seconds, shortSha } from "../lib/format";

type PortfolioFilter = "all" | "active" | "broken" | "quiet";
type PortfolioSort = "activity" | "pass_rate" | "name" | "runs";
type DetailTab = "pushes" | "workflows" | "environments" | "secrets" | "settings";

function projectHealthState(summary?: ProjectSummary): FanState {
	if (!summary) return "queued";
	if (summary.main_run) return runFanState(summary.main_run, summary.main_jobs);
	const latest = summary.recent_runs[0];
	if (latest) return runFanState(latest);
	return "queued";
}

function projectPassRate(summary?: ProjectSummary): number | null {
	if (!summary || summary.completed_runs <= 0) return null;
	return Math.round((summary.success_runs / summary.completed_runs) * 100);
}

function projectLastAt(p: Project, summary?: ProjectSummary): number {
	const r = summary?.recent_runs[0] ?? summary?.main_run;
	return Date.parse(r?.created_at ?? p.updated_at ?? p.created_at) || 0;
}

export function ProjectsPage() {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { openRun, paused, togglePlayback, pollMs } = useOutletContext<ShellContext>();
	const [creating, setCreating] = useState(false);
	const [filter, setFilter] = useState<PortfolioFilter>("all");
	const [sort, setSort] = useState<PortfolioSort>("activity");
	const [search, setSearch] = useState("");
	const [pickedSlug, setPickedSlug] = useState<string | null>(null);
	const [syncingSlug, setSyncingSlug] = useState<string | null>(null);

	const { data, isLoading } = useQuery({
		queryKey: ["projects", "summary"],
		queryFn: async () =>
			unwrap(await client.GET("/projects", { params: { query: { summary: "1" } } })),
		refetchInterval: pollMs(15_000),
	});

	const create = useMutation({
		mutationFn: async (body: Record<string, string>) =>
			unwrap(
				await client.POST("/projects", {
					body: {
						slug: body.slug ?? "",
						name: body.name || body.slug || "",
						...(body.repo_url ? { repo_url: body.repo_url } : {}),
						...(body.repo_full_name ? { repo_full_name: body.repo_full_name } : {}),
						...(body.local_path ? { local_path: body.local_path } : {}),
						...(body.default_branch ? { default_branch: body.default_branch } : {}),
					},
				}),
			),
		onSuccess: (res) => {
			setCreating(false);
			qc.invalidateQueries({ queryKey: ["projects"] });
			if (res.project?.slug) nav(`/projects/${res.project.slug}`);
		},
	});
	const connect = useMutation({ mutationFn: connectGitHubApp });
	const syncProject = useMutation({
		mutationFn: async (slug: string) => {
			setSyncingSlug(slug);
			return unwrap(
				await client.POST("/projects/{project}/sync", { params: { path: { project: slug } } }),
			);
		},
		onSettled: () => {
			setSyncingSlug(null);
			qc.invalidateQueries({ queryKey: ["projects"] });
		},
	});

	const projects = useMemo(() => data?.projects ?? [], [data]);
	const summaries = useMemo(() => data?.summaries ?? {}, [data]);

	const totals = useMemo(() => {
		let runs = 0;
		let workflows = 0;
		let done = 0;
		let ok = 0;
		let active = 0;
		let broken = 0;
		for (const p of projects) {
			const s = summaries[p.slug];
			if (!s) continue;
			runs += s.total_runs;
			workflows += s.workflow_count;
			done += s.completed_runs;
			ok += s.success_runs;
			active += s.active_runs;
			if (projectHealthState(s) === "failed") broken++;
		}
		const rate = done > 0 ? Math.round((ok / done) * 100) : null;
		return { runs, workflows, rate, active, broken };
	}, [projects, summaries]);

	const orderedForStrip = useMemo(() => {
		return [...projects].sort(
			(a, b) => projectLastAt(b, summaries[b.slug]) - projectLastAt(a, summaries[a.slug]),
		);
	}, [projects, summaries]);

	const selectedProject =
		orderedForStrip.find((p) => p.slug === pickedSlug) ?? orderedForStrip[0] ?? null;
	const selectedSummary = selectedProject ? summaries[selectedProject.slug] : undefined;

	const visible = useMemo(() => {
		const needle = search.trim().toLowerCase();
		const list = projects.filter((p) => {
			const s = summaries[p.slug];
			const st = projectHealthState(s);
			if (filter === "active" && (s?.active_runs ?? 0) === 0) return false;
			if (filter === "broken" && st !== "failed" && st !== "approval") return false;
			if (filter === "quiet" && ((s?.active_runs ?? 0) > 0 || st === "failed")) return false;
			if (needle) {
				const hay = [p.name, p.slug, p.repo_full_name, p.local_path, p.default_branch]
					.filter(Boolean)
					.join(" ")
					.toLowerCase();
				if (!hay.includes(needle)) return false;
			}
			return true;
		});
		return list.sort((a, b) => {
			const sa = summaries[a.slug];
			const sb = summaries[b.slug];
			if (sort === "name") return a.name.localeCompare(b.name);
			if (sort === "runs") return (sb?.total_runs ?? 0) - (sa?.total_runs ?? 0);
			if (sort === "pass_rate") {
				return (projectPassRate(sb) ?? -1) - (projectPassRate(sa) ?? -1);
			}
			return projectLastAt(b, sb) - projectLastAt(a, sa);
		});
	}, [projects, summaries, filter, sort, search]);

	const moveSelection = (dir: -1 | 1) => {
		if (!orderedForStrip.length || !selectedProject) return;
		const i = orderedForStrip.findIndex((p) => p.slug === selectedProject.slug);
		const next = orderedForStrip[(i + dir + orderedForStrip.length) % orderedForStrip.length];
		if (next) setPickedSlug(next.slug);
	};

	const maxRuns = Math.max(1, ...orderedForStrip.map((p) => summaries[p.slug]?.total_runs ?? 0));

	const headline =
		projects.length === 0
			? "No projects yet."
			: totals.broken > 0
				? `${totals.broken} of ${projects.length} project${projects.length === 1 ? "" : "s"} need attention`
				: totals.rate != null
					? `${projects.length} project${projects.length === 1 ? "" : "s"}, ${totals.rate}% passing`
					: `${projects.length} project${projects.length === 1 ? "" : "s"} wired`;

	return (
		<div className="fan-page">
			<section className="portfolio-shell" aria-label="Projects overview">
				<header className="portfolio-heading">
					<div>
						<h1 className="big">{headline}</h1>
						<p>
							{totals.workflows} workflow{totals.workflows === 1 ? "" : "s"} across {totals.runs}{" "}
							recorded run{totals.runs === 1 ? "" : "s"}
							{totals.active > 0 ? ` - ${totals.active} active right now` : ""}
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
						<button
							type="button"
							className="btn stage-btn"
							onClick={() => connect.mutate()}
							disabled={connect.isPending}
						>
							{connect.isPending ? "Connecting..." : "Connect GitHub"}
						</button>
						<button type="button" className="btn solid" onClick={() => setCreating((c) => !c)}>
							<Plus size={14} aria-hidden="true" />
							New project
						</button>
					</div>
				</header>

				{selectedProject && (
					<div className="portfolio-stage">
						<div className="portfolio-strip-pane">
							<div className="portfolio-strip-head">
								<b>Portfolio health strip</b>
								<span>Select a bar or use arrow keys</span>
							</div>
							<div
								className="portfolio-bars"
								role="group"
								aria-label="Inspect a project"
								onKeyDown={(e) => {
									if (e.key === "ArrowLeft") {
										e.preventDefault();
										moveSelection(-1);
									} else if (e.key === "ArrowRight") {
										e.preventDefault();
										moveSelection(1);
									}
								}}
							>
								{orderedForStrip.slice(0, 18).map((p) => {
									const s = summaries[p.slug];
									const st = projectHealthState(s);
									const total = s?.total_runs ?? 0;
									const pct = total > 0 ? Math.max(18, Math.round((total / maxRuns) * 100)) : 12;
									const ok = s?.success_runs ?? 0;
									const fail = s?.failed_runs ?? 0;
									const active = s?.active_runs ?? 0;
									const isSel = selectedProject.slug === p.slug;
									return (
										<button
											key={p.id}
											type="button"
											className={isSel ? "pf-bar on" : "pf-bar"}
											aria-pressed={isSel}
											title={`${p.name} - ${total} runs`}
											onClick={() => setPickedSlug(p.slug)}
											onMouseEnter={() => setPickedSlug(p.slug)}
										>
											<span className="pf-bar-col" style={{ height: `${pct}%` }} aria-hidden="true">
												{total === 0 ? (
													<i className="quiet" style={{ flexGrow: 1 }} />
												) : (
													<>
														{fail > 0 && <i className="failed" style={{ flexGrow: fail }} />}
														{active > 0 && <i className="live" style={{ flexGrow: active }} />}
														{ok > 0 && <i className="done" style={{ flexGrow: ok }} />}
													</>
												)}
											</span>
											<StateNode state={st} size={13} decorative />
											<span className="pf-bar-lbl" title={p.slug}>
												{p.slug}
											</span>
										</button>
									);
								})}
							</div>
							<div className="portfolio-legend">
								<KindLegend tone="stage" />
							</div>
						</div>

						<div className="portfolio-inspector">
							<div className="pinsp-head">
								<ProjectTile
									slug={selectedProject.slug}
									size={40}
									iconPath={selectedSummary?.icon_path}
									repoFullName={selectedProject.repo_full_name}
									defaultBranch={selectedProject.default_branch}
									localPath={selectedProject.local_path}
								/>
								<div className="pinsp-id">
									<div className="pinsp-title">
										<h2>{selectedProject.name}</h2>
										<StateNode state={projectHealthState(selectedSummary)} size={16} />
									</div>
									<p>
										{selectedProject.repo_full_name ||
											selectedProject.local_path ||
											selectedProject.repo_url ||
											selectedProject.slug}
									</p>
								</div>
								<span className="pinsp-rate">
									{projectPassRate(selectedSummary) != null
										? `${projectPassRate(selectedSummary)}%`
										: "--"}
									<small>pass rate</small>
								</span>
							</div>

							<div className="pinsp-meta">
								<span>
									<GitBranch size={12} aria-hidden="true" />
									{selectedProject.default_branch || "main"}
								</span>
								<span>{selectedSummary?.workflow_count ?? 0} workflows</span>
								<span>{selectedSummary?.total_runs ?? 0} runs</span>
								{selectedSummary?.recent_runs[0] && (
									<span>last {relTime(selectedSummary.recent_runs[0].created_at)}</span>
								)}
							</div>

							{selectedSummary?.main_run && (
								<div className="pinsp-commit">
									<Link to={`/runs/${selectedSummary.main_run.id}`}>
										{selectedSummary.main_run.commit_message?.split("\n")[0] ||
											selectedSummary.main_run.workflow_name}
									</Link>
									<span>
										{refName(selectedSummary.main_run.ref)} -{" "}
										{shortSha(selectedSummary.main_run.sha)}
									</span>
								</div>
							)}

							<div className="pinsp-glyph">
								{selectedSummary?.main_jobs && selectedSummary.main_jobs.length > 0 ? (
									<BigGlyph
										jobs={selectedSummary.main_jobs}
										tone="stage"
										onSelectJob={(job) => {
											if (!selectedSummary.main_run) return;
											nav(
												`/runs/${selectedSummary.main_run.id}?job=${encodeURIComponent(job.key)}`,
											);
										}}
									/>
								) : (
									<p className="pinsp-empty">
										No workflow topology recorded yet. Sync or trigger a run to draw it here.
									</p>
								)}
							</div>

							<div className="acts">
								<button
									type="button"
									className="btn solid"
									onClick={() => nav(`/projects/${selectedProject.slug}`)}
								>
									Open project
									<ArrowUpRight size={14} aria-hidden="true" />
								</button>
								<button
									type="button"
									className="btn stage-btn"
									disabled={syncingSlug === selectedProject.slug}
									onClick={() => syncProject.mutate(selectedProject.slug)}
								>
									<RefreshCw
										size={13}
										className={syncingSlug === selectedProject.slug ? "animate-spin" : ""}
										aria-hidden="true"
									/>
									Sync workflows
								</button>
								<button
									type="button"
									className="btn stage-btn"
									onClick={() => openRun(selectedProject.slug)}
								>
									<Play size={13} aria-hidden="true" />
									Run workflow
								</button>
							</div>
						</div>
					</div>
				)}
			</section>

			{creating && (
				<section className="sheet create-sheet" aria-label="Create project">
					<header className="sheethead">
						<h2>Wire a new repository</h2>
						<button type="button" className="btn" onClick={() => setCreating(false)}>
							Cancel
						</button>
					</header>
					<CreateProjectForm
						busy={create.isPending}
						onSubmit={(body) => create.mutate(body)}
						error={create.error?.message}
					/>
				</section>
			)}

			{connect.error && <p className="form-err mb-3">{connect.error.message}</p>}

			{isLoading ? (
				<Spinner />
			) : projects.length === 0 ? (
				<section className="sheet">
					<EmptyState
						icon={<FolderGit2 size={19} />}
						title="No projects"
						hint="Create a project with a local_path or repo_url, then sync its .github/workflows."
						action={
							<Button size="sm" variant="primary" onClick={() => setCreating(true)}>
								New project
							</Button>
						}
					/>
				</section>
			) : (
				<>
					<div className="filters portfolio-filters">
						<div className="seg" role="tablist" aria-label="Filter projects">
							{(
								[
									["all", "All"],
									["active", "Active"],
									["broken", "Broken"],
									["quiet", "Quiet"],
								] as [PortfolioFilter, string][]
							).map(([id, label]) => (
								<button
									key={id}
									type="button"
									role="tab"
									aria-selected={filter === id}
									className={filter === id ? "on" : ""}
									onClick={() => setFilter(id)}
								>
									{label}
								</button>
							))}
						</div>
						<select
							aria-label="Sort projects"
							value={sort}
							onChange={(e) => setSort(e.target.value as PortfolioSort)}
						>
							<option value="activity">Recent activity</option>
							<option value="pass_rate">Pass rate</option>
							<option value="name">Name</option>
							<option value="runs">Most runs</option>
						</select>
						<input
							className="find"
							placeholder="Search projects, repos, branches..."
							value={search}
							onChange={(e) => setSearch(e.target.value)}
						/>
					</div>

					{visible.length === 0 ? (
						<section className="sheet">
							<p className="fan-empty-inline">No projects match this filter.</p>
						</section>
					) : (
						<div className="portfolio-cards">
							{visible.map((p) => (
								<ProjectCard
									key={p.id}
									project={p}
									summary={summaries[p.slug]}
									syncing={syncingSlug === p.slug}
									onSync={() => syncProject.mutate(p.slug)}
									onRun={() => openRun(p.slug)}
								/>
							))}
						</div>
					)}
				</>
			)}
		</div>
	);
}

function ProjectCard({
	project,
	summary,
	syncing,
	onSync,
	onRun,
}: {
	project: Project;
	summary?: ProjectSummary;
	syncing: boolean;
	onSync: () => void;
	onRun: () => void;
}) {
	const nav = useNavigate();
	const [hoverRun, setHoverRun] = useState<Run | null>(null);
	const state = projectHealthState(summary);
	const rate = projectPassRate(summary);
	const recent = summary?.recent_runs.slice(0, 10) ?? [];
	const mainRun = summary?.main_run ?? recent[0] ?? null;

	return (
		<article className={state === "failed" ? "pcard-fan is-failed" : "pcard-fan"}>
			<header className="pcard-head">
				<ProjectTile
					slug={project.slug}
					size={36}
					iconPath={summary?.icon_path}
					repoFullName={project.repo_full_name}
					defaultBranch={project.default_branch}
					localPath={project.local_path}
				/>
				<div className="pcard-id">
					<Link to={`/projects/${project.slug}`} className="pcard-name">
						{project.name}
					</Link>
					<small>{project.repo_full_name || project.local_path || project.default_branch}</small>
				</div>
				<StateNode state={state} size={18} />
			</header>

			<div className="pcard-kpis">
				<span
					className={
						rate != null && rate < 50 ? "bad" : rate != null && rate < 80 ? "warn" : undefined
					}
				>
					{rate != null ? `${rate}% ok` : "no history"}
				</span>
				<span>
					{summary?.workflow_count ?? 0} workflow{(summary?.workflow_count ?? 0) === 1 ? "" : "s"}
				</span>
				<span>{summary?.total_runs ?? 0} runs</span>
			</div>

			<div className="pcard-glyph" onClick={() => nav(`/projects/${project.slug}`)}>
				{summary?.main_jobs && summary.main_jobs.length > 0 ? (
					<BigGlyph
						jobs={summary.main_jobs}
						tone="paper"
						onSelectJob={(job) => {
							if (!mainRun) return;
							nav(`/runs/${mainRun.id}?job=${encodeURIComponent(job.key)}`);
						}}
					/>
				) : (
					<p className="pcard-empty">
						{mainRun
							? mainRun.commit_message?.split("\n")[0] || mainRun.workflow_name
							: "No runs recorded yet"}
					</p>
				)}
			</div>

			<div
				className="pcard-history"
				onMouseLeave={() => setHoverRun(null)}
				aria-label="Recent run history"
			>
				<div className="pcard-beads">
					{recent.length === 0 ? (
						<span className="pcard-hist-empty">waiting for first push</span>
					) : (
						recent.map((r) => {
							const st = runFanState(r);
							return (
								<button
									key={r.id}
									type="button"
									className={`rbead ${st}`}
									aria-label={`${r.workflow_name} #${r.run_number}: ${STATE_WORD[st]}`}
									onMouseEnter={() => setHoverRun(r)}
									onFocus={() => setHoverRun(r)}
									onClick={() => nav(`/runs/${r.id}`)}
								/>
							);
						})
					)}
				</div>
				<div className="pcard-preview">
					{hoverRun ? (
						<>
							<b>#{hoverRun.run_number}</b>
							<span>{hoverRun.workflow_name}</span>
							<span className={`st-${runFanState(hoverRun)}`}>
								{STATE_WORD[runFanState(hoverRun)]}
							</span>
							<time>{relTime(hoverRun.created_at)}</time>
						</>
					) : mainRun ? (
						<>
							<span>{refName(mainRun.ref)}</span>
							<span>{shortSha(mainRun.sha)}</span>
							<time>{relTime(mainRun.created_at)}</time>
						</>
					) : (
						<span>branch {project.default_branch || "main"}</span>
					)}
				</div>
			</div>

			<footer className="pcard-acts">
				<button type="button" className="btn" disabled={syncing} onClick={onSync}>
					<RefreshCw size={12} className={syncing ? "animate-spin" : ""} aria-hidden="true" />
					Sync
				</button>
				<button type="button" className="btn" onClick={onRun}>
					<Play size={12} aria-hidden="true" />
					Run
				</button>
				<Link to={`/projects/${project.slug}`} className="btn solid">
					Open
				</Link>
			</footer>
		</article>
	);
}

function CreateProjectForm({
	busy,
	onSubmit,
	error,
}: {
	busy: boolean;
	onSubmit: (body: Record<string, string>) => void;
	error?: string;
}) {
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const body: Record<string, string> = {};
		for (const [k, v] of fd.entries()) {
			const s = String(v).trim();
			if (s) body[k] = s;
		}
		onSubmit(body);
	};
	return (
		<form onSubmit={submit} className="create-grid">
			<Input name="slug" placeholder="slug (required)" required />
			<Input name="name" placeholder="display name" />
			<Input name="local_path" placeholder="local path (/srv/repo)" />
			<Input name="repo_url" placeholder="repo url (https://...)" />
			<Input name="repo_full_name" placeholder="owner/repo" />
			<Input name="default_branch" placeholder="default branch (main)" />
			{error && <p className="form-err create-full">{error}</p>}
			<div className="create-full">
				<Button type="submit" variant="primary" size="sm" disabled={busy}>
					{busy ? "Creating..." : "Create project"}
				</Button>
			</div>
		</form>
	);
}

export function ProjectDetailPage() {
	const { slug } = useParams<{ slug: string }>();
	const nav = useNavigate();
	const qc = useQueryClient();
	const [params, setParams] = useSearchParams();
	const { openRun, pollMs } = useOutletContext<ShellContext>();
	const rawTab = params.get("tab") as DetailTab | null;
	const tab: DetailTab =
		rawTab && ["pushes", "workflows", "environments", "secrets", "settings"].includes(rawTab)
			? rawTab
			: "pushes";
	const setTab = (next: DetailTab) => {
		const copy = new URLSearchParams(params);
		if (next === "pushes") copy.delete("tab");
		else copy.set("tab", next);
		setParams(copy, { replace: true });
	};

	const { data, isLoading, refetch } = useQuery({
		queryKey: ["project", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}", { params: { path: { project: slug ?? "" } } }),
			),
	});
	const { data: psettings } = useQuery({
		queryKey: ["project-settings", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/settings", {
					params: { path: { project: slug ?? "" } },
				}),
			),
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		staleTime: 15_000,
	});
	const { data: iconScan } = useQuery({
		queryKey: ["project-icons", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/icons", {
					params: { path: { project: slug ?? "" } },
				}),
			),
		staleTime: 60_000,
	});
	const { data: runsData } = useQuery({
		queryKey: ["runs", "project", slug, "detail"],
		queryFn: async () =>
			unwrap(
				await client.GET("/runs", {
					params: { query: { project: slug ?? "", limit: 60 } },
				}),
			),
		refetchInterval: pollMs(8000),
	});
	const { data: envsData } = useQuery({
		queryKey: ["environments", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/environments", {
					params: { path: { project: slug ?? "" } },
				}),
			),
		enabled: Boolean(slug) && tab === "environments",
	});
	const { data: secretsData } = useQuery({
		queryKey: ["secrets", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/secrets", {
					params: { query: { project: slug ?? "" } },
				}),
			),
		enabled: Boolean(slug) && tab === "secrets",
	});
	const { data: varsData } = useQuery({
		queryKey: ["vars", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/vars", {
					params: { query: { project: slug ?? "" } },
				}),
			),
		enabled: Boolean(slug) && tab === "secrets",
	});

	const updateSetting = useMutation({
		mutationFn: async (body: ProjectSettingsWrite) =>
			unwrap(
				await client.PUT("/projects/{project}/settings", {
					params: { path: { project: slug ?? "" } },
					body,
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["project-settings", slug] });
			qc.invalidateQueries({ queryKey: ["project-icons", slug] });
			qc.invalidateQueries({ queryKey: ["projects"] });
		},
	});
	const sync = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.POST("/projects/{project}/sync", {
					params: { path: { project: slug ?? "" } },
				}),
			),
		onSuccess: () => {
			refetch();
			qc.invalidateQueries({ queryKey: ["projects"] });
		},
	});
	const [dispatchWf, setDispatchWf] = useState<string | null>(null);
	const trigger = useMutation({
		mutationFn: async (args: {
			wfID: string;
			ref?: string;
			each_runner?: boolean;
			runners?: string[];
			split?: number;
			split_auto?: boolean;
		}) =>
			unwrap(
				await client.POST("/projects/{project}/workflows/{workflowID}/runs", {
					params: { path: { project: slug ?? "", workflowID: args.wfID } },
					body: {
						event: "workflow_dispatch",
						...(args.ref ? { ref: args.ref } : {}),
						...(args.each_runner ? { each_runner: true } : {}),
						...(args.runners && args.runners.length > 0 ? { runners: args.runners } : {}),
						...(args.split && args.split > 1 ? { split: args.split } : {}),
						...(args.split_auto ? { split_auto: true } : {}),
					},
				}),
			),
		onSuccess: (res) => {
			setDispatchWf(null);
			nav(`/runs/${res.run.id}`);
		},
	});
	const setDisabled = useMutation({
		mutationFn: async (v: { id: string; disabled: boolean }) =>
			unwrap(
				await client.PATCH("/projects/{project}/workflows/{workflowID}", {
					params: { path: { project: slug ?? "", workflowID: v.id } },
					body: { disabled: v.disabled },
				}),
			),
		onSuccess: () => refetch(),
	});

	const runs = useMemo(() => runsData?.runs ?? [], [runsData]);
	const pushes = useMemo(() => groupRunsByPush(runs), [runs]);
	const counts = runsData?.counts;
	const latestByWf = useMemo(() => {
		const m = new Map<string, Run>();
		for (const r of runs) {
			if (!m.has(r.workflow_id)) m.set(r.workflow_id, r);
		}
		return m;
	}, [runs]);

	const syncResult = sync.data as
		| {
				sha: string;
				workflows: {
					path: string;
					valid: boolean;
					diagnostics: { level: string; message: string }[] | null;
				}[];
		  }
		| undefined;

	const diagByPath = useMemo(() => {
		const m = new Map<string, { valid: boolean; count: number }>();
		for (const w of syncResult?.workflows ?? []) {
			m.set(w.path, { valid: w.valid, count: w.diagnostics?.length ?? 0 });
		}
		return m;
	}, [syncResult]);

	if (isLoading || !data) return <Spinner />;
	const { project, workflows } = data;
	const rate = counts?.completed
		? Math.round(((counts.success ?? 0) / counts.completed) * 100)
		: null;
	const median = counts?.median_seconds || null;
	const totalRuns = counts?.all ?? runsData?.total ?? 0;
	const fails = Math.max(0, (counts?.completed ?? 0) - (counts?.success ?? 0));

	return (
		<div className="fan-page">
			<Link to="/projects" className="fan-back">
				All projects
			</Link>

			<section className="project-hero-shell">
				<header className="project-hero-head">
					<div className="project-hero-id">
						<ProjectTile
							slug={project.slug}
							size={48}
							iconPath={psettings?.icon_path}
							repoFullName={project.repo_full_name}
							defaultBranch={project.default_branch}
							localPath={project.local_path}
						/>
						<div>
							<h1>{project.name}</h1>
							<p>
								{project.repo_url ? (
									<a href={project.repo_url} target="_blank" rel="noreferrer">
										{project.repo_full_name || project.repo_url}
									</a>
								) : (
									project.repo_full_name || project.local_path || project.slug
								)}{" "}
								- <span className="mono">{project.default_branch || "main"}</span> -{" "}
								{project.provider}
							</p>
						</div>
					</div>
					<div className="acts">
						<Link
							to={`/runs?project=${encodeURIComponent(project.slug)}`}
							className="btn stage-btn"
						>
							Runs
						</Link>
						<button
							type="button"
							className="btn stage-btn"
							onClick={() => sync.mutate()}
							disabled={sync.isPending}
						>
							<RefreshCw
								size={13}
								className={sync.isPending ? "animate-spin" : ""}
								aria-hidden="true"
							/>
							Sync workflows
						</button>
						<button type="button" className="btn solid" onClick={() => openRun(project.slug)}>
							<Play size={13} aria-hidden="true" />
							Run workflow
						</button>
					</div>
				</header>

				<div className="project-hero-kpis">
					<div>
						<b>{rate != null ? `${rate}%` : "--"}</b>
						<span>pass rate ({fails} failed)</span>
					</div>
					<div>
						<b>{median != null ? seconds(median) : "--"}</b>
						<span>median duration</span>
					</div>
					<div>
						<b>{totalRuns}</b>
						<span>recorded runs</span>
					</div>
					<div>
						<b>{workflows.length}</b>
						<span>workflows discovered</span>
					</div>
				</div>

				{workflows.length > 0 && (
					<div className="wf-fan-strip" aria-label="Workflow fan-out strip">
						{workflows.map((w) => {
							const latest = latestByWf.get(w.id);
							const diag = diagByPath.get(w.path);
							const diagCount = diag?.count ?? w.diagnostics?.length ?? 0;
							const invalid = diag ? !diag.valid : false;
							return (
								<div key={w.id} className={w.disabled ? "wf-card disabled" : "wf-card"}>
									<div className="wf-card-top">
										<div className="wf-card-id">
											<b>{w.name}</b>
											<small>{w.path}</small>
										</div>
										{latest ? (
											<Link to={`/runs/${latest.id}`} aria-label={`Open latest ${w.name} run`}>
												<RunGlyph run={latest} height={28} />
											</Link>
										) : (
											<span className="wf-card-none">no runs</span>
										)}
									</div>
									<div className="wf-card-meta">
										{latest ? (
											<span className={`wf-st ${runFanState(latest)}`}>
												<StateNode state={runFanState(latest)} size={13} decorative />#
												{latest.run_number} {relTime(latest.created_at)}
											</span>
										) : (
											<span>awaiting trigger</span>
										)}
										{(invalid || diagCount > 0) && (
											<span className={invalid ? "wf-diag bad" : "wf-diag"}>
												{invalid ? "invalid" : `${diagCount} note${diagCount === 1 ? "" : "s"}`}
											</span>
										)}
									</div>
									<div className="wf-card-acts">
										{w.disabled ? (
											<button
												type="button"
												className="btn stage-btn"
												onClick={() => setDisabled.mutate({ id: w.id, disabled: false })}
												disabled={setDisabled.isPending}
											>
												Enable
											</button>
										) : (
											<>
												<button
													type="button"
													className="btn solid"
													onClick={() => trigger.mutate({ wfID: w.id })}
													disabled={trigger.isPending}
												>
													<Play size={11} aria-hidden="true" /> Run
												</button>
												<button
													type="button"
													className="btn stage-btn"
													onClick={() => {
														setTab("workflows");
														setDispatchWf(w.id);
													}}
												>
													<SlidersHorizontal size={11} aria-hidden="true" /> Dispatch
												</button>
											</>
										)}
									</div>
								</div>
							);
						})}
					</div>
				)}
			</section>

			{syncResult && <SyncResult result={syncResult} />}
			{sync.error && <p className="form-err mb-3">{sync.error.message}</p>}

			<div className="detail-tabs" role="tablist" aria-label="Project sections">
				{(
					[
						["pushes", `Pushes (${pushes.length})`],
						["workflows", `Workflows (${workflows.length})`],
						["environments", "Environments"],
						["secrets", "Secrets & Vars"],
						["settings", "Settings"],
					] as [DetailTab, string][]
				).map(([id, label]) => (
					<button
						key={id}
						type="button"
						role="tab"
						aria-selected={tab === id}
						className={tab === id ? "on" : ""}
						onClick={() => setTab(id)}
					>
						{label}
					</button>
				))}
			</div>

			{tab === "pushes" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Recent pushes</h2>
						<Link to={`/runs?project=${encodeURIComponent(project.slug)}`} className="btn">
							All runs
						</Link>
					</header>
					{pushes.length === 0 ? (
						<p className="fan-empty-inline">
							No runs yet. Push to a wired repo or trigger a workflow above.
						</p>
					) : (
						<ol className="m-0 list-none p-0">
							{pushes.slice(0, 15).map((push) => {
								const st = pushFanState(push);
								const lead = push.runs[0]!;
								const ts = new Date(push.at);
								return (
									<li key={push.id} className="dispatch-entry">
										<div className="dispatch-time">
											<time dateTime={ts.toISOString()} title={ts.toLocaleString()}>
												{relTime(lead.created_at)}
											</time>
											<StateNode state={st} size={16} />
										</div>
										<div className="dispatch-commit">
											<div className="min-w-0">
												<Link to={`/runs/${lead.id}`} className="dispatch-title">
													{push.title}
												</Link>
												<p>
													<span>{refName(push.ref)}</span>
													<code>{shortSha(push.sha)}</code>
													<small>{push.actor}</small>
												</p>
											</div>
										</div>
										<ul className="run-branches" aria-label="Workflows">
											{push.runs.map((r) => {
												const rs = runFanState(r);
												return (
													<li key={r.id}>
														<div className={`branch-row ${rs}`}>
															<Link to={`/runs/${r.id}`} className={`branch-main ${rs}`}>
																<b>
																	{r.workflow_name} <small>#{r.run_number}</small>
																</b>
																<RunGlyph run={r} height={22} />
																<span className="branch-state">
																	<StateNode state={rs} size={14} decorative />
																	{STATE_WORD[rs]}
																</span>
																<time>{fmtSecs(runElapsedSeconds(r))}</time>
															</Link>
														</div>
													</li>
												);
											})}
										</ul>
									</li>
								);
							})}
						</ol>
					)}
				</section>
			)}

			{tab === "workflows" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Workflows</h2>
						<span className="section-count">{workflows.length} discovered</span>
					</header>
					{workflows.length === 0 ? (
						<EmptyState
							title="No workflows"
							hint="Run sync to discover .github/workflows in the project source."
						/>
					) : (
						workflows.map((w) => {
							const latest = latestByWf.get(w.id);
							return (
								<div key={w.id} className="border-b border-[var(--line)] last:border-0">
									<div className="wf-list-row">
										<div className="min-w-0 flex-1">
											<div className="flex flex-wrap items-center gap-2">
												<b className={w.disabled ? "text-[var(--faint)]" : ""}>{w.name}</b>
												{w.disabled && <span className="wf-diag">disabled</span>}
												{latest && (
													<Link to={`/runs/${latest.id}`} className="wf-last-link">
														#{latest.run_number} {STATE_WORD[runFanState(latest)]}
													</Link>
												)}
											</div>
											<span className="mono text-xs text-[var(--faint)]">{w.path}</span>
										</div>
										<div className="flex flex-wrap items-center gap-2">
											{w.disabled ? (
												<Button
													size="sm"
													onClick={() => setDisabled.mutate({ id: w.id, disabled: false })}
													disabled={setDisabled.isPending}
												>
													Enable
												</Button>
											) : (
												<>
													<Button
														size="sm"
														onClick={() => trigger.mutate({ wfID: w.id })}
														disabled={trigger.isPending}
													>
														<Play size={12} /> Run
													</Button>
													<Button
														size="sm"
														variant={dispatchWf === w.id ? "primary" : "ghost"}
														onClick={() => setDispatchWf((cur) => (cur === w.id ? null : w.id))}
													>
														<SlidersHorizontal size={12} /> Dispatch
													</Button>
													<Button
														size="sm"
														variant="ghost"
														onClick={() => setDisabled.mutate({ id: w.id, disabled: true })}
														disabled={setDisabled.isPending}
													>
														Disable
													</Button>
												</>
											)}
										</div>
									</div>
									{dispatchWf === w.id && (
										<DispatchPanel
											defaultBranch={project.default_branch || "main"}
											runners={runnersData?.runners ?? []}
											busy={trigger.isPending}
											error={trigger.error?.message}
											onRun={(opts) => trigger.mutate({ wfID: w.id, ...opts })}
											onClose={() => setDispatchWf(null)}
										/>
									)}
								</div>
							);
						})
					)}
				</section>
			)}

			{tab === "environments" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Environments</h2>
						<Link to={`/environments?project=${encodeURIComponent(project.slug)}`} className="btn">
							Manage environments
						</Link>
					</header>
					{(envsData?.environments ?? []).length === 0 ? (
						<p className="fan-empty-inline">
							No environments configured yet. Create one to add approvals, wait timers, or branch
							policies.
						</p>
					) : (
						<div className="proj-sublist">
							{(envsData?.environments ?? []).map((env) => (
								<Link
									key={env.id}
									to={`/environments?project=${encodeURIComponent(project.slug)}`}
									className="proj-subrow"
								>
									<div>
										<b>{env.name}</b>
										<small>
											{env.protected ? "Protected" : "Open"} - {env.required_approvals} approval
											{env.required_approvals === 1 ? "" : "s"}
											{env.wait_minutes > 0 ? ` - ${env.wait_minutes}m wait` : ""}
										</small>
									</div>
									<span>
										{env.branch_policy === "selected"
											? env.branch_patterns.join(", ") || "selected branches"
											: "all branches"}
									</span>
								</Link>
							))}
						</div>
					)}
				</section>
			)}

			{tab === "secrets" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Secrets &amp; Variables</h2>
						<Link to={`/secrets?project=${encodeURIComponent(project.slug)}`} className="btn">
							Manage secrets &amp; vars
						</Link>
					</header>
					<div className="proj-sublist">
						<div className="proj-subrow">
							<div>
								<b>{secretsData?.secrets.length ?? 0} secrets visible in scope</b>
								<small>Includes organization and project-level encrypted secrets.</small>
							</div>
							<span className="mono">
								{(secretsData?.secrets ?? [])
									.slice(0, 4)
									.map((s) => s.name)
									.join(", ") || "none"}
							</span>
						</div>
						<div className="proj-subrow">
							<div>
								<b>{varsData?.vars.length ?? 0} project variables</b>
								<small>Plaintext configuration injected into workflows.</small>
							</div>
							<span className="mono">
								{(varsData?.vars ?? [])
									.slice(0, 4)
									.map((v) => v.name)
									.join(", ") || "none"}
							</span>
						</div>
					</div>
				</section>
			)}

			{tab === "settings" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Project settings</h2>
						<span className="section-count">
							{updateSetting.isPending ? "Saving..." : "Saved automatically"}
						</span>
					</header>
					<div className="grid grid-cols-1 gap-x-8 px-6 py-4 sm:grid-cols-2 lg:grid-cols-3">
						<KV k="Slug" v={project.slug} mono />
						<KV k="Provider" v={project.provider} />
						<KV k="Default branch" v={project.default_branch} mono />
						<KV k="Repo" v={project.repo_url || "-"} mono />
						<KV k="Local path" v={project.local_path || "-"} mono />
						<KV k="Created" v={relTime(project.created_at)} />
						<KV
							k="Icon"
							v={
								<span className="flex flex-wrap items-center gap-2">
									<ProjectTile
										slug={project.slug}
										size={24}
										iconPath={psettings?.icon_path}
										repoFullName={project.repo_full_name}
										defaultBranch={project.default_branch}
										localPath={project.local_path}
									/>
									<input
										key={psettings?.icon_path ?? ""}
										className="h-7 w-44 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-[11px]"
										placeholder="logo.png - path in repo"
										list={`icon-list-${slug}`}
										defaultValue={psettings?.icon_path ?? ""}
										onKeyDown={(e) => {
											if (e.key === "Enter") {
												updateSetting.mutate({
													icon_path: (e.target as HTMLInputElement).value.trim(),
												});
											}
										}}
										onBlur={(e) => {
											if (e.target.value.trim() !== (psettings?.icon_path ?? "")) {
												updateSetting.mutate({ icon_path: e.target.value.trim() });
											}
										}}
									/>
									<datalist id={`icon-list-${slug}`}>
										{(iconScan?.icons ?? []).map((i) => (
											<option key={i} value={i} />
										))}
									</datalist>
									{iconScan && iconScan.icons.length > 0 && (
										<span
											className="text-[10px] text-[var(--faint)]"
											title={iconScan.icons.slice(0, 12).join("\n")}
										>
											{iconScan.icons.length} found
											{!psettings?.icon_path && iconScan.icons[0]
												? ` (auto: ${iconScan.icons[0]})`
												: ""}
										</span>
									)}
								</span>
							}
						/>
						<KV
							k="Self-heal"
							v={
								<select
									className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
									value={psettings?.self_heal ?? "inherit"}
									disabled={updateSetting.isPending}
									onChange={(e) =>
										updateSetting.mutate({
											self_heal: e.target.value as "off" | "approve" | "auto" | "inherit",
										})
									}
								>
									<option value="inherit">inherit</option>
									<option value="off">off</option>
									<option value="auto">auto</option>
									<option value="approve">approve</option>
								</select>
							}
						/>
						<KV
							k="Fork gate"
							v={
								<select
									className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
									value={psettings?.fork_gate ?? "off"}
									disabled={updateSetting.isPending}
									onChange={(e) =>
										updateSetting.mutate({
											fork_gate: e.target.value as "off" | "all" | "first-time",
										})
									}
								>
									<option value="off">off</option>
									<option value="all">all</option>
									<option value="first-time">first-time</option>
								</select>
							}
						/>
						<KV
							k="PR trust"
							v={
								<select
									className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
									value={psettings?.pr_trust ?? "off"}
									disabled={updateSetting.isPending}
									onChange={(e) =>
										updateSetting.mutate({
											pr_trust: e.target.value as "off" | "trusted",
										})
									}
								>
									<option value="off">off - sandboxed</option>
									<option value="trusted">trusted - same-repo PRs get secrets/docker</option>
								</select>
							}
						/>
						<KV
							k="Notify URL"
							v={
								<input
									key={psettings?.notify_url ?? ""}
									className="h-7 w-52 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-[11px]"
									placeholder="inherit org - or 'off'"
									defaultValue={psettings?.notify_url ?? ""}
									onKeyDown={(e) => {
										if (e.key === "Enter") {
											updateSetting.mutate({
												notify_url: (e.target as HTMLInputElement).value.trim(),
											});
										}
									}}
									onBlur={(e) => {
										if (e.target.value.trim() !== (psettings?.notify_url ?? "")) {
											updateSetting.mutate({ notify_url: e.target.value.trim() });
										}
									}}
								/>
							}
						/>
						<KV
							k="Artifact quota"
							v={
								<span className="flex items-center gap-2">
									<input
										key={psettings?.artifact_quota_mb ?? "0"}
										className="h-7 w-28 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-[11px]"
										type="number"
										min={0}
										placeholder="MB - 0 = off"
										defaultValue={psettings?.artifact_quota_mb ?? "0"}
										onKeyDown={(e) => {
											if (e.key === "Enter") {
												updateSetting.mutate({
													artifact_quota_mb:
														parseInt((e.target as HTMLInputElement).value, 10) || 0,
												});
											}
										}}
										onBlur={(e) => {
											const v = parseInt(e.target.value, 10) || 0;
											if (String(v) !== (psettings?.artifact_quota_mb ?? "0")) {
												updateSetting.mutate({ artifact_quota_mb: v });
											}
										}}
									/>
									{psettings?.artifact_bytes != null && (
										<span className="text-[10px] text-[var(--faint)]">
											used {(psettings.artifact_bytes / 1048576).toFixed(1)} MB
										</span>
									)}
								</span>
							}
						/>
						<KV
							k="Job concurrency"
							v={
								<span className="flex items-center gap-2">
									<input
										key={psettings?.max_concurrent_jobs ?? "0"}
										className="h-7 w-28 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-[11px]"
										type="number"
										min={0}
										placeholder="0 = uncapped"
										defaultValue={psettings?.max_concurrent_jobs ?? "0"}
										onKeyDown={(e) => {
											if (e.key === "Enter") {
												updateSetting.mutate({
													max_concurrent_jobs:
														parseInt((e.target as HTMLInputElement).value, 10) || 0,
												});
											}
										}}
										onBlur={(e) => {
											const v = parseInt(e.target.value, 10) || 0;
											if (String(v) !== (psettings?.max_concurrent_jobs ?? "0")) {
												updateSetting.mutate({ max_concurrent_jobs: v });
											}
										}}
									/>
									<span className="text-[10px] text-[var(--faint)]">max in-progress</span>
								</span>
							}
						/>
						<KV
							k="Auto-concurrency"
							v={
								<select
									className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
									value={psettings?.auto_concurrency ?? "inherit"}
									disabled={updateSetting.isPending}
									onChange={(e) =>
										updateSetting.mutate({
											auto_concurrency: e.target.value as "inherit" | "on" | "off",
										})
									}
								>
									<option value="inherit">inherit org</option>
									<option value="on">on - cancel superseded</option>
									<option value="off">off</option>
								</select>
							}
						/>
						<KV
							k="Transient retries"
							v={
								<select
									className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
									value={psettings?.max_transient_retries ?? "inherit"}
									disabled={updateSetting.isPending}
									onChange={(e) => updateSetting.mutate({ max_transient_retries: e.target.value })}
								>
									<option value="inherit">inherit org</option>
									{[0, 1, 2, 3, 5].map((n) => (
										<option key={n} value={String(n)}>
											{n === 0 ? "0 (off)" : String(n)}
										</option>
									))}
								</select>
							}
						/>
						<KV
							k="Prime workflow"
							v={
								<span className="flex flex-wrap items-center gap-2">
									<select
										className="max-w-44 rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
										value={psettings?.prime_workflow ?? ""}
										disabled={updateSetting.isPending}
										onChange={(e) => updateSetting.mutate({ prime_workflow: e.target.value })}
									>
										<option value="">off</option>
										{workflows.map((w) => (
											<option key={w.id} value={w.path}>
												{w.name}
											</option>
										))}
									</select>
									{psettings?.prime_workflow && (
										<select
											className="rounded border border-[var(--line)] bg-transparent px-2 py-0.5 text-xs"
											aria-label="Auto-prime new runners"
											value={psettings?.prime_auto ?? "off"}
											disabled={updateSetting.isPending}
											onChange={(e) =>
												updateSetting.mutate({
													prime_auto: e.target.value as "off" | "on",
												})
											}
										>
											<option value="off">manual</option>
											<option value="on">auto-prime</option>
										</select>
									)}
								</span>
							}
						/>
					</div>
				</section>
			)}
		</div>
	);
}

function DispatchPanel({
	defaultBranch,
	runners,
	busy,
	error,
	onRun,
	onClose,
}: {
	defaultBranch: string;
	runners: Runner[];
	busy: boolean;
	error?: string;
	onRun: (opts: {
		ref?: string;
		each_runner?: boolean;
		runners?: string[];
		split?: number;
		split_auto?: boolean;
	}) => void;
	onClose: () => void;
}) {
	const [ref, setRef] = useState(defaultBranch);
	const [targetMode, setTargetMode] = useState<"auto" | "each" | "selected">("auto");
	const [picked, setPicked] = useState<Set<string>>(new Set());
	const [splitMode, setSplitMode] = useState<"default" | "auto" | "fixed">("default");
	const [splitCount, setSplitCount] = useState(3);
	const onlineRunners = useMemo(() => runners.filter((r) => r.status === "online"), [runners]);

	const toggleRunner = (name: string) =>
		setPicked((prev) => {
			const next = new Set(prev);
			if (next.has(name)) next.delete(name);
			else next.add(name);
			return next;
		});

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		onRun({
			ref: ref.trim()
				? ref.trim().startsWith("refs/")
					? ref.trim()
					: `refs/heads/${ref.trim()}`
				: undefined,
			each_runner: targetMode === "each",
			runners: targetMode === "selected" ? [...picked] : undefined,
			split_auto: splitMode === "auto",
			split: splitMode === "fixed" ? Math.max(2, Math.min(16, splitCount)) : undefined,
		});
	};

	return (
		<form onSubmit={submit} className="dispatch-box">
			<div className="flex flex-wrap items-center gap-3">
				<label className="flex items-center gap-2 text-xs text-[var(--dim)]">
					<span>Branch / ref</span>
					<Input
						value={ref}
						onChange={(e) => setRef(e.target.value)}
						placeholder={defaultBranch}
						className="h-8 w-40 font-mono text-xs"
					/>
				</label>
				<label className="flex items-center gap-2 text-xs text-[var(--dim)]">
					<span>Placement</span>
					<select
						className="fsel"
						value={targetMode}
						onChange={(e) => setTargetMode(e.target.value as "auto" | "each" | "selected")}
					>
						<option value="auto">Auto-assign best runner</option>
						<option value="each">Multi-run on every online runner ({onlineRunners.length})</option>
						<option value="selected">Target specific runners...</option>
					</select>
				</label>
				<label className="flex items-center gap-2 text-xs text-[var(--dim)]">
					<span>Sharding</span>
					<select
						className="fsel"
						value={splitMode}
						onChange={(e) => setSplitMode(e.target.value as "default" | "auto" | "fixed")}
					>
						<option value="default">Workflow default</option>
						<option value="auto">Auto-split across fleet slots</option>
						<option value="fixed">Fixed shard count</option>
					</select>
				</label>
				{splitMode === "fixed" && (
					<Input
						type="number"
						min={2}
						max={16}
						value={splitCount}
						onChange={(e) => setSplitCount(parseInt(e.target.value, 10) || 2)}
						className="h-8 w-20 font-mono text-xs"
						aria-label="Shard count"
					/>
				)}
			</div>

			{targetMode === "selected" && (
				<div className="mt-2.5 flex flex-wrap items-center gap-2">
					{runners.length === 0 ? (
						<span className="text-xs text-[var(--faint)]">No runners enrolled.</span>
					) : (
						runners.map((r) => (
							<label
								key={r.id}
								className="rpill cursor-pointer select-none"
								style={
									picked.has(r.name)
										? { borderColor: "var(--ink)", color: "var(--ink)" }
										: undefined
								}
							>
								<input
									type="checkbox"
									checked={picked.has(r.name)}
									onChange={() => toggleRunner(r.name)}
								/>
								{r.name}
								<span className="text-[10px] text-[var(--faint)]">({r.status})</span>
							</label>
						))
					)}
				</div>
			)}

			<div className="mt-3 flex flex-wrap items-center gap-2">
				<Button
					type="submit"
					size="sm"
					variant="primary"
					disabled={busy || (targetMode === "selected" && picked.size === 0)}
				>
					<Play size={12} /> {busy ? "Dispatching..." : "Dispatch run"}
				</Button>
				<Button type="button" size="sm" variant="ghost" onClick={onClose}>
					Cancel
				</Button>
				{error && <span className="text-xs text-[var(--err)]">{error}</span>}
			</div>
		</form>
	);
}

function SyncResult({
	result,
}: {
	result: {
		sha: string;
		workflows: {
			path: string;
			valid: boolean;
			diagnostics: { level: string; message: string }[] | null;
		}[];
	};
}) {
	return (
		<div className="sheet mb-4 p-5">
			<div className="mb-2 text-xs text-[var(--faint)]">
				Synced at <span className="mono">{result.sha.slice(0, 8)}</span>
			</div>
			{result.workflows.map((w) => (
				<div key={w.path} className="text-xs">
					<span className={w.valid ? "text-[var(--ink)]" : "text-[var(--err)]"}>
						{w.valid ? "valid" : "invalid"}
					</span>
					<span className="mono ml-2 text-[var(--dim)]">{w.path}</span>
					{(w.diagnostics ?? []).map((d, i) => (
						<div key={i} className="ml-4 text-[var(--warn)]">
							{d.level}: {d.message}
						</div>
					))}
				</div>
			))}
		</div>
	);
}
