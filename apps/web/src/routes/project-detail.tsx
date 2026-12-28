import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState, type FormEvent } from "react";
import { Link, useNavigate, useOutletContext, useSearchParams } from "react-router-dom";
import { Play, Workflow } from "lucide-react";
import { WRITE_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { runFanState } from "../lib/fan-adapter";
import { bytes, relTime, seconds } from "../lib/format";
import type {
	Project,
	ProjectSettings as ProjectSettingsRead,
	ProjectSettingsWrite,
	Run,
	Runner,
} from "../lib/types";
import { useRunDetails } from "../lib/use-run-details";
import type { ShellContext } from "../components/layout";
import { Dialog } from "../components/fan/dialog";
import { Ribbon } from "../components/fan/graph";
import { ProjectTile, StateNode, STATE_WORD } from "../components/fan/marks";
import { CommitInput, Setting } from "../components/fan/setting";
import { Branch, Leaf, Tree } from "../components/fan/tree";
import { useWires, Wires } from "../components/fan/wires";
import { InvitesCard } from "../components/projects/invites";
import { RunChart } from "../components/projects/run-chart";
import { drawTrunk, RunRow } from "../components/runs/run-row";
import { Button, EmptyState, Input, Spinner } from "../components/ui";

type DetailTab = "runs" | "workflows" | "environments" | "secrets" | "invites" | "settings";

interface SyncOutcome {
	sha: string;
	workflows: {
		path: string;
		valid: boolean;
		diagnostics: { level: string; message: string }[] | null;
	}[];
}

export function ProjectDetailPage({ slug }: { slug: string }) {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const [params, setParams] = useSearchParams();
	const { openRun, pollMs } = useOutletContext<ShellContext>();
	const rawTab = params.get("tab") as DetailTab | null;
	const availableTabs: DetailTab[] = canAdmin
		? ["runs", "workflows", "environments", "secrets", "invites", "settings"]
		: ["runs", "workflows", "environments", "secrets", "settings"];
	const tab: DetailTab = rawTab && availableTabs.includes(rawTab) ? rawTab : "runs";
	const setTab = (next: DetailTab) => {
		const copy = new URLSearchParams(params);
		if (next === "runs") copy.delete("tab");
		else copy.set("tab", next);
		setParams(copy, { replace: true });
	};

	const { data, isLoading, error, refetch } = useQuery({
		queryKey: ["project", slug],
		queryFn: async () =>
			unwrap(await client.GET("/projects/{project}", { params: { path: { project: slug } } })),
	});
	const { data: psettings } = useQuery({
		queryKey: ["project-settings", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/settings", {
					params: { path: { project: slug } },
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
					params: { path: { project: slug } },
				}),
			),
		staleTime: 60_000,
	});
	const { data: runsData } = useQuery({
		queryKey: ["runs", "project", slug, "detail"],
		queryFn: async () =>
			unwrap(
				await client.GET("/runs", {
					params: { query: { project: slug, limit: 60 } },
				}),
			),
		refetchInterval: pollMs(8000),
	});
	const { data: envsData } = useQuery({
		queryKey: ["environments", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/environments", {
					params: { path: { project: slug } },
				}),
			),
		enabled: tab === "environments",
	});
	const { data: secretsData } = useQuery({
		queryKey: ["secrets", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/secrets", {
					params: { query: { project: slug } },
				}),
			),
		enabled: tab === "secrets",
	});
	const { data: varsData } = useQuery({
		queryKey: ["vars", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/vars", {
					params: { query: { project: slug } },
				}),
			),
		enabled: tab === "secrets",
	});

	const updateSetting = useMutation({
		mutationFn: async (body: ProjectSettingsWrite) =>
			unwrap(
				await client.PUT("/projects/{project}/settings", {
					params: { path: { project: slug } },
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
					params: { path: { project: slug } },
				}),
			),
		onSuccess: () => {
			refetch();
			qc.invalidateQueries({ queryKey: ["projects"] });
		},
	});
	const [deleteOpen, setDeleteOpen] = useState(false);
	const archive = useMutation({
		mutationFn: async (archived: boolean) =>
			unwrap(
				await client.PATCH("/projects/{project}", {
					params: { path: { project: slug } },
					body: { archived },
				}),
			),
		onSuccess: () => {
			void refetch();
			void qc.invalidateQueries({ queryKey: ["projects"] });
		},
	});
	const remove = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.DELETE("/projects/{project}", {
					params: { path: { project: slug } },
				}),
			),
		onSuccess: () => {
			setDeleteOpen(false);
			void qc.invalidateQueries({ queryKey: ["projects"] });
			nav("/projects");
		},
	});
	const { data: impact, isLoading: impactLoading } = useQuery({
		queryKey: ["project-delete-impact", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/delete-impact", {
					params: { path: { project: slug } },
				}),
			),
		enabled: canAdmin && deleteOpen,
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
					params: { path: { project: slug, workflowID: args.wfID } },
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
					params: { path: { project: slug, workflowID: v.id } },
					body: { disabled: v.disabled },
				}),
			),
		onSuccess: () => refetch(),
	});

	const runs = useMemo(() => runsData?.runs ?? [], [runsData]);
	const detailRuns = useMemo(() => runs.slice(0, 24), [runs]);
	const details = useRunDetails(detailRuns);
	const [openRow, setOpenRow] = useState<string | null>(null);
	const [ref, strokes] = useWires<HTMLDivElement>(drawTrunk);
	const jobsOf = (id: string) => details[detailRuns.findIndex((r) => r.id === id)]?.data?.jobs;
	const counts = runsData?.counts;
	const latestByWf = useMemo(() => {
		const m = new Map<string, Run>();
		for (const r of runs) {
			if (!m.has(r.workflow_id)) m.set(r.workflow_id, r);
		}
		return m;
	}, [runs]);

	const syncResult = sync.data as SyncOutcome | undefined;
	const diagByPath = new Map(
		(syncResult?.workflows ?? []).map((w) => [
			w.path,
			{ valid: w.valid, notes: w.diagnostics ?? [] },
		]),
	);

	if (isLoading) return <Spinner />;
	if (!data)
		return (
			<div className="pg">
				<EmptyState
					title="Project not found"
					hint={error?.message}
					action={
						<Link className="btn up" to="/projects">
							All projects
						</Link>
					}
				/>
			</div>
		);
	const { project, workflows } = data;
	const rate = counts?.completed
		? Math.round(((counts.success ?? 0) / counts.completed) * 100)
		: null;
	const median = counts?.median_seconds || null;
	const totalRuns = counts?.all ?? runsData?.total ?? 0;
	const fails = Math.max(0, (counts?.completed ?? 0) - (counts?.success ?? 0));
	const tabs: [DetailTab, string][] = [
		["runs", "Runs"],
		["workflows", "Workflows"],
		["environments", "Environments"],
		["secrets", "Secrets and variables"],
		...(canAdmin ? ([["invites", "Invites"]] as [DetailTab, string][]) : []),
		["settings", "Settings"],
	];
	const here = `?project=${encodeURIComponent(project.slug)}`;

	return (
		<div className="pg">
			<Link to="/projects" className="back">
				All projects
			</Link>
			<header className="ph">
				<div className="ph-id">
					<ProjectTile
						slug={project.slug}
						size={76}
						iconPath={psettings?.icon_path}
						repoFullName={project.repo_full_name}
						defaultBranch={project.default_branch}
						localPath={project.local_path}
					/>
					<div>
						<h1>{project.name}</h1>
						<p>
							{project.repo_url ? (
								<a className="lnk" href={project.repo_url} target="_blank" rel="noreferrer">
									{project.repo_full_name || project.repo_url}
								</a>
							) : (
								project.repo_full_name || project.local_path || project.slug
							)}{" "}
							on {project.default_branch || "main"}
						</p>
					</div>
				</div>
				<div className="pha">
					<Button
						onClick={() => sync.mutate()}
						disabled={sync.isPending || !canWrite}
						title={canWrite ? "Read the workflow files again" : WRITE_ONLY_TITLE}
					>
						{sync.isPending ? "Syncing..." : "Sync workflows"}
					</Button>
					{canAdmin && (
						<Button onClick={() => archive.mutate(!project.archived)} disabled={archive.isPending}>
							{archive.isPending
								? "Saving..."
								: project.archived
									? "Unarchive project"
									: "Archive project"}
						</Button>
					)}
					{canAdmin && (
						<Button variant="danger" onClick={() => setDeleteOpen(true)}>
							Delete project
						</Button>
					)}
					<Button
						variant="primary"
						onClick={() => openRun(project.slug)}
						disabled={!canWrite || project.archived}
						title={
							project.archived
								? "Archived projects refuse new runs until unarchived"
								: canWrite
									? undefined
									: WRITE_ONLY_TITLE
						}
					>
						Run a workflow
					</Button>
				</div>
			</header>
			{project.archived && (
				<p className="form-err" role="status">
					This project is archived. New runs are refused until you unarchive it.
				</p>
			)}
			{syncResult && <SyncResult result={syncResult} />}
			{(sync.error ?? archive.error ?? remove.error) && (
				<p className="form-err" role="alert">
					{(sync.error ?? archive.error ?? remove.error)!.message}
				</p>
			)}
			{deleteOpen && (
				<Dialog title={`Delete project ${project.slug}?`} onClose={() => setDeleteOpen(false)}>
					<p>
						This permanently deletes the project, its workflows and versions, runs, jobs, steps,
						artifacts, cache, secrets, variables, environments, deployments, invites and blob
						objects. It cannot be undone.
					</p>
					{impactLoading || !impact ? (
						<Spinner />
					) : (
						<p role="status">
							{impact.runs} run(s) ({impact.active_runs} active), {impact.jobs} job(s),{" "}
							{impact.workflows} workflow(s), {impact.secrets} secret(s), {impact.vars} var(s),{" "}
							{impact.environments} environment(s), {impact.deployments} deployment(s),{" "}
							{impact.invites} invite(s), {impact.artifacts} artifact(s) (
							{bytes(impact.artifact_bytes)}), {impact.cache_entries} cache entr
							{impact.cache_entries === 1 ? "y" : "ies"} ({bytes(impact.cache_bytes)}),{" "}
							{impact.source_bundles} source bundle(s) and {impact.blob_refs} blob reference(s).
						</p>
					)}
					<div className="acts dialog-acts">
						<Button
							variant="danger"
							disabled={remove.isPending || !impact}
							onClick={() => remove.mutate()}
						>
							{remove.isPending ? "Deleting..." : "Delete project"}
						</Button>
						<Button onClick={() => setDeleteOpen(false)}>Cancel</Button>
					</div>
				</Dialog>
			)}

			<div className="chips tabs" role="tablist" aria-label="Project sections">
				{tabs.map(([id, label]) => (
					<button
						key={id}
						type="button"
						role="tab"
						aria-selected={tab === id}
						className="chip"
						onClick={() => setTab(id)}
					>
						{label}
					</button>
				))}
			</div>

			{tab === "runs" &&
				(runs.length === 0 ? (
					runsData && (
						<EmptyState
							title="No runs yet"
							hint="Push to the repository, or run a workflow yourself."
						/>
					)
				) : (
					<>
						<RunChart runs={runs.slice(0, 60)} median={median}>
							<dl className="figures">
								{rate != null && (
									<div>
										<dt>pass rate</dt>
										<dd>{rate}%</dd>
									</div>
								)}
								{median != null && (
									<div>
										<dt>typical run</dt>
										<dd>{seconds(median)}</dd>
									</div>
								)}
								<div>
									<dt>failed</dt>
									<dd>
										{fails} <small>of {totalRuns}</small>
									</dd>
								</div>
							</dl>
						</RunChart>
						<div className="trunk" ref={ref}>
							<Wires strokes={strokes} />
							<i data-trunk aria-hidden="true" />
							<ul>
								{runs.slice(0, 15).map((r) => (
									<RunRow
										key={r.id}
										run={r}
										jobs={jobsOf(r.id)}
										open={r.id === openRow}
										onToggle={() => setOpenRow((o) => (o === r.id ? null : r.id))}
										inProject
									/>
								))}
							</ul>
						</div>
						{totalRuns > 15 && (
							<Link to={`/runs${here}`} className="btn up more">
								See all {totalRuns} runs
							</Link>
						)}
					</>
				))}

			{tab === "workflows" &&
				(workflows.length === 0 ? (
					<EmptyState
						title="No workflows"
						hint="KERN found nothing in .github/workflows. Add a workflow file, then sync."
					/>
				) : (
					<Tree cols="minmax(0,1fr) minmax(0,310px) 350px">
						<Branch
							icon={<Workflow />}
							title={`${workflows.length} ${workflows.length === 1 ? "workflow" : "workflows"}`}
						>
							{workflows.map((w) => {
								const latest = latestByWf.get(w.id);
								const jobs = latest && jobsOf(latest.id);
								const diag = diagByPath.get(w.path);
								const notes = diag?.notes.length ?? w.diagnostics?.length ?? 0;
								return (
									<Leaf
										key={w.id}
										tone={diag && !diag.valid ? "failed" : undefined}
										more={
											dispatchWf === w.id && (
												<DispatchPanel
													defaultBranch={project.default_branch || "main"}
													runners={runnersData?.runners ?? []}
													busy={trigger.isPending}
													error={trigger.error?.message}
													onRun={(opts) => trigger.mutate({ wfID: w.id, ...opts })}
													onClose={() => setDispatchWf(null)}
												/>
											)
										}
									>
										<div>
											<b>{w.name}</b>
											<small>
												<code>{w.path}</code>
												{w.disabled
													? ", disabled"
													: diag && !diag.valid
														? ", invalid"
														: notes > 0
															? `, ${notes} ${notes === 1 ? "warning" : "warnings"}`
															: ""}
											</small>
										</div>
										{latest ? (
											<Link to={`/runs/${latest.id}`} className="wf-last">
												<StateNode state={runFanState(latest, jobs)} size={24} decorative />
												<span>
													{STATE_WORD[runFanState(latest, jobs)]} {relTime(latest.created_at)}
												</span>
												{jobs && <Ribbon jobs={jobs} width={90} />}
											</Link>
										) : (
											<span>Never ran</span>
										)}
										<div className="acts">
											<Button
												onClick={() => setDisabled.mutate({ id: w.id, disabled: !w.disabled })}
												disabled={setDisabled.isPending || !canWrite}
												title={canWrite ? undefined : WRITE_ONLY_TITLE}
											>
												{w.disabled ? "Enable" : "Disable"}
											</Button>
											{!w.disabled && (
												<>
													<Button
														aria-expanded={dispatchWf === w.id}
														onClick={() => setDispatchWf((cur) => (cur === w.id ? null : w.id))}
														disabled={!canWrite}
														title={canWrite ? undefined : WRITE_ONLY_TITLE}
													>
														Run with options
													</Button>
													<Button
														onClick={() => trigger.mutate({ wfID: w.id })}
														disabled={trigger.isPending || !canWrite}
														title={canWrite ? undefined : WRITE_ONLY_TITLE}
														aria-label={`Run ${w.name}`}
													>
														<Play size={14} aria-hidden="true" />
														Run
													</Button>
												</>
											)}
										</div>
									</Leaf>
								);
							})}
						</Branch>
					</Tree>
				))}

			{tab === "environments" &&
				((envsData?.environments ?? []).length === 0 ? (
					envsData && (
						<EmptyState
							title="No environments"
							hint="An environment holds a deploy until someone approves it, a timer runs out or the branch is allowed."
							action={
								<Link to={`/environments${here}`} className="btn up">
									Set up environments
								</Link>
							}
						/>
					)
				) : (
					<ul className="rows">
						{(envsData?.environments ?? []).map((env) => (
							<li key={env.id}>
								<span className={`nd s ${env.protected ? "approval" : "off"}`} aria-hidden="true" />
								<div>
									<b>{env.name}</b>
									<small>
										{env.required_approvals > 0
											? `Needs ${env.required_approvals} approval${env.required_approvals === 1 ? "" : "s"}`
											: "Deploys without approval"}
										{env.wait_minutes > 0 ? `, waits ${env.wait_minutes} min` : ""}
									</small>
								</div>
								<span>
									{env.branch_policy === "selected"
										? env.branch_patterns.join(", ") || "Selected branches"
										: "Any branch"}
								</span>
								<Link to={`/environments${here}`} className="btn sm">
									Open
								</Link>
							</li>
						))}
					</ul>
				))}

			{tab === "secrets" && (
				<ul className="rows">
					{(
						[
							[
								"secrets",
								secretsData?.secrets,
								"Encrypted, from this project and the organization",
							],
							["variables", varsData?.vars, "Plain text, passed to every workflow"],
						] as const
					).map(([kind, list, hint]) => (
						<li key={kind}>
							<span className={`nd s ${list?.length ? "done" : "off"}`} aria-hidden="true" />
							<div>
								<b>
									{list?.length ?? 0} {kind}
								</b>
								<small>{hint}</small>
							</div>
							<code>
								{(list ?? [])
									.slice(0, 4)
									.map((s) => s.name)
									.join(", ")}
							</code>
							<Link to={`/secrets${here}`} className="btn sm">
								Manage {kind}
							</Link>
						</li>
					))}
				</ul>
			)}

			{tab === "invites" && canAdmin && <InvitesCard slug={project.slug} />}

			{tab === "settings" && (
				<ProjectSettings
					project={project}
					workflows={workflows}
					settings={psettings}
					icons={iconScan?.icons ?? []}
					locked={!canAdmin}
					saving={updateSetting.isPending}
					error={updateSetting.error?.message}
					save={(body) => updateSetting.mutate(body)}
				/>
			)}
		</div>
	);
}

