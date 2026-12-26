import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState, type FormEvent } from "react";
import { Link, useNavigate, useOutletContext, useParams, useSearchParams } from "react-router-dom";
import {
	FolderGit2,
	GitBranch,
	Play,
	Plus,
	RefreshCw,
	Search,
	SlidersHorizontal,
} from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { connectGitHubApp } from "../lib/github";
import type {
	Invite,
	InviteCreateResponse,
	Job,
	Project,
	ProjectSummary,
	ProjectSettingsWrite,
	Run,
	Runner,
} from "../lib/types";
import { useWide } from "../lib/use-wide";
import { CopyButton, Dialog } from "../components/fan/dialog";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../lib/use-run-details";
import { ProjectTile, RunGlyph, STATE_WORD } from "../components/fan/marks";
import { RunChart } from "../components/projects/run-chart";
import { LedgerPush } from "../components/runs/ledger";
import { groupRunsByPush, runFanState, type FanState } from "../lib/fan-adapter";
import { Button, Card, CardHeader, EmptyState, Input, KV, Spinner } from "../components/ui";
import { relTime, seconds } from "../lib/format";

type PortfolioFilter = "all" | "active" | "broken" | "quiet";
type PortfolioSort = "activity" | "pass_rate" | "name" | "runs";
type DetailTab = "pushes" | "workflows" | "environments" | "secrets" | "invites" | "settings";
type InviteProfile = "viewer" | "contributor" | "maintainer";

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

