import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { Lock, SlidersHorizontal } from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import type { FanState } from "../lib/fan-adapter";
import { refName, relTime, shortSha } from "../lib/format";
import { monogram } from "../lib/project-color";
import type { Deployment, Environment } from "../lib/types";
import { Dialog } from "../components/fan/dialog";
import { StateNode } from "../components/fan/marks";
import { CommitInput, Setting, Switch } from "../components/fan/setting";
import { hubPort, useWires, Wires, type Stroke, type Tone } from "../components/fan/wires";
import { Button, EmptyState, Input, Spinner } from "../components/ui";

const HISTORY = 8;

const waitingOnPeople = (d: Deployment) => (d.approvals ?? []).length < d.required_approvals;
const isWaiting = (d: Deployment) =>
	d.status === "queued" && (waitingOnPeople(d) || waitLeft(d.wait_until) !== "");

function deploymentState(d: Deployment | undefined): FanState {
	if (!d || d.status === "queued") return "queued";
	if (d.status === "in_progress") return "live";
	if (d.status === "failure" || d.health_status === "unhealthy") return "failed";
	return d.status === "success" ? "done" : "cancelled";
}

export function EnvironmentsPage() {
	const { canAdmin } = useAuth();
	const [params, setParams] = useSearchParams();
	const projects = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const list = projects.data?.projects ?? [];
	const asked = list.find((p) => p.slug === params.get("project"))?.slug;
	// Nobody named a project: open the one that deployed last.
	const latest = useQuery({
		queryKey: ["deployments", ""],
		enabled: projects.isSuccess && list.length > 0 && !asked,
		queryFn: async () => unwrap(await client.GET("/deployments")),
	});
	const slug =
		asked ??
		(latest.isLoading ? "" : (latest.data?.deployments[0]?.project_slug ?? list[0]?.slug ?? ""));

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
	const [rulesFor, setRulesFor] = useState<string | null>(null);
	const [all, setAll] = useState(false);

	const environments = [...(envs.data?.environments ?? [])].sort(
		(a, b) => Number(a.protected) - Number(b.protected) || a.created_at.localeCompare(b.created_at),
	);
	const deployments = deps.data?.deployments ?? [];
	const nowIn = (env: Environment) =>
		deployments.find(
			(d) => d.environment_name === env.name && !isWaiting(d) && d.status !== "rolled_back",
		);
	const shown = new Set(environments.map((e) => nowIn(e)?.id));
	const past = deployments.filter((d) => !isWaiting(d) && !shown.has(d.id));
	const editing = environments.find((e) => e.id === rulesFor);

	const [ref, strokes] = useWires<HTMLElement>((at, box) => {
		const hubEl = box.querySelector(".hub");
		if (!hubEl || !hubEl.clientWidth) return [];
		const hub = at(hubEl);
		return environments.flatMap((env, i): Stroke[] => {
			const gate = box.querySelector(`[data-gate="${env.id}"]`);
			const node = box.querySelector(`[data-env="${env.id}"]`);
			if (!node) return [];
			const [x, y] = at(node);
			const p = hubPort(hub, i, environments.length, 1, 1.5);
			const end = gate ? at(gate)[0] : x;
			const turn = (end - p.x) * 0.55;
			const state = deploymentState(nowIn(env));
			const held = deployments.some((d) => d.environment_name === env.name && isWaiting(d));
			const tone: Tone | undefined =
				state === "live" ? "live" : state === "failed" ? "failed" : undefined;
			const out: Stroke[] = [
				{
					key: env.id,
					d: `M${p.x} ${p.y}C${p.x + turn} ${p.y + p.lean * turn} ${end - turn} ${y} ${end} ${y}`,
					tone: held ? "approval" : tone,
					moving: state === "live",
				},
			];
			if (gate) out.push({ key: `${env.id}-in`, d: `M${end} ${y}H${x}`, tone });
			return out;
		});
	});

	if (projects.isLoading) return <Spinner />;

	return (
		<div className="pg">
			<header className="ph">
				<h1>Environments</h1>
				{list.length > 0 && (
					<div className="pha">
						<select
							className="fsel"
							value={slug}
							onChange={(e) => setParams({ project: e.target.value })}
							aria-label="Project"
						>
							{list.map((p) => (
								<option key={p.id} value={p.slug}>
									{p.name}
								</option>
							))}
						</select>
						<Button
							variant="primary"
							onClick={() => setAdding(true)}
							disabled={!canAdmin}
							title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
						>
							Add environment
						</Button>
					</div>
				)}
			</header>
			{(envs.error ?? deps.error) && (
				<p className="form-err" role="alert">
					{(envs.error ?? deps.error)!.message}
				</p>
			)}
			{list.length === 0 ? (
				<EmptyState
					title="No projects yet"
					hint="Environments belong to a project."
					action={
						<Link className="btn solid" to="/projects?add=1">
							Add project
						</Link>
					}
				/>
			) : !slug || envs.isLoading || deps.isLoading ? (
				<Spinner />
			) : environments.length === 0 && !envs.error ? (
				<EmptyState
					title="No environments yet"
					hint="KERN creates one when a job first names it with environment:. Add it here to protect it before that."
				/>
			) : (
				<section ref={ref} className="fl envs" aria-label="Environments of this project">
					<Wires strokes={strokes} />
					<div className="hub" aria-hidden="true">
						<b>{monogram(slug)}</b>
					</div>
					<div className="en-list">
						{environments.map((env) => (
							<EnvironmentCard
								key={env.id}
								env={env}
								slug={slug}
								envs={environments}
								now={nowIn(env)}
								waiting={deployments.filter((d) => d.environment_name === env.name && isWaiting(d))}
								onRules={() => setRulesFor(env.id)}
							/>
						))}
					</div>
				</section>
			)}
			{past.length > 0 && (
				<section className="en-past">
					<h2 className="sec sec-head">Earlier deployments</h2>
					<ul className="rows">
						{past.slice(0, all ? undefined : HISTORY).map((d) => (
							<li key={d.id}>
								<StateNode state={deploymentState(d)} size={22} />
								<span>
									<b>{d.environment_name}</b>
									<Lineage d={d} />
								</span>
								<Commit d={d} />
								<Health d={d} />
								<DeploymentActions d={d} slug={slug} envs={environments} />
							</li>
						))}
					</ul>
					{past.length > HISTORY && !all && (
						<button type="button" className="btn up en-all" onClick={() => setAll(true)}>
							Show all {past.length}
						</button>
					)}
				</section>
			)}
			{adding && <AddEnvironment slug={slug} onClose={() => setAdding(false)} />}
			{editing && (
				<Rules key={editing.id} slug={slug} env={editing} onClose={() => setRulesFor(null)} />
			)}
		</div>
	);
}