function ProjectSettings({
	project,
	workflows,
	settings: s,
	icons,
	locked,
	saving,
	error,
	save,
}: {
	project: Project;
	workflows: { id: string; path: string; name: string }[];
	settings?: ProjectSettingsRead;
	icons: string[];
	locked: boolean;
	saving: boolean;
	error?: string;
	save: (body: ProjectSettingsWrite) => void;
}) {
	const pick = <K extends keyof ProjectSettingsWrite>(
		key: K,
		label: string,
		value: string,
		options: [string, string][],
	) => (
		<select
			className="fsel"
			aria-label={label}
			value={value}
			disabled={saving || locked}
			// SAFETY: the options below are the values the API accepts for this key.
			onChange={(e) => save({ [key]: e.target.value } as ProjectSettingsWrite)}
		>
			{options.map(([v, text]) => (
				<option key={v} value={v}>
					{text}
				</option>
			))}
		</select>
	);
	return (
		<section className="panel pad">
			<header className="sec-head">
				<h2 className="sec">Project settings</h2>
				<span className="mute" role="status">
					{saving
						? "Saving..."
						: locked
							? "Read-only. Only an admin can change these."
							: "Saved as you change them"}
				</span>
			</header>
			{error && (
				<p className="form-err" role="alert">
					{error}
				</p>
			)}
			<Setting
				label="Icon"
				hint={
					icons.length > 0
						? `${icons.length} images found in the repository${!s?.icon_path ? `, using ${icons[0]}` : ""}`
						: "Path of an image in the repository"
				}
			>
				<ProjectTile
					slug={project.slug}
					size={40}
					iconPath={s?.icon_path}
					repoFullName={project.repo_full_name}
					defaultBranch={project.default_branch}
					localPath={project.local_path}
				/>
				<CommitInput
					label="Icon"
					placeholder="logo.png"
					list="project-icons"
					value={s?.icon_path ?? ""}
					disabled={locked}
					onCommit={(icon_path) => save({ icon_path })}
				/>
				<datalist id="project-icons">
					{icons.map((i) => (
						<option key={i} value={i} />
					))}
				</datalist>
			</Setting>
			<Setting label="Self-heal" hint="Let KERN try a fix when a run fails">
				{pick("self_heal", "Self-heal", s?.self_heal ?? "inherit", [
					["inherit", "Same as the organization"],
					["off", "Off"],
					["approve", "Ask before each fix"],
					["auto", "Fix on its own"],
				])}
			</Setting>
			<Setting label="Fork gate" hint="Hold pull requests from forks until someone approves">
				{pick("fork_gate", "Fork gate", s?.fork_gate ?? "off", [
					["off", "Never hold"],
					["first-time", "First-time contributors"],
					["all", "Every fork"],
				])}
			</Setting>
			<Setting
				label="Pull request trust"
				hint="Trusted pull requests from this repository get secrets and Docker"
			>
				{pick("pr_trust", "Pull request trust", s?.pr_trust ?? "off", [
					["off", "Sandboxed"],
					["trusted", "Trusted"],
				])}
			</Setting>
			<Setting label="Newer push cancels older runs">
				{pick(
					"auto_concurrency",
					"Newer push cancels older runs",
					s?.auto_concurrency ?? "inherit",
					[
						["inherit", "Same as the organization"],
						["on", "On"],
						["off", "Off"],
					],
				)}
			</Setting>
			<Setting label="Retries" hint="When a job fails for a passing reason, such as the network">
				{pick("max_transient_retries", "Retries", s?.max_transient_retries ?? "inherit", [
					["inherit", "Same as the organization"],
					["0", "Never retry"],
					...[1, 2, 3, 5].map((n): [string, string] => [
						String(n),
						n === 1 ? "Once" : `${n} times`,
					]),
				])}
			</Setting>
			<Setting label="Jobs at once" hint="0 means no limit">
				<CommitInput
					label="Jobs at once"
					type="number"
					min={0}
					className="num"
					value={String(s?.max_concurrent_jobs || "0")}
					disabled={locked}
					onCommit={(v) => save({ max_concurrent_jobs: parseInt(v, 10) || 0 })}
				/>
			</Setting>
			<Setting
				label="Artifact limit"
				hint={
					s?.artifact_bytes != null
						? `${bytes(s.artifact_bytes)} used. 0 means no limit`
						: "0 means no limit"
				}
			>
				<CommitInput
					label="Artifact limit in MB"
					type="number"
					min={0}
					className="num"
					value={String(s?.artifact_quota_mb || "0")}
					disabled={locked}
					onCommit={(v) => save({ artifact_quota_mb: parseInt(v, 10) || 0 })}
				/>
				<span className="mute">MB</span>
			</Setting>
			<Setting label="Notify address" hint="Empty uses the organization's. Type off to stop">
				<CommitInput
					label="Notify address"
					placeholder="https://"
					value={s?.notify_url ?? ""}
					disabled={locked}
					onCommit={(notify_url) => save({ notify_url })}
				/>
			</Setting>
			<Setting label="Warm-up workflow" hint="Fills a machine's cache before it takes real jobs">
				{pick("prime_workflow", "Warm-up workflow", s?.prime_workflow ?? "", [
					["", "None"],
					...workflows.map((w): [string, string] => [w.path, w.name]),
				])}
				{s?.prime_workflow &&
					pick("prime_auto", "Warm up new machines", s?.prime_auto ?? "off", [
						["off", "Only when asked"],
						["on", "On every new machine"],
					])}
			</Setting>
			<dl className="defs">
				<div>
					<dt>Short name</dt>
					<dd>
						<code>{project.slug}</code>
					</dd>
				</div>
				<div>
					<dt>Provider</dt>
					<dd>{project.provider}</dd>
				</div>
				{project.local_path && (
					<div>
						<dt>Path on this server</dt>
						<dd>
							<code>{project.local_path}</code>
						</dd>
					</div>
				)}
				<div>
					<dt>Added</dt>
					<dd>{relTime(project.created_at)}</dd>
				</div>
			</dl>
		</section>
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
		<form onSubmit={submit} className="fan-form">
			<div className="form-grid">
				<label className="field">
					Branch or tag
					<Input value={ref} onChange={(e) => setRef(e.target.value)} placeholder={defaultBranch} />
				</label>
				<label className="field">
					Machines
					<select
						className="fsel"
						value={targetMode}
						onChange={(e) => setTargetMode(e.target.value as "auto" | "each" | "selected")}
					>
						<option value="auto">Any free machine</option>
						<option value="each">Once on every online machine ({onlineRunners.length})</option>
						<option value="selected">The ones I pick</option>
					</select>
				</label>
				<label className="field">
					Split tests
					<select
						className="fsel"
						value={splitMode}
						onChange={(e) => setSplitMode(e.target.value as "default" | "auto" | "fixed")}
					>
						<option value="default">As the workflow says</option>
						<option value="auto">Over all free slots</option>
						<option value="fixed">Into a fixed number</option>
					</select>
				</label>
				{splitMode === "fixed" && (
					<label className="field">
						Parts
						<Input
							type="number"
							min={2}
							max={16}
							value={splitCount}
							onChange={(e) => setSplitCount(parseInt(e.target.value, 10) || 2)}
						/>
					</label>
				)}
			</div>
			{targetMode === "selected" && (
				<fieldset className="picks">
					<legend>Machines</legend>
					{runners.length === 0 && <span className="mute">No machines yet.</span>}
					{runners.map((r) => (
						<label key={r.id}>
							<input
								type="checkbox"
								checked={picked.has(r.name)}
								onChange={() => toggleRunner(r.name)}
							/>
							{r.name}
							{r.status !== "online" && <small>{r.status}</small>}
						</label>
					))}
				</fieldset>
			)}
			{error && (
				<p className="form-err" role="alert">
					{error}
				</p>
			)}
			<div className="acts">
				<Button
					type="submit"
					variant="primary"
					disabled={busy || (targetMode === "selected" && picked.size === 0)}
				>
					{busy ? "Starting..." : "Start run"}
				</Button>
				<Button type="button" onClick={onClose}>
					Cancel
				</Button>
			</div>
		</form>
	);
}

function SyncResult({ result }: { result: SyncOutcome }) {
	const noted = result.workflows.filter((w) => !w.valid || (w.diagnostics ?? []).length > 0);
	return (
		<section className="panel pad sync" role="status">
			<b>
				Read {result.workflows.length} {result.workflows.length === 1 ? "workflow" : "workflows"} at{" "}
				<code>{result.sha.slice(0, 8)}</code>
				{noted.length === 0 && ". All are valid."}
			</b>
			{noted.map((w) => (
				<div key={w.path}>
					<code>{w.path}</code> {w.valid ? "works, with warnings" : "is not valid"}
					<ul>
						{(w.diagnostics ?? []).map((d, i) => (
							<li key={i} className={d.level === "error" ? "form-err" : "warn-text"}>
								{d.message}
							</li>
						))}
					</ul>
				</div>
			))}
		</section>
	);
}