// InvitesCard creates single-use, GitHub-verified contributor links and
// lists their lifecycle. Admin role plus admin token scope is enforced by the
// caller; the mutation still relies on the server's scope checks.
export function InvitesCard({ slug }: { slug: string }) {
	const qc = useQueryClient();
	const [created, setCreated] = useState<InviteCreateResponse | null>(null);
	const [revokeTarget, setRevokeTarget] = useState<Invite | null>(null);

	const { data, isLoading, error } = useQuery({
		queryKey: ["invites", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/invites", {
					params: { path: { project: slug } },
				}),
			),
	});
	const create = useMutation({
		mutationFn: async (body: {
			profile: InviteProfile;
			pull_request: number;
			github_login: string;
			token_ttl: string;
			invite_ttl: string;
			max_concurrent_jobs: number;
		}) =>
			unwrap(
				await client.POST("/projects/{project}/invites", {
					params: { path: { project: slug } },
					body,
				}),
			),
		onSuccess: (res) => {
			setCreated(res);
			qc.invalidateQueries({ queryKey: ["invites", slug] });
		},
	});
	const revoke = useMutation({
		mutationFn: async (id: string) =>
			unwrap(
				await client.DELETE("/projects/{project}/invites/{id}", {
					params: { path: { project: slug, id } },
				}),
			),
		onSuccess: () => {
			setRevokeTarget(null);
			qc.invalidateQueries({ queryKey: ["invites", slug] });
		},
	});

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			profile: (String(fd.get("profile") ?? "contributor") || "contributor") as InviteProfile,
			pull_request: Math.max(0, Number(fd.get("pull_request") ?? 0) || 0),
			github_login: String(fd.get("github_login") ?? "")
				.trim()
				.replace(/^@/, ""),
			invite_ttl: String(fd.get("invite_ttl") ?? "168h"),
			token_ttl: String(fd.get("token_ttl") ?? "72h"),
			max_concurrent_jobs: Math.min(
				8,
				Math.max(1, Number(fd.get("max_concurrent_jobs") ?? 1) || 1),
			),
		});
	};

	const invites = data?.invites ?? [];
	const stateClass: Record<string, string> = {
		pending: "warn",
		claimed: "ok",
		revoked: "err",
		expired: "",
	};
	return (
		<Card className="mb-4">
			<CardHeader
				title="Contributor invites"
				sub="Single-use GitHub-verified access to one project or pull request"
			/>
			<form
				onSubmit={submit}
				className="flex flex-wrap items-end gap-2 border-b border-[var(--line)] px-4 py-3"
			>
				<label className="field">
					GitHub login
					<Input name="github_login" placeholder="octocat (optional with PR #)" className="w-52" />
				</label>
				<label className="field">
					PR #
					<Input name="pull_request" type="number" min={0} placeholder="120" className="w-24" />
				</label>
				<label className="field">
					Profile
					<select name="profile" defaultValue="contributor" className="fsel">
						<option value="viewer">viewer - read only</option>
						<option value="contributor">contributor - read/write (PR only)</option>
						<option value="maintainer">maintainer - project-wide</option>
					</select>
				</label>
				<label className="field">
					Invite TTL
					<select name="invite_ttl" defaultValue="168h" className="fsel">
						<option value="24h">24h</option>
						<option value="72h">72h</option>
						<option value="168h">7 days</option>
						<option value="720h">30 days</option>
					</select>
				</label>
				<label className="field">
					Token TTL
					<select name="token_ttl" defaultValue="72h" className="fsel">
						<option value="1h">1h</option>
						<option value="24h">24h</option>
						<option value="72h">72h</option>
						<option value="168h">7 days</option>
						<option value="720h">30 days</option>
					</select>
				</label>
				<label className="field">
					Concurrency
					<Input
						name="max_concurrent_jobs"
						type="number"
						min={1}
						max={8}
						defaultValue={1}
						className="w-24"
					/>
				</label>
				<Button type="submit" variant="primary" size="sm" disabled={create.isPending}>
					{create.isPending ? "Creating..." : "Create invite"}
				</Button>
			</form>
			<p className="px-4 pt-2 text-xs text-[var(--faint)]">
				Omit GitHub login with a PR number to invite that PR author. Contributor invites need a PR;
				maintainer invites need the admin role and admin token scope. The secret lives only in the
				one-time link fragment.
			</p>
			{create.error && (
				<p className="px-4 py-2 text-xs text-[var(--err)]" role="alert">
					{create.error.message}
				</p>
			)}
			{created && (
				<div
					className="mx-4 my-3 rounded-xl border border-[var(--line)] bg-[var(--raise2)] p-3"
					data-testid="invite-created"
				>
					<div className="mb-1 flex flex-wrap items-center gap-2 text-xs font-semibold">
						Invite created for @{created.invite.github_login}
						<span className="text-[var(--faint)]">
							- copy this link now; the secret is not shown again
						</span>
					</div>
					<div className="copyline mb-2">
						<code className="min-w-0 break-all">{created.url}</code>
						<CopyButton text={created.url} label="Copy link" />
					</div>
					<div className="copyline mb-2">
						<code className="min-w-0 break-all">{created.accept_command}</code>
						<CopyButton text={created.accept_command} label="Copy command" />
					</div>
					{!created.device_flow && (
						<div className="text-xs text-[var(--warn)]">
							GitHub device flow is not configured on this instance; the link cannot be claimed
							until KERN_GITHUB_CLIENT_ID is set.
						</div>
					)}
				</div>
			)}
			{isLoading ? (
				<Spinner />
			) : error ? (
				<p className="px-4 py-3 text-xs text-[var(--err)]">{error.message}</p>
			) : invites.length === 0 ? (
				<EmptyState
					title="No invites yet"
					hint="Create an invite to give a contributor scoped access without adding an org member."
				/>
			) : (
				<div className="divide-y divide-[var(--line)]">
					{invites.map((inv) => (
						<div
							key={inv.id}
							data-testid={`invite-row-${inv.id}`}
							className="flex flex-wrap items-center gap-2 px-4 py-2.5 text-xs"
						>
							<span className={`rpill ${stateClass[inv.state] ?? ""}`}>{inv.state}</span>
							<span className="min-w-0 flex-1 truncate font-mono">
								@{inv.github_login}
								<span className="text-[var(--faint)]"> - {inv.profile}</span>
							</span>
							<span className="font-mono text-[var(--dim)]">
								{inv.pull_request > 0 ? `PR #${inv.pull_request}` : "project-wide"}
							</span>
							<span className="text-[var(--faint)]">
								{inv.max_concurrent_jobs} concurrent - expires {relTime(inv.expires_at)}
							</span>
							<Button
								size="sm"
								variant="ghost"
								disabled={revoke.isPending || inv.state === "revoked"}
								title={inv.state === "revoked" ? "Invite already revoked" : "Revoke this invite"}
								onClick={() => setRevokeTarget(inv)}
							>
								Revoke
							</Button>
						</div>
					))}
				</div>
			)}
			{revoke.error && (
				<p className="px-4 py-2 text-xs text-[var(--err)]">{revoke.error.message}</p>
			)}
			{revokeTarget && (
				<Dialog title="Revoke contributor invite" onClose={() => setRevokeTarget(null)}>
					<p className="mb-3 text-xs text-[var(--dim)]">
						Revoke the invite for <b>@{revokeTarget.github_login}</b>?
						{revokeTarget.state === "claimed"
							? " The API token it issued will be deleted immediately."
							: " The link can no longer be claimed."}
					</p>
					<div className="flex items-center gap-2">
						<Button
							variant="danger"
							size="sm"
							disabled={revoke.isPending}
							onClick={() => revoke.mutate(revokeTarget.id)}
						>
							{revoke.isPending ? "Revoking..." : "Revoke invite"}
						</Button>
						<Button variant="ghost" size="sm" onClick={() => setRevokeTarget(null)}>
							Cancel
						</Button>
					</div>
				</Dialog>
			)}
		</Card>
	);
}