function rulesText(env: Environment) {
	if (!env.protected) return "Deploys right away";
	const parts = [
		env.required_approvals > 0 &&
			`${env.required_approvals} approval${env.required_approvals === 1 ? "" : "s"}`,
		env.wait_minutes > 0 && `${env.wait_minutes} min wait`,
		env.branch_policy === "selected" && `only ${(env.branch_patterns ?? []).join(", ")}`,
	].filter(Boolean);
	return parts.join(", ") || "Protected";
}

function EnvironmentCard({
	env,
	slug,
	envs,
	now,
	waiting,
	onRules,
}: {
	env: Environment;
	slug: string;
	envs: Environment[];
	now: Deployment | undefined;
	waiting: Deployment[];
	onRules: () => void;
}) {
	return (
		<article className="en" aria-label={env.name}>
			{env.protected && (
				<span
					className={`nd gate${waiting.length ? " approval" : ""}`}
					data-gate={env.id}
					title={rulesText(env)}
				>
					<Lock aria-hidden="true" />
				</span>
			)}
			<div className="en-row">
				<span data-env={env.id}>
					<StateNode state={deploymentState(now)} size={40} decorative={!now} />
				</span>
				<div>
					<h2>{env.name}</h2>
					<small>{rulesText(env)}</small>
				</div>
				{now ? (
					<div>
						<Commit d={now} />
						<Lineage d={now} />
						<Health d={now} />
					</div>
				) : (
					<p className="mute">Nothing deployed yet</p>
				)}
				<div className="acts">
					{now && <DeploymentActions d={now} slug={slug} envs={envs} />}
					<button
						type="button"
						className="icon-btn"
						aria-label={`Rules for ${env.name}`}
						title={`Rules for ${env.name}`}
						onClick={onRules}
					>
						<SlidersHorizontal size={18} />
					</button>
				</div>
			</div>
			{waiting.map((d) => (
				<Waiting key={d.id} d={d} />
			))}
		</article>
	);
}

