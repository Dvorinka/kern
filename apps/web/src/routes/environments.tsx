import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { Globe, Trash2 } from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import type { Deployment, Environment } from "../lib/types";
import { Button, Card, EmptyState, Input, PageHeader, Spinner } from "../components/ui";
import { WorkspaceNav } from "../components/fan/workspace-nav";
import { Row } from "../components/layout";
import { StatusSq } from "../components/status";
import { catColor, refName, relTime, shortSha } from "../lib/format";

export function EnvironmentsPage() {
	const { canAdmin } = useAuth();
	const [params, setParams] = useSearchParams();
	const projects = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const list = projects.data?.projects ?? [];
	const asked = params.get("project") ?? "";
	const slug = list.some((p) => p.slug === asked) ? asked : (list[0]?.slug ?? "");

	useEffect(() => {
		if (slug && slug !== asked) setParams({ project: slug }, { replace: true });
	}, [slug, asked, setParams]);

	const envs = useQuery({
		queryKey: ["environments", slug],
		enabled: slug !== "",
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/environments", {
					params: { path: { project: slug } },
				}),
			),
	});
	const deps = useQuery({
		queryKey: ["deployments", slug],
		enabled: slug !== "",
		queryFn: async () =>
			unwrap(await client.GET("/deployments", { params: { query: { project: slug } } })),
		refetchInterval: 5000,
	});

	const [adding, setAdding] = useState(false);

	if (projects.isLoading) return <Spinner />;

	return (
		<>
			<WorkspaceNav />
			<PageHeader
				mark="live"
				title="Environments"
				sub="A protected environment can require reviewers, a wait, and a branch pattern"
				actions={
					list.length > 0 && (
						<>
							<select
								className="h-7 rounded-lg border border-[var(--ctl)] bg-transparent px-2 text-xs"
								value={slug}
								onChange={(e) => setParams({ project: e.target.value })}
								aria-label="Project"
							>
								{list.map((p) => (
									<option key={p.id} value={p.slug}>
										{p.slug}
									</option>
								))}
							</select>
							{slug && (
								<Link to={`/projects/${slug}`} className="lnk text-xs" title="Open project">
									project
								</Link>
							)}
							<Button
								size="sm"
								variant="primary"
								onClick={() => setAdding((a) => !a)}
								disabled={!canAdmin}
								title={!canAdmin ? ADMIN_ONLY_TITLE : "Add an environment"}
							>
								Add environment
							</Button>
						</>
					)
				}
			/>
			{!canAdmin && (
				<p className="mb-3 text-xs text-[var(--dim)]" role="note">
					Read-only - {ADMIN_ONLY_TITLE} to edit environment protection rules.
				</p>
			)}
			{list.length === 0 ? (
				<Card>
					<EmptyState title="No projects" hint="Create a project before naming environments." />
				</Card>
			) : (
				<>
					{adding && canAdmin && slug && (
						<AddEnvironment slug={slug} onClose={() => setAdding(false)} />
					)}
					{envs.isLoading ? (
						<Spinner />
					) : (
						<>
							{(envs.data?.environments.length ?? 0) > 0 && (
								<div className="panel kpis mb-4">
									<div className="kpi">
										<div className="k">environments</div>
										<div className="v">{envs.data!.environments.length}</div>
										<div className="c">in {slug}</div>
									</div>
									<div className="kpi">
										<div className="k">protected</div>
										<div className="v">
											{envs.data!.environments.filter((e) => e.protected).length}
										</div>
										<div className="c">with gates on</div>
									</div>
									<div className="kpi">
										<div className="k">waiting</div>
										<div className="v">
											{(deps.data?.deployments ?? []).filter((d) => d.status === "queued").length}
										</div>
										<div className="c">for approval</div>
									</div>
								</div>
							)}
							<Card>
								{!envs.data || envs.data.environments.length === 0 ? (
									<EmptyState
										icon={<Globe size={19} />}
										title="No environments"
										hint="A job's environment: key creates one on first use. Protect it here before that run."
									/>
								) : (
									envs.data.environments.map((env) => <EnvRow key={env.id} slug={slug} env={env} />)
								)}
							</Card>
						</>
					)}
					{envs.error && <p className="mt-2 text-xs text-[var(--err)]">{envs.error.message}</p>}
					<div className="sec2">
						<h3>Deployments</h3>
						<span>{slug} history</span>
					</div>
					{deps.isLoading ? (
						<Spinner />
					) : (
						<Card>
							{!deps.data || deps.data.deployments.length === 0 ? (
								<EmptyState
									title="No deployments"
									hint="They appear when a job names an environment."
								/>
							) : (
								deps.data.deployments.map((d) => (
									<DeploymentRow
										key={d.id}
										d={d}
										slug={slug}
										envs={envs.data?.environments ?? []}
									/>
								))
							)}
						</Card>
					)}
				</>
			)}
		</>
	);
}

