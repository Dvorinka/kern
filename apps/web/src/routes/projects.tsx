import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, type FormEvent } from "react";
import { Link, useNavigate, useOutletContext, useParams, useSearchParams } from "react-router-dom";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { fmtSecs, runElapsedSeconds, runFanState, type FanState } from "../lib/fan-adapter";
import { relTime } from "../lib/format";
import { connectGitHubApp } from "../lib/github";
import type { Project, ProjectSummary } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { Dialog } from "../components/fan/dialog";
import { ProjectTile, STATE_WORD } from "../components/fan/marks";
import { RunAction } from "../components/runs/run-action";
import { Button, EmptyState, Input, Spinner } from "../components/ui";
import { ProjectDetailPage } from "./project-detail";

type PortfolioFilter = "all" | "active" | "broken" | "quiet";
type PortfolioSort = "activity" | "pass_rate" | "name" | "runs";

const FILTERS: [PortfolioFilter, string][] = [
	["all", "All"],
	["active", "Active"],
	["broken", "Broken"],
	["quiet", "Quiet"],
];

function projectHealthState(summary?: ProjectSummary): FanState {
	if (summary?.main_run) return runFanState(summary.main_run, summary.main_jobs);
	const latest = summary?.recent_runs[0];
	return latest ? runFanState(latest) : "queued";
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
	const { slug } = useParams<{ slug: string }>();
	return slug ? <ProjectDetailPage key={slug} slug={slug} /> : <ProjectList />;
}