function Commit({ d }: { d: Deployment }) {
	return (
		<span className="en-commit">
			<Link to={`/runs/${d.run_id}`} title={d.job_name}>
				run #{d.run_number}
			</Link>{" "}
			<code title={d.sha}>{shortSha(d.sha)}</code> from {refName(d.ref)}, {relTime(d.created_at)}
		</span>
	);
}

function Lineage({ d }: { d: Deployment }) {
	if (d.rollback_of) return <small>rollback of {shortSha(d.rollback_of)}</small>;
	if (d.promoted_from_env) return <small>from {d.promoted_from_env}</small>;
	return null;
}

function Health({ d }: { d: Deployment }) {
	return (
		<small
			className={`health ${d.health_status || ""}`}
			title={d.health_detail || d.health_url || undefined}
		>
			{d.health_status === "pending" ? "checking health" : d.health_status}
		</small>
	);
}

function AddEnvironment({ slug, onClose }: { slug: string; onClose: () => void }) {
	const qc = useQueryClient();
	const [guarded, setGuarded] = useState(false);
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
		put.mutate({
			name: String(fd.get("name")).trim(),
			protected: guarded,
			required_approvals: guarded ? Math.max(1, Number(fd.get("approvals") || 1)) : 0,
		});
	};
	return (
		<Dialog title="Add environment" onClose={onClose}>
			<form onSubmit={submit} className="fan-form">
				<label className="field">
					Name
					<Input
						name="name"
						placeholder="production"
						required
						pattern="[^\s=]+"
						title="No spaces or ="
					/>
				</label>
				<div>
					<Setting label="Ask before deploying here">
						<Switch label="Ask before deploying here" on={guarded} onChange={setGuarded} />
					</Setting>
					{guarded && (
						<Setting label="Approvals needed">
							<Input
								name="approvals"
								type="number"
								min={1}
								max={6}
								defaultValue={1}
								className="num"
								aria-label="Approvals needed"
							/>
						</Setting>
					)}
				</div>
				{put.error && (
					<p className="form-err" role="alert">
						{put.error.message}
					</p>
				)}
				<div className="acts">
					<Button type="submit" variant="primary" disabled={put.isPending}>
						Add environment
					</Button>
				</div>
			</form>
		</Dialog>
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

/** What has to happen before a job may deploy here. Every change saves itself. */
function Rules({ slug, env, onClose }: { slug: string; env: Environment; onClose: () => void }) {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const [asking, setAsking] = useState(false);
	const refresh = () => qc.invalidateQueries({ queryKey: ["environments", slug] });
	const put = useMutation({
		mutationFn: async (body: EnvRule) =>
			unwrap(
				await client.PUT("/projects/{project}/environments/{name}", {
					params: { path: { project: slug, name: env.name } },
					body,
				}),
			),
		onSuccess: refresh,
	});
	const del = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.DELETE("/projects/{project}/environments/{name}", {
					params: { path: { project: slug, name: env.name } },
				}),
			),
		onSuccess: () => {
			onClose();
			refresh();
		},
	});
	const save = (patch: Partial<EnvRule>) => {
		const next: EnvRule = {
			protected: env.protected,
			required_approvals: env.required_approvals,
			reviewer_emails: env.reviewer_emails ?? [],
			wait_minutes: env.wait_minutes ?? 0,
			branch_policy: env.branch_policy || "all",
			branch_patterns: env.branch_patterns ?? [],
			...patch,
		};
		// Protected with nothing to pass would protect nothing.
		if (
			next.protected &&
			next.required_approvals < 1 &&
			next.wait_minutes < 1 &&
			next.branch_policy !== "selected"
		) {
			next.required_approvals = 1;
		}
		put.mutate(next);
	};
	const off = !canAdmin || put.isPending;
	const error = put.error ?? del.error;
	return (
		<Dialog title={`Rules for ${env.name}`} onClose={onClose}>
			{!canAdmin && (
				<p className="muted-note" role="note">
					Read-only. {ADMIN_ONLY_TITLE} to change these.
				</p>
			)}
			<Setting label="Protected" hint="Jobs stop at the gate until the rules below are met.">
				<Switch
					label="Protected"
					on={env.protected}
					disabled={off}
					onChange={(on) => save({ protected: on })}
				/>
			</Setting>
			{env.protected && (
				<>
					<Setting label="Approvals needed">
						<select
							className="fsel"
							aria-label="Approvals needed"
							value={env.required_approvals}
							disabled={off}
							onChange={(e) => save({ required_approvals: Number(e.target.value) })}
						>
							{[0, 1, 2, 3, 4, 5, 6].map((n) => (
								<option key={n} value={n}>
									{n === 0 ? "None" : n}
								</option>
							))}
						</select>
					</Setting>
					<Setting label="Who can approve" hint="Emails, separated by commas">
						<CommitInput
							label="Who can approve"
							value={(env.reviewer_emails ?? []).join(", ")}
							placeholder="Any member"
							disabled={off}
							onCommit={(v) => save({ reviewer_emails: splitList(v) })}
						/>
					</Setting>
					<Setting label="Wait before deploying" hint="Minutes">
						<CommitInput
							label="Minutes to wait before deploying"
							type="number"
							min={0}
							className="num"
							value={String(env.wait_minutes ?? 0)}
							disabled={off}
							onCommit={(v) => save({ wait_minutes: Math.max(0, Number(v) || 0) })}
						/>
					</Setting>
					<Setting label="Branches that may deploy">
						<select
							className="fsel"
							aria-label="Branches that may deploy"
							value={env.branch_policy || "all"}
							disabled={off}
							onChange={(e) => save({ branch_policy: e.target.value as EnvRule["branch_policy"] })}
						>
							<option value="all">Every branch</option>
							<option value="selected">Only these</option>
						</select>
						{env.branch_policy === "selected" && (
							<CommitInput
								label="Branch names or patterns"
								value={(env.branch_patterns ?? []).join(", ")}
								placeholder="main, release/*"
								disabled={off}
								onCommit={(v) => save({ branch_patterns: splitList(v) })}
							/>
						)}
					</Setting>
				</>
			)}
			{error && (
				<p className="form-err" role="alert">
					{error.message}
				</p>
			)}
			<div className="acts dialog-acts">
				{asking ? (
					<>
						<p className="en-ask">Its deployment history goes with it.</p>
						<button
							type="button"
							className="btn danger"
							disabled={del.isPending}
							onClick={() => del.mutate()}
						>
							Delete {env.name}
						</button>
						<button type="button" className="btn" onClick={() => setAsking(false)}>
							Keep it
						</button>
					</>
				) : (
					<button
						type="button"
						className="btn danger"
						disabled={!canAdmin}
						title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
						onClick={() => setAsking(true)}
					>
						Delete environment
					</button>
				)}
			</div>
		</Dialog>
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
	return `${Math.max(1, Math.round(ms / 60000))} min left to wait`;
}