function AddEnvironment({ slug, onClose }: { slug: string; onClose: () => void }) {
	const qc = useQueryClient();
	const put = useMutation({
		mutationFn: async (body: { name: string; protected: boolean; required_approvals: number }) =>
			unwrap(
				await client.PUT("/projects/{project}/environments/{name}", {
					params: { path: { project: slug, name: body.name } },
					body: {
						protected: body.protected,
						required_approvals: body.required_approvals,
					},
				}),
			),
		onSuccess: () => {
			onClose();
			qc.invalidateQueries({ queryKey: ["environments", slug] });
		},
	});
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const protected_ = fd.get("protected") === "on";
		let n = Number(fd.get("approvals") || 0);
		if (protected_ && n < 1) n = 1;
		put.mutate({
			name: String(fd.get("name")).trim(),
			protected: protected_,
			required_approvals: n,
		});
	};
	return (
		<Card className="mb-4 p-4">
			<form onSubmit={submit} className="flex flex-wrap items-center gap-2">
				<Input name="name" placeholder="name" required pattern="[^\s=]+" className="w-48" />
				<label className="flex items-center gap-1.5 text-xs text-[var(--dim)]">
					<input name="protected" type="checkbox" className="accent-[var(--ink)]" />
					protected
				</label>
				<Input
					name="approvals"
					type="number"
					min={0}
					max={6}
					defaultValue={1}
					className="w-16"
					aria-label="Required approvals"
				/>
				<Button type="submit" variant="primary" size="sm" disabled={put.isPending}>
					Save
				</Button>
			</form>
			{put.error && <p className="mt-2 text-xs text-[var(--err)]">{put.error.message}</p>}
		</Card>
	);
}

type EnvRule = {
	protected: boolean;
	required_approvals: number;
	reviewer_emails: string[];
	wait_minutes: number;
	branch_policy: "all" | "selected";
	branch_patterns: string[];
};

function splitList(raw: string) {
	return raw
		.split(",")
		.map((s) => s.trim())
		.filter(Boolean);
}