function ProjectList() {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { canAdmin } = useAuth();
	const { pollMs } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const filter = (params.get("show") ?? "all") as PortfolioFilter;
	const sort = (params.get("sort") ?? "activity") as PortfolioSort;
	const search = params.get("q") ?? "";
	const adding = params.has("add") && canAdmin;

	const { data, isLoading, error } = useQuery({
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
			void qc.invalidateQueries({ queryKey: ["projects"] });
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

	return (
		<div className="pg">
			<header className="ph">
				<h1>Projects</h1>
				<div className="pha">
					<Button
						onClick={() => connect.mutate()}
						disabled={connect.isPending || !canAdmin}
						title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
					>
						{connect.isPending ? "Connecting..." : "Connect GitHub"}
					</Button>
					<Button
						variant="primary"
						onClick={() => setParam("add", "1")}
						disabled={!canAdmin}
						title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
					>
						Add project
					</Button>
				</div>
			</header>
			{(connect.error ?? error) && (
				<p className="form-err" role="alert">
					{(connect.error ?? error)!.message}
				</p>
			)}
			{projects.length > 0 && (
				<div className="filters">
					<div className="chips" role="group" aria-label="State">
						{FILTERS.map(([id, label]) => (
							<button
								key={id}
								type="button"
								className="chip"
								aria-pressed={filter === id}
								onClick={() => setParam("show", id === "all" ? "" : id)}
							>
								{label} <em>{projects.filter((p) => shows(p, id)).length}</em>
							</button>
						))}
					</div>
					<input
						className="fld up"
						type="search"
						aria-label="Search projects"
						placeholder="Name, repository or branch"
						value={search}
						onChange={(e) => setParam("q", e.target.value)}
					/>
					<select
						className="fld up"
						aria-label="Sort projects"
						value={sort}
						onChange={(e) => setParam("sort", e.target.value === "activity" ? "" : e.target.value)}
					>
						<option value="activity">Latest first</option>
						<option value="pass_rate">Best pass rate first</option>
						<option value="name">By name</option>
						<option value="runs">Most runs first</option>
					</select>
				</div>
			)}
			{isLoading ? (
				<Spinner />
			) : projects.length === 0 ? (
				!error && (
					<EmptyState
						title="Add your first project"
						hint="Connect GitHub, or add a repository by address or by a path on this server. KERN runs the workflows it finds in .github/workflows."
					/>
				)
			) : visible.length === 0 ? (
				<EmptyState
					title="No project matches"
					action={
						<Button className="up" onClick={() => setParams({}, { replace: true })}>
							Clear filters
						</Button>
					}
				/>
			) : (
				<ul className="pj">
					{visible.map((p) => (
						<ProjectRow key={p.id} project={p} summary={summaries[p.slug]} />
					))}
				</ul>
			)}
			{adding && (
				<Dialog title="Add project" onClose={() => setParam("add", "")}>
					<CreateProjectForm
						busy={create.isPending}
						onSubmit={(body) => create.mutate(body)}
						error={create.error?.message}
					/>
				</Dialog>
			)}
		</div>
	);
}

function ProjectRow({ project: p, summary }: { project: Project; summary?: ProjectSummary }) {
	const { canWrite } = useAuth();
	const { openRun } = useOutletContext<ShellContext>();
	const state = projectHealthState(summary);
	const rate = projectPassRate(summary);
	const recent = (summary?.recent_runs ?? []).slice(0, 20).reverse();
	const last = recent.at(-1);
	const branch = p.default_branch || "main";
	const main = summary?.main_run;
	const times = recent
		.filter((r) => r.conclusion === "success")
		.map((r) => runElapsedSeconds(r))
		.sort((a, b) => a - b);
	const typical = times[Math.floor(times.length / 2)];
	const stuck = main && (state === "failed" || state === "approval");
	return (
		<li className={state === "failed" ? "bad" : undefined}>
			<ProjectTile
				slug={p.slug}
				size={40}
				iconPath={summary?.icon_path}
				repoFullName={p.repo_full_name}
				defaultBranch={p.default_branch}
				localPath={p.local_path}
			/>
			<div className="pj-name">
				<Link to={`/projects/${p.slug}`}>{p.name}</Link>
				<small className={state}>
					{state === "failed"
						? `Failing on ${branch}`
						: state === "approval"
							? "Waiting for approval"
							: summary?.active_runs
								? `${summary.active_runs} running`
								: rate != null
									? `${rate}% of runs pass`
									: "No runs yet"}
				</small>
			</div>
			<div className="str" role="group" aria-label={`Last ${recent.length} runs, oldest first`}>
				{recent.map((r, i) => {
					const st = runFanState(r);
					const label = `${r.workflow_name} #${r.run_number}, ${STATE_WORD[st].toLowerCase()} ${relTime(r.completed_at ?? r.created_at)}`;
					return (
						<Link
							key={r.id}
							to={`/runs/${r.id}`}
							className={`${st}${i === recent.length - 1 ? " last" : ""}`}
							aria-label={label}
							title={label}
						/>
					);
				})}
			</div>
			<div className="pj-time">
				{typical != null && (
					<>
						<b>{fmtSecs(typical)}</b>
						<small>typical run</small>
					</>
				)}
				{typical == null && last && <small>{relTime(last.created_at)}</small>}
			</div>
			<div className="pj-act">
				{stuck ? (
					<RunAction run={main} />
				) : (
					<button
						type="button"
						className="btn up"
						disabled={!canWrite}
						title={canWrite ? undefined : WRITE_ONLY_TITLE}
						aria-label={`Run a workflow in ${p.name}`}
						onClick={() => openRun(p.slug)}
					>
						Run
					</button>
				)}
			</div>
		</li>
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
		const body: Record<string, string> = {};
		for (const [k, v] of new FormData(e.currentTarget).entries()) {
			const s = String(v).trim();
			if (s) body[k] = s;
		}
		onSubmit(body);
	};
	return (
		<form onSubmit={submit} className="form-grid two">
			<label className="field">
				Short name
				<Input name="slug" placeholder="payments-api" required />
			</label>
			<label className="field">
				Display name
				<Input name="name" placeholder="Payments API" />
			</label>
			<label className="field wide">
				Repository address
				<Input name="repo_url" placeholder="https://github.com/acme/payments-api" />
			</label>
			<label className="field">
				GitHub repository
				<Input name="repo_full_name" placeholder="acme/payments-api" />
			</label>
			<label className="field">
				Default branch
				<Input name="default_branch" placeholder="main" />
			</label>
			<label className="field wide">
				Or a path on this server
				<Input name="local_path" placeholder="/srv/repos/payments-api" />
			</label>
			{error && (
				<p className="form-err wide" role="alert">
					{error}
				</p>
			)}
			<Button type="submit" variant="primary" disabled={busy}>
				{busy ? "Adding..." : "Add project"}
			</Button>
		</form>
	);
}