function useRefreshDeployments(d: Deployment) {
	const qc = useQueryClient();
	return () => {
		qc.invalidateQueries({ queryKey: ["deployments"] });
		qc.invalidateQueries({ queryKey: ["run", d.run_id] });
	};
}

/** A deployment held at the gate, with the yes and the no beside it. */
function Waiting({ d }: { d: Deployment }) {
	const { user, canWrite } = useAuth();
	const refresh = useRefreshDeployments(d);
	const allowed = reviewerCanAct(d.reviewer_emails, user?.email ?? "", user?.role ?? "");
	const act = useMutation({
		mutationFn: async (op: "approve" | "reject") => {
			const params = { params: { path: { id: d.job_id } } };
			return op === "approve"
				? unwrap(await client.POST("/jobs/{id}/approve", params))
				: unwrap(await client.POST("/jobs/{id}/reject", params));
		},
		onSuccess: refresh,
	});
	const people = waitingOnPeople(d);
	const why = [
		people && `${(d.approvals ?? []).length} of ${d.required_approvals} approved`,
		waitLeft(d.wait_until),
	].filter(Boolean);
	const off = act.isPending || !canWrite;
	const title = canWrite ? undefined : WRITE_ONLY_TITLE;
	return (
		<div className="en-wait">
			<div>
				<b>{people ? "Waiting for approval" : "Waiting"}</b>
				<Commit d={d} />
				<Lineage d={d} />
			</div>
			<small>{why.join(", ")}</small>
			{allowed ? (
				<div className="acts">
					{people && (
						<button
							type="button"
							className="btn solid"
							disabled={off}
							title={title}
							onClick={() => act.mutate("approve")}
						>
							Approve
						</button>
					)}
					<button
						type="button"
						className="btn danger"
						disabled={off}
						title={title}
						onClick={() => act.mutate("reject")}
					>
						Reject
					</button>
				</div>
			) : (
				<small>{d.reviewer_emails.join(", ")} can approve this</small>
			)}
			{act.error && (
				<p className="form-err" role="alert">
					{act.error.message}
				</p>
			)}
		</div>
	);
}