function EnvRow({ slug, env }: { slug: string; env: Environment }) {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const put = useMutation({
		mutationFn: async (body: EnvRule) =>
			unwrap(
				await client.PUT("/projects/{project}/environments/{name}", {
					params: { path: { project: slug, name: env.name } },
					body,
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["environments", slug] }),
	});
	const del = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.DELETE("/projects/{project}/environments/{name}", {
					params: { path: { project: slug, name: env.name } },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["environments", slug] }),
	});
	const [emails, setEmails] = useState((env.reviewer_emails ?? []).join(", "));
	const [patterns, setPatterns] = useState((env.branch_patterns ?? []).join(", "));
	const [wait, setWait] = useState(String(env.wait_minutes ?? 0));
	const [policy, setPolicy] = useState<EnvRule["branch_policy"]>(env.branch_policy || "all");
	useEffect(() => {
		setEmails((env.reviewer_emails ?? []).join(", "));
		setPatterns((env.branch_patterns ?? []).join(", "));
		setWait(String(env.wait_minutes ?? 0));
		setPolicy(env.branch_policy || "all");
	}, [env]);

	const rule = (patch: Partial<EnvRule>): EnvRule => {
		const next: EnvRule = {
			protected: env.protected,
			required_approvals: env.required_approvals,
			reviewer_emails: splitList(emails),
			wait_minutes: Math.max(0, Number(wait) || 0),
			branch_policy: policy,
			branch_patterns: splitList(patterns),
			...patch,
		};
		if (
			next.protected &&
			next.required_approvals < 1 &&
			next.wait_minutes < 1 &&
			next.branch_policy !== "selected"
		) {
			next.required_approvals = 1;
		}
		return next;
	};
	return (
		<Row className="flex-wrap">
			<span
				className="font-mono min-w-24 flex-1 truncate text-[13px]"
				style={{ color: catColor(env.name) }}
			>
				{env.name}
			</span>
			<span className="text-xs text-[var(--faint)]">{env.protected ? "protected" : "open"}</span>
			<label className="flex items-center gap-1.5 text-xs text-[var(--dim)]">
				approvals
				<select
					className="h-7 rounded-lg border border-[var(--ctl)] bg-transparent px-1.5 text-xs"
					value={env.required_approvals}
					disabled={put.isPending || !canAdmin}
					title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
					aria-label={`Approvals for ${env.name}`}
					onChange={(e) => put.mutate(rule({ required_approvals: Number(e.target.value) }))}
				>
					{[0, 1, 2, 3, 4, 5, 6].map((n) => (
						<option key={n} value={n}>
							{n}
						</option>
					))}
				</select>
			</label>
			<Button
				size="sm"
				disabled={put.isPending || !canAdmin}
				title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
				onClick={() => put.mutate(rule({ protected: !env.protected }))}
			>
				{env.protected ? "Open" : "Protect"}
			</Button>
			<Button
				size="sm"
				variant="ghost"
				disabled={del.isPending || !canAdmin}
				title={!canAdmin ? ADMIN_ONLY_TITLE : "Delete environment"}
				onClick={() => {
					if (confirm(`Delete environment ${env.name}? Deployment history for it goes with it.`)) {
						del.mutate();
					}
				}}
			>
				<Trash2 size={13} />
			</Button>
			{env.protected && (
				<div className="flex basis-full flex-wrap items-center gap-2 pt-1">
					<label className="flex items-center gap-1.5 text-xs text-[var(--dim)]">
						wait
						<Input
							type="number"
							min={0}
							max={43200}
							value={wait}
							disabled={!canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
							aria-label={`Wait minutes for ${env.name}`}
							className="w-20"
							onChange={(e) => setWait(e.target.value)}
							onBlur={() => canAdmin && put.mutate(rule({}))}
						/>
						<span className="text-[var(--faint)]">min</span>
					</label>
					<label className="flex min-w-40 flex-1 items-center gap-1.5 text-xs text-[var(--dim)]">
						reviewers
						<Input
							value={emails}
							placeholder="any member"
							disabled={!canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
							aria-label={`Reviewers for ${env.name}`}
							className="min-w-0 flex-1"
							onChange={(e) => setEmails(e.target.value)}
							onBlur={() => canAdmin && put.mutate(rule({}))}
						/>
					</label>
					<label className="flex items-center gap-1.5 text-xs text-[var(--dim)]">
						branches
						<select
							className="h-7 rounded-lg border border-[var(--ctl)] bg-transparent px-1.5 text-xs"
							value={policy}
							disabled={!canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
							aria-label={`Branch policy for ${env.name}`}
							onChange={(e) => {
								const branch_policy = e.target.value as EnvRule["branch_policy"];
								setPolicy(branch_policy);
								if (canAdmin) put.mutate(rule({ branch_policy }));
							}}
						>
							<option value="all">all</option>
							<option value="selected">selected</option>
						</select>
					</label>
					{policy === "selected" && (
						<Input
							value={patterns}
							placeholder="main, release/*"
							disabled={!canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : undefined}
							aria-label={`Branch patterns for ${env.name}`}
							className="w-44"
							onChange={(e) => setPatterns(e.target.value)}
							onBlur={() => canAdmin && put.mutate(rule({}))}
						/>
					)}
				</div>
			)}
			{(put.error || del.error) && (
				<span className="basis-full text-xs text-[var(--err)]">
					{(put.error ?? del.error)?.message}
				</span>
			)}
		</Row>
	);
}

function reviewerCanAct(emails: string[] | undefined, email: string, role: string) {
	const list = emails ?? [];
	if (role === "owner" || role === "admin") return true;
	if (list.length === 0) return true;
	return list.includes(email);
}

function waitLeft(until: string | null) {
	if (!until) return "";
	const ms = new Date(until).getTime() - Date.now();
	if (ms <= 0) return "";
	return `wait ${Math.max(1, Math.round(ms / 60000))}m`;
}

function DeploymentRow({ d, slug, envs }: { d: Deployment; slug: string; envs: Environment[] }) {
	const { user, canWrite } = useAuth();
	const qc = useQueryClient();
	const approvals = d.approvals ?? [];
	const waitingOnPeople = approvals.length < d.required_approvals;
	const timer = waitLeft(d.wait_until);
	const waiting = d.status === "queued" && (waitingOnPeople || timer !== "");
	const allowed = reviewerCanAct(d.reviewer_emails, user?.email ?? "", user?.role ?? "");
	const canAct = allowed && canWrite;
	const [targetEnv, setTargetEnv] = useState("");
	const otherEnvs = envs.filter((e) => e.name !== d.environment_name);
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
			qc.invalidateQueries({ queryKey: ["deployments", slug] });
			qc.invalidateQueries({ queryKey: ["run", d.run_id] });
		},
	});
	const rollback = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.POST("/deployments/{id}/rollback", {
					params: { path: { id: d.id } },
					body: {},
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["deployments", slug] });
			qc.invalidateQueries({ queryKey: ["run", d.run_id] });
		},
	});
	const promote = useMutation({
		mutationFn: async (to: string) =>
			unwrap(
				await client.POST("/projects/{project}/environments/{name}/promote", {
					params: { path: { project: slug, name: to } },
					body: { from_env: d.environment_name, run_id: d.run_id, sha: d.sha },
				}),
			),
		onSuccess: () => {
			setTargetEnv("");
			qc.invalidateQueries({ queryKey: ["deployments", slug] });
			qc.invalidateQueries({ queryKey: ["run", d.run_id] });
		},
	});
	const lineage = d.rollback_of
		? `rollback of ${shortSha(d.rollback_of)}`
		: d.promoted_from_env
			? `from ${d.promoted_from_env}`
			: "";
	const canRollback = d.status === "success" || d.status === "failure";
	const canPromote = d.status === "success" && otherEnvs.length > 0;
	const healthColor =
		d.health_status === "healthy"
			? "var(--ok-accent)"
			: d.health_status === "unhealthy"
				? "var(--err)"
				: "var(--dim)";
	const err = act.error ?? rollback.error ?? promote.error;
	return (
		<Row className="flex-wrap">
			<span className="flex flex-col items-center self-stretch py-0.5" aria-hidden="true">
				<span className="w-px flex-1 bg-[var(--line)]" />
				<span className="my-0.5 h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--stage-rail)]" />
				<span className="w-px flex-1 bg-[var(--line)]" />
			</span>
			<StatusSq status={d.status} />
			<span
				className="font-mono w-28 truncate text-[13px]"
				style={{ color: catColor(d.environment_name) }}
			>
				{d.environment_name}
			</span>
			<span className="min-w-24 flex-1 truncate text-xs text-[var(--dim)]">
				{d.job_name}
				<span className="text-[var(--faint)]">
					{" "}
					· {refName(d.ref)} {shortSha(d.sha)} · {relTime(d.created_at)}
				</span>
			</span>
			{lineage && (
				<span className="rounded-full border border-[var(--line2)] px-2 py-0.5 text-[11px] text-[var(--dim)]">
					{lineage}
				</span>
			)}
			{d.health_status && (
				<span
					className="text-[11px]"
					style={{ color: healthColor }}
					title={d.health_detail || d.health_url || undefined}
				>
					health:{d.health_status}
				</span>
			)}
			<Link to={`/runs/${d.run_id}`} className="lnk font-mono text-xs">
				#{d.run_number}
			</Link>
			<span className="font-mono text-xs text-[var(--faint)]">
				{approvals.length}/{d.required_approvals}
				{timer ? ` · ${timer}` : ""}
			</span>
			{waiting && allowed && (
				<>
					{waitingOnPeople && (
						<Button
							size="sm"
							variant="primary"
							disabled={act.isPending || !canAct}
							title={!canWrite ? WRITE_ONLY_TITLE : "Approve deployment"}
							onClick={() => act.mutate("approve")}
						>
							Approve
						</Button>
					)}
					<Button
						size="sm"
						variant="danger"
						disabled={act.isPending || !canAct}
						title={!canWrite ? WRITE_ONLY_TITLE : "Reject deployment"}
						onClick={() => act.mutate("reject")}
					>
						Reject
					</Button>
				</>
			)}
			{waiting && !allowed && <span className="text-xs text-[var(--faint)]">reviewers only</span>}
			{canRollback && (
				<Button
					size="sm"
					variant="ghost"
					disabled={rollback.isPending || !canWrite}
					title={!canWrite ? WRITE_ONLY_TITLE : "Roll back to the last successful deployment"}
					onClick={() => rollback.mutate()}
				>
					Rollback
				</Button>
			)}
			{canPromote && (
				<span className="flex flex-wrap items-center gap-1.5">
					<select
						className="h-7 rounded-lg border border-[var(--ctl)] bg-transparent px-1.5 text-xs"
						value={targetEnv}
						disabled={!canWrite || promote.isPending}
						title={!canWrite ? WRITE_ONLY_TITLE : undefined}
						aria-label={`Promote ${d.environment_name} deployment to`}
						onChange={(e) => setTargetEnv(e.target.value)}
					>
						<option value="">promote to...</option>
						{otherEnvs.map((e) => (
							<option key={e.id} value={e.name}>
								{e.name}
							</option>
						))}
					</select>
					<Button
						size="sm"
						variant="ghost"
						disabled={!targetEnv || promote.isPending || !canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Promote deployment to target environment"}
						onClick={() => targetEnv && promote.mutate(targetEnv)}
					>
						Promote
					</Button>
				</span>
			)}
			{err && <span className="basis-full text-xs text-[var(--err)]">{err.message}</span>}
		</Row>
	);
}