export function ProjectsPage() {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { slug } = useParams<{ slug: string }>();
	const { canAdmin } = useAuth();
	const { pollMs } = useOutletContext<ShellContext>();
	const wide = useWide();
	const [params, setParams] = useSearchParams();
	const filter = (params.get("show") ?? "all") as PortfolioFilter;
	const sort = (params.get("sort") ?? "activity") as PortfolioSort;
	const [creating, setCreating] = useState(false);
	const [search, setSearch] = useState("");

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

	const projects = useMemo(() => data?.projects ?? [], [data]);
	const summaries = useMemo(() => data?.summaries ?? {}, [data]);
	const shows = (p: Project, f: PortfolioFilter) => {
		const s = summaries[p.slug];
		const st = projectHealthState(s);
		const active = (s?.active_runs ?? 0) > 0;
		if (f === "active") return active;
		if (f === "broken") return st === "failed" || st === "approval";
		if (f === "quiet") return !active && st !== "failed";
		return true;
	};
	const needle = search.trim().toLowerCase();
	const visible = projects
		.filter(
			(p) =>
				shows(p, filter) &&
				[p.name, p.slug, p.repo_full_name, p.local_path, p.default_branch]
					.join(" ")
					.toLowerCase()
					.includes(needle),
		)
		.sort((a, b) => {
			const sa = summaries[a.slug];
			const sb = summaries[b.slug];
			if (sort === "name") return a.name.localeCompare(b.name);
			if (sort === "runs") return (sb?.total_runs ?? 0) - (sa?.total_runs ?? 0);
			if (sort === "pass_rate") return (projectPassRate(sb) ?? -1) - (projectPassRate(sa) ?? -1);
			return projectLastAt(b, sb) - projectLastAt(a, sa);
		});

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
	const listParams = new URLSearchParams(params);
	listParams.delete("tab");
	const keep = listParams.size > 0 ? `?${listParams}` : "";
	const openSlug = slug ?? (wide ? visible[0]?.slug : undefined);

	return (
		<div className={slug || creating ? "desk reading" : "desk"}>
			<section className="desk-list" aria-label="Projects">
				<header>
					<h1>Projects</h1>
					<div className="desk-acts">
						<button
							type="button"
							className="btn"
							onClick={() => connect.mutate()}
							disabled={connect.isPending || !canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
						>
							{connect.isPending ? "Connecting..." : "Connect GitHub"}
						</button>
						<button
							type="button"
							className="icon-btn"
							aria-label="New project"
							aria-pressed={creating}
							onClick={() => setCreating((c) => !c)}
							disabled={!canAdmin}
							title={canAdmin ? "New project" : ADMIN_ONLY_TITLE}
						>
							<Plus size={18} aria-hidden="true" />
						</button>
					</div>
					{connect.error && <p className="form-err">{connect.error.message}</p>}
					<label className="desk-find">
						<Search size={16} aria-hidden="true" />
						<input
							aria-label="Search projects"
							placeholder="Search projects, repos, branches..."
							value={search}
							onChange={(e) => setSearch(e.target.value)}
						/>
					</label>
					<div className="desk-tabs" role="group" aria-label="State">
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
								aria-pressed={filter === id}
								onClick={() => setParam("show", id === "all" ? "" : id)}
							>
								{label} <small>{data ? projects.filter((p) => shows(p, id)).length : ""}</small>
							</button>
						))}
					</div>
					<div className="desk-filters">
						<select
							aria-label="Sort projects"
							value={sort}
							onChange={(e) =>
								setParam("sort", e.target.value === "activity" ? "" : e.target.value)
							}
						>
							<option value="activity">Latest activity first</option>
							<option value="pass_rate">Best pass rate first</option>
							<option value="name">By name</option>
							<option value="runs">Most runs first</option>
						</select>
					</div>
				</header>
				<div className="desk-scroll">
					{isLoading ? (
						<Spinner />
					) : visible.length === 0 ? (
						projects.length > 0 && <p className="desk-none">No projects match this filter.</p>
					) : (
						<ul className="proj-list">
							{visible.map((p) => (
								<li key={p.id}>
									<ProjectRow
										project={p}
										summary={summaries[p.slug]}
										to={`/projects/${p.slug}${keep}`}
										open={!creating && p.slug === openSlug}
										onOpen={() => setCreating(false)}
									/>
								</li>
							))}
						</ul>
					)}
				</div>
			</section>
			<div className="desk-run">
				{creating && canAdmin ? (
					<section className="desk-form" aria-label="Create project">
						<header>
							<h2>Add a repository</h2>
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
				) : openSlug ? (
					<ProjectDetailPage key={openSlug} slug={openSlug} />
				) : (
					!isLoading &&
					projects.length === 0 && (
						<EmptyState
							icon={<FolderGit2 size={19} />}
							title="No projects"
							hint="Connect GitHub, or add a repository by URL or local path. KERN reads its .github/workflows."
							action={
								<button
									type="button"
									className="btn solid"
									onClick={() => setCreating(true)}
									disabled={!canAdmin}
									title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
								>
									Add a repository
								</button>
							}
						/>
					)
				)}
			</div>
		</div>
	);
}