function DeploymentActions({
	d,
	slug,
	envs,
}: {
	d: Deployment;
	slug: string;
	envs: Environment[];
}) {
	const { canWrite } = useAuth();
	const refresh = useRefreshDeployments(d);
	const [target, setTarget] = useState("");
	const others = envs.filter((e) => e.name !== d.environment_name);
	const rollback = useMutation({
		mutationFn: async () =>
			unwrap(
				await client.POST("/deployments/{id}/rollback", {
					params: { path: { id: d.id } },
					body: {},
				}),
			),
		onSuccess: refresh,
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
			setTarget("");
			refresh();
		},
	});
	const error = rollback.error ?? promote.error;
	return (
		<div className="acts en-acts">
			{d.status === "success" && others.length > 0 && (
				<span className="promote">
					<select
						className="fsel"
						value={target}
						disabled={!canWrite || promote.isPending}
						title={canWrite ? undefined : WRITE_ONLY_TITLE}
						aria-label={`Promote ${d.environment_name} deployment to`}
						onChange={(e) => setTarget(e.target.value)}
					>
						<option value="">Promote to</option>
						{others.map((e) => (
							<option key={e.id} value={e.name}>
								{e.name}
							</option>
						))}
					</select>
					<button
						type="button"
						className="btn"
						disabled={!target || promote.isPending || !canWrite}
						title={canWrite ? undefined : WRITE_ONLY_TITLE}
						onClick={() => target && promote.mutate(target)}
					>
						Promote
					</button>
				</span>
			)}
			{(d.status === "success" || d.status === "failure") && (
				<button
					type="button"
					className="btn"
					disabled={rollback.isPending || !canWrite}
					title={canWrite ? "Deploy the last successful version again" : WRITE_ONLY_TITLE}
					onClick={() => rollback.mutate()}
				>
					Roll back
				</button>
			)}
			{error && (
				<p className="form-err" role="alert">
					{error.message}
				</p>
			)}
		</div>
	);
}