function ProjectRow({
	project: p,
	summary,
	to,
	open,
	onOpen,
}: {
	project: Project;
	summary?: ProjectSummary;
	to: string;
	open: boolean;
	onOpen: () => void;
}) {
	const state = projectHealthState(summary);
	const rate = projectPassRate(summary);
	const recent = (summary?.recent_runs ?? []).slice(0, 14).reverse();
	const last = summary?.recent_runs[0];
	const branch = p.default_branch || "main";
	return (
		<Link
			className="desk-row"
			to={to}
			aria-current={open ? "true" : undefined}
			draggable={false}
			onClick={onOpen}
		>
			<ProjectTile
				slug={p.slug}
				size={34}
				iconPath={summary?.icon_path}
				repoFullName={p.repo_full_name}
				defaultBranch={p.default_branch}
				localPath={p.local_path}
			/>
			<span className="desk-row-main">
				<b>{p.name}</b>
				<small className={state === "failed" ? "bad" : undefined}>
					{state === "failed"
						? `Failing on ${branch}`
						: state === "approval"
							? "Waiting for approval"
							: summary?.active_runs
								? `${summary.active_runs} running`
								: rate != null
									? `${rate}% passing`
									: "No runs yet"}
				</small>
			</span>
			<span className="desk-row-end">
				<small>{last ? relTime(last.created_at) : ""}</small>
				<span className="proj-pips" aria-hidden="true">
					{recent.map((r) => (
						<i key={r.id} className={`strip ${runFanState(r)}`} />
					))}
				</span>
			</span>
		</Link>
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

export function ProjectDetailPage({ slug }: { slug: string }) {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const [params, setParams] = useSearchParams();
	const { openRun, pollMs } = useOutletContext<ShellContext>();
	const rawTab = params.get("tab") as DetailTab | null;
	const availableTabs: DetailTab[] = canAdmin
		? ["pushes", "workflows", "environments", "secrets", "invites", "settings"]
		: ["pushes", "workflows", "environments", "secrets", "settings"];
	const tab: DetailTab = rawTab && availableTabs.includes(rawTab) ? rawTab : "pushes";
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
	const detailRuns = useMemo(() => runs.slice(0, 24), [runs]);
	const details = useRunDetails(detailRuns);
	const pushes = useMemo(() => {
		const jobs = new Map<string, Job[]>();
		detailRuns.forEach((r, i) => {
			const list = details[i]?.data?.jobs;
			if (list) jobs.set(r.id, list);
		});
		return groupRunsByPush(runs, jobs);
	}, [runs, detailRuns, details]);
	const jobsOf = (id: string) => details[detailRuns.findIndex((r) => r.id === id)]?.data?.jobs;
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

			<header className="phero">
				<div className="phero-id">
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
								<span>{project.repo_full_name || project.local_path || project.slug}</span>
							)}
							<span className="branch">
								<GitBranch size={14} aria-hidden="true" />
								{project.default_branch || "main"}
							</span>
						</p>
					</div>
					<div className="acts">
						<button
							type="button"
							className="btn"
							onClick={() => sync.mutate()}
							disabled={sync.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Read the workflow files again"}
						>
							<RefreshCw
								size={14}
								className={sync.isPending ? "animate-spin" : ""}
								aria-hidden="true"
							/>
							Sync workflows
						</button>
						<button
							type="button"
							className="btn solid"
							onClick={() => openRun(project.slug)}
							disabled={!canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : undefined}
						>
							<Play size={14} aria-hidden="true" />
							Run workflow
						</button>
					</div>
				</div>
				{totalRuns > 0 && (
					<dl className="figures">
						<div>
							<dt>Pass rate</dt>
							<dd>{rate != null ? `${rate}%` : "None finished"}</dd>
						</div>
						<div>
							<dt>Typical run</dt>
							<dd>{median != null ? seconds(median) : "None finished"}</dd>
						</div>
						<div>
							<dt>Failed</dt>
							<dd>{fails}</dd>
						</div>
						<div>
							<dt>Total runs</dt>
							<dd>{totalRuns}</dd>
						</div>
					</dl>
				)}
			</header>

			{syncResult && <SyncResult result={syncResult} />}
			{sync.error && <p className="form-err mb-3">{sync.error.message}</p>}

			<div className="detail-tabs" role="tablist" aria-label="Project sections">
				{(
					[
						["pushes", "Pushes"],
						["workflows", "Workflows"],
						["environments", "Environments"],
						["secrets", "Secrets and variables"],
						...(canAdmin ? ([["invites", "Invites"]] as [DetailTab, string][]) : []),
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

			{tab === "pushes" &&
				(pushes.length === 0 ? (
					<section className="sheet">
						<p className="fan-empty-inline">
							No runs yet. Push to the repository or run a workflow to see it here.
						</p>
					</section>
				) : (
					<div className="ledger">
						<RunChart runs={runs.slice(0, 60)} median={median} />
						<ol>
							{pushes.slice(0, 15).map((push) => (
								<LedgerPush key={push.id} push={push} showProject={false} />
							))}
						</ol>
						<div className="ledger-more">
							<Link to={`/runs?project=${encodeURIComponent(project.slug)}`} className="btn">
								See all runs
							</Link>
						</div>
					</div>
				))}

			{tab === "workflows" && (
				<section className="sheet">
					{workflows.length === 0 ? (
						<EmptyState
							title="No workflows"
							hint="Run sync to discover .github/workflows in the project source."
						/>
					) : (
						workflows.map((w) => {
							const latest = latestByWf.get(w.id);
							const diag = diagByPath.get(w.path);
							const notes = diag?.count ?? w.diagnostics?.length ?? 0;
							return (
								<div key={w.id} className="border-b border-[var(--line)] last:border-0">
									<div className="wf-list-row">
										<div className="wf-name">
											<div className="flex flex-wrap items-center gap-2">
												<b className={w.disabled ? "text-[var(--faint)]" : ""}>{w.name}</b>
												{w.disabled && <span className="wf-diag">Disabled</span>}
												{diag && !diag.valid ? (
													<span className="wf-diag bad">Invalid</span>
												) : (
													notes > 0 && (
														<span className="wf-diag">
															{notes} {notes === 1 ? "warning" : "warnings"}
														</span>
													)
												)}
											</div>
											<span className="mono text-xs text-[var(--faint)]">{w.path}</span>
										</div>
										{latest && (
											<Link to={`/runs/${latest.id}`} className="wf-last-link">
												<RunGlyph run={latest} jobs={jobsOf(latest.id)} height={32} width={160} />
												<span>
													{STATE_WORD[runFanState(latest)]} {relTime(latest.created_at)}
												</span>
											</Link>
										)}
										<div className="flex flex-wrap items-center gap-2">
											{w.disabled ? (
												<Button
													size="sm"
													onClick={() => setDisabled.mutate({ id: w.id, disabled: false })}
													disabled={setDisabled.isPending || !canWrite}
													title={!canWrite ? WRITE_ONLY_TITLE : "Enable workflow"}
												>
													Enable
												</Button>
											) : (
												<>
													<Button
														size="sm"
														onClick={() => trigger.mutate({ wfID: w.id })}
														disabled={trigger.isPending || !canWrite}
														title={!canWrite ? WRITE_ONLY_TITLE : "Run workflow"}
													>
														<Play size={12} /> Run
													</Button>
													<Button
														size="sm"
														variant={dispatchWf === w.id ? "primary" : "ghost"}
														onClick={() => setDispatchWf((cur) => (cur === w.id ? null : w.id))}
														disabled={!canWrite}
														title={!canWrite ? WRITE_ONLY_TITLE : "Dispatch workflow"}
													>
														<SlidersHorizontal size={12} /> Dispatch
													</Button>
													<Button
														size="sm"
														variant="ghost"
														onClick={() => setDisabled.mutate({ id: w.id, disabled: true })}
														disabled={setDisabled.isPending || !canWrite}
														title={!canWrite ? WRITE_ONLY_TITLE : "Disable workflow"}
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

			{tab === "invites" && canAdmin && <InvitesCard slug={project.slug} />}

			{tab === "settings" && (
				<section className="sheet">
					<header className="sheethead">
						<h2>Project settings</h2>
						<span className="section-count">
							{updateSetting.isPending ? "Saving..." : "Saved automatically"}
						</span>
					</header>
					{!canAdmin && (
						<p className="px-6 pt-3 text-xs text-[var(--dim)]" role="note">
							Read-only - {ADMIN_ONLY_TITLE} to edit project settings.
						</p>
					)}
					<fieldset
						disabled={!canAdmin}
						title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
						className="m-0 grid grid-cols-1 gap-x-8 border-0 px-6 py-4 sm:grid-cols-2 lg:grid-cols-3"
					>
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
										className="h-7 w-44 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-xs"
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
											className="text-xs text-[var(--faint)]"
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
									className="h-7 w-52 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-xs"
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
										className="h-7 w-28 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-xs"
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
										<span className="text-xs text-[var(--faint)]">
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
										className="h-7 w-28 rounded-lg border border-[var(--ctl)] bg-transparent px-2 font-mono text-xs"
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
									<span className="text-xs text-[var(--faint)]">max in-progress</span>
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
					</fieldset>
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
								<span className="text-xs text-[var(--faint)]">({r.status})</span>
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
