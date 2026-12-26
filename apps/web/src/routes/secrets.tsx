import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { Braces, Check, Copy, KeyRound, Trash2 } from "lucide-react";
import { ADMIN_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { relTime } from "../lib/format";
import type { ProjectVar, SecretSummary } from "../lib/types";
import { ConfirmButton, Dialog } from "../components/fan/dialog";
import { ProjectTile } from "../components/fan/marks";
import { Branch, Leaf, Tree } from "../components/fan/tree";
import { Button, EmptyState, Input, Spinner } from "../components/ui";

const STALE = 90 * 86_400_000;

// Secrets are scoped org to project to environment. The API filters by
// ?project=<slug>&environment=<name>; an unscoped read returns org and
// project secrets (environment-scoped rows need both params).
function queryFromQs(qs: string): { project?: string; environment?: string } {
	const p = new URLSearchParams(qs);
	const query: { project?: string; environment?: string } = {};
	const project = p.get("project");
	const environment = p.get("environment");
	if (project) query.project = project;
	if (environment) query.environment = environment;
	return query;
}
export function SecretsPage() {
	const qc = useQueryClient();
	const { canAdmin } = useAuth();
	const [params, setParams] = useSearchParams();
	const project = params.get("project") ?? "";
	const environment = params.get("environment") ?? "";

	const { data: projects } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const projectList = projects?.projects ?? [];
	const slug = projectList.some((p) => p.slug === project) ? project : "";

	// Latest-version diagnostics per workflow - used to surface setup hints
	// (e.g. the ghcr-token warning) on this page, not just after a sync.
	const workflows = useQuery({
		queryKey: ["workflows", slug],
		enabled: slug !== "",
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/workflows", {
					params: { path: { project: slug } },
				}),
			),
	});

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
	const envNames = (envs.data?.environments ?? []).map((e) => e.name);
	const env = envNames.includes(environment) ? environment : "";

	const scopeQs = (() => {
		const p = new URLSearchParams();
		if (slug) p.set("project", slug);
		if (env) p.set("environment", env);
		const s = p.toString();
		return s ? `?${s}` : "";
	})();

	const { data, isLoading, error } = useQuery({
		queryKey: ["secrets", scopeQs],
		queryFn: async () =>
			unwrap(await client.GET("/secrets", { params: { query: queryFromQs(scopeQs) } })),
	});

	const [adding, setAdding] = useState<"secret" | "variable" | null>(null);
	const [editingVar, setEditingVar] = useState<ProjectVar | null>(null);
	const [rotating, setRotating] = useState<SecretSummary | null>(null);
	const [q, setQ] = useState("");

	const put = useMutation({
		mutationFn: async ({ name, value, qs }: { name: string; value: string; qs: string }) =>
			unwrap(
				await client.PUT("/secrets/{name}", {
					params: { path: { name }, query: queryFromQs(qs) },
					body: { value },
				}),
			),
		onSuccess: () => {
			setAdding(null);
			setRotating(null);
			qc.invalidateQueries({ queryKey: ["secrets"] });
		},
	});
	const del = useMutation({
		mutationFn: async ({ name, qs }: { name: string; qs: string }) =>
			unwrap(
				await client.DELETE("/secrets/{name}", {
					params: { path: { name }, query: queryFromQs(qs) },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["secrets"] }),
	});

	const nameOf = (s: string) => projectList.find((p) => p.slug === s)?.name ?? s;
	// A row shown in the unscoped list may still be project-scoped - writes
	// must carry that scope or the upsert lands at org level / the delete
	// hits the wrong same-named row.
	const slugByID = new Map(projectList.map((p) => [p.id, p.slug]));
	const rowQs = (s: SecretSummary) => {
		// Environment-scoped rows only appear under the matching env scope;
		// the summary carries the env id, not its name, so keep the page scope.
		if (s.environment_id) return scopeQs;
		const slugFor = s.project_id ? slugByID.get(s.project_id) : undefined;
		if (!slugFor) return scopeQs;
		const p = new URLSearchParams({ project: slugFor });
		return `?${p.toString()}`;
	};

	const { data: varData } = useQuery({
		queryKey: ["vars", slug],
		enabled: slug !== "",
		queryFn: async () =>
			unwrap(await client.GET("/vars", { params: { query: { project: slug } } })),
	});
	const putVar = useMutation({
		mutationFn: async ({ name, value }: { name: string; value: string }) =>
			unwrap(
				await client.PUT("/vars/{name}", {
					params: { path: { name }, query: { project: slug } },
					body: { value },
				}),
			),
		onSuccess: () => {
			setAdding(null);
			setEditingVar(null);
			void qc.invalidateQueries({ queryKey: ["vars", slug] });
		},
	});
	const delVar = useMutation({
		mutationFn: async (name: string) =>
			unwrap(
				await client.DELETE("/vars/{name}", {
					params: { path: { name }, query: { project: slug } },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["vars", slug] }),
	});

	// group by scope: organization first, then each project alphabetically
	const groups = useMemo(() => {
		const out = new Map<
			string,
			{ label: string; slug?: string; envName?: string; items: SecretSummary[] }
		>();
		const needle = q.trim().toLowerCase();
		for (const s of data?.secrets ?? []) {
			if (needle && !s.name.toLowerCase().includes(needle)) continue;
			const scopeSlug = s.project_id ? slugByID.get(s.project_id) : undefined;
			const envLabel = s.environment_id ? env : undefined;
			const key = envLabel ? `${scopeSlug ?? slug}/${envLabel}` : (scopeSlug ?? "_org");
			if (!out.has(key)) {
				out.set(key, {
					label: envLabel ? `${scopeSlug ?? slug} / ${envLabel}` : (scopeSlug ?? "organization"),
					slug: scopeSlug,
					envName: envLabel,
					items: [],
				});
			}
			out.get(key)!.items.push(s);
		}
		return [...out.values()].sort((a, b) =>
			a.label === "organization"
				? -1
				: b.label === "organization"
					? 1
					: a.label.localeCompare(b.label),
		);
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [data, q]);

	const allSecrets = data?.secrets ?? [];
	const stale = allSecrets.filter((s) => Date.now() - Date.parse(s.updated_at) > STALE).length;
	const needle = q.trim().toLowerCase();
	const vars = (varData?.vars ?? []).filter((v) => v.name.toLowerCase().includes(needle));

	// ghcr-token diagnostics mean a workflow pushes to GHCR with GITHUB_TOKEN,
	// which KERN's installation tokens cannot do, so nudge toward GHCR_TOKEN.
	const needsGhcrToken =
		slug !== "" &&
		(workflows.data?.workflows ?? []).some((w) =>
			(w.diagnostics ?? []).some((d) => d.code === "ghcr-token"),
		) &&
		!allSecrets.some((s) => s.name === "GHCR_TOKEN");
	const scope = slug ? (env ? `${env} in ${slug}` : slug) : "every project";
	const locked = canAdmin ? undefined : ADMIN_ONLY_TITLE;
	const failed = error ?? del.error ?? delVar.error;

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Secrets</h1>
					<p>
						Encrypted, given only to trusted runs and hidden in logs.
						{stale > 0 && ` ${stale} ${stale === 1 ? "has" : "have"} not changed for 90 days.`}
					</p>
				</div>
				<div className="pha">
					{slug && (
						<Button onClick={() => setAdding("variable")} disabled={!canAdmin} title={locked}>
							Add variable
						</Button>
					)}
					<Button
						variant="primary"
						onClick={() => setAdding("secret")}
						disabled={!canAdmin}
						title={locked}
					>
						Add secret
					</Button>
				</div>
			</header>
			{!canAdmin && (
				<p className="mute lead-note" role="note">
					Read-only. {ADMIN_ONLY_TITLE} to add, rotate or delete secrets.
				</p>
			)}
			{failed && (
				<p className="form-err" role="alert">
					{failed.message}
				</p>
			)}
			<div className="filters">
				<select
					className="fld up"
					value={slug}
					onChange={(e) => setParams(e.target.value ? { project: e.target.value } : {})}
					aria-label="Project"
				>
					<option value="">Every project</option>
					{projectList.map((p) => (
						<option key={p.id} value={p.slug}>
							{p.name}
						</option>
					))}
				</select>
				{slug && envNames.length > 0 && (
					<select
						className="fld up"
						value={env}
						onChange={(e) =>
							setParams(
								e.target.value ? { project: slug, environment: e.target.value } : { project: slug },
							)
						}
						aria-label="Environment"
					>
						<option value="">Whole project</option>
						{envNames.map((n) => (
							<option key={n} value={n}>
								{n}
							</option>
						))}
					</select>
				)}
				{allSecrets.length + (varData?.vars.length ?? 0) > 0 && (
					<input
						className="fld up"
						placeholder="Name"
						aria-label="Filter secrets by name"
						type="search"
						value={q}
						onChange={(e) => setQ(e.target.value)}
					/>
				)}
			</div>
			{needsGhcrToken && (
				<section className="note">
					<p>
						<b>Pushing to ghcr.io needs its own token.</b> A workflow in {slug} pushes with{" "}
						<code>GITHUB_TOKEN</code>, and GitHub does not allow that. Create a classic token with{" "}
						<code>write:packages</code>, save it here as <code>GHCR_TOKEN</code> and use{" "}
						<code>{"${{ secrets.GHCR_TOKEN }}"}</code> to log in.
					</p>
				</section>
			)}
			{isLoading ? (
				<Spinner />
			) : allSecrets.length === 0 && vars.length === 0 ? (
				!error && (
					<EmptyState
						title={`No secrets for ${scope}`}
						hint="Save a token or password here and use it in a workflow as secrets.NAME. Nobody can read it back."
					/>
				)
			) : (
				<Tree cols="minmax(0,1.2fr) minmax(0,1fr) auto">
					{groups.map((g) => (
						<Branch
							key={g.label}
							node={g.slug ? <ProjectTile slug={g.slug} size={40} /> : undefined}
							icon={<KeyRound />}
							title={
								g.slug ? <Link to={`/projects/${g.slug}`}>{nameOf(g.slug)}</Link> : "Every project"
							}
							note={g.envName ? `Only in ${g.envName}` : undefined}
						>
							{g.items.map((s) => {
								const old = Date.now() - Date.parse(s.updated_at) > STALE;
								return (
									<Leaf key={s.id} tone={old ? "approval" : undefined}>
										<code>{s.name}</code>
										<span className={old ? "warn-text" : undefined}>
											{old ? "Not changed since" : "Changed"} {relTime(s.updated_at)}
										</span>
										<div className="acts">
											<CopyIcons kind="secrets" name={s.name} />
											<Button
												disabled={!canAdmin}
												title={locked}
												aria-label={canAdmin ? `Rotate ${s.name}` : ADMIN_ONLY_TITLE}
												onClick={() => setRotating(s)}
											>
												Rotate
											</Button>
											<ConfirmButton
												className="icon-btn"
												ask={`Delete ${s.name}?`}
												hint="Workflows that use it get an empty value from then on."
												action="Delete secret"
												disabled={del.isPending || !canAdmin}
												title={locked ?? "Delete"}
												aria-label={canAdmin ? `Delete ${s.name}` : ADMIN_ONLY_TITLE}
												onConfirm={() => del.mutate({ name: s.name, qs: rowQs(s) })}
											>
												<Trash2 size={17} aria-hidden="true" />
											</ConfirmButton>
										</div>
									</Leaf>
								);
							})}
						</Branch>
					))}
					{vars.length > 0 && (
						<Branch
							icon={<Braces />}
							title="Variables"
							note={`Plain text, passed to every run of ${nameOf(slug)}`}
						>
							{vars.map((v) => (
								<Leaf key={v.id}>
									<code>{v.name}</code>
									<code className="val" title={v.value}>
										{v.value}
									</code>
									<div className="acts">
										<CopyIcons kind="vars" name={v.name} />
										<Button
											disabled={!canAdmin}
											title={locked}
											aria-label={canAdmin ? `Edit ${v.name}` : ADMIN_ONLY_TITLE}
											onClick={() => setEditingVar(v)}
										>
											Edit
										</Button>
										<ConfirmButton
											className="icon-btn"
											ask={`Delete ${v.name}?`}
											hint="Workflows that use it get an empty value from then on."
											action="Delete variable"
											disabled={delVar.isPending || !canAdmin}
											title={locked ?? "Delete"}
											aria-label={canAdmin ? `Delete ${v.name}` : ADMIN_ONLY_TITLE}
											onConfirm={() => delVar.mutate(v.name)}
										>
											<Trash2 size={17} aria-hidden="true" />
										</ConfirmButton>
									</div>
								</Leaf>
							))}
						</Branch>
					)}
				</Tree>
			)}
			{adding === "secret" && canAdmin && (
				<Dialog title={`Add a secret for ${scope}`} onClose={() => setAdding(null)}>
					<ValueForm
						action="Add secret"
						secret
						busy={put.isPending}
						error={put.error?.message}
						onSubmit={(name, value) => put.mutate({ name, value, qs: scopeQs })}
					/>
				</Dialog>
			)}
			{adding === "variable" && canAdmin && (
				<Dialog title={`Add a variable for ${slug}`} onClose={() => setAdding(null)}>
					<ValueForm
						action="Add variable"
						busy={putVar.isPending}
						error={putVar.error?.message}
						onSubmit={(name, value) => putVar.mutate({ name, value })}
					/>
				</Dialog>
			)}
			{rotating && canAdmin && (
				<Dialog title={`Rotate ${rotating.name}`} onClose={() => setRotating(null)}>
					<ValueForm
						action="Save new value"
						name={rotating.name}
						secret
						busy={put.isPending}
						error={put.error?.message}
						onSubmit={(name, value) => put.mutate({ name, value, qs: rowQs(rotating) })}
					/>
				</Dialog>
			)}
			{editingVar && canAdmin && (
				<Dialog title={`Edit ${editingVar.name}`} onClose={() => setEditingVar(null)}>
					<ValueForm
						action="Save variable"
						name={editingVar.name}
						value={editingVar.value}
						busy={putVar.isPending}
						error={putVar.error?.message}
						onSubmit={(name, value) => putVar.mutate({ name, value })}
					/>
				</Dialog>
			)}
		</div>
	);
}

function CopyIcons({ kind, name }: { kind: "secrets" | "vars"; name: string }) {
	const [copied, setCopied] = useState("");
	const copy = async (text: string) => {
		await navigator.clipboard.writeText(text);
		setCopied(text);
		setTimeout(() => setCopied(""), 1600);
	};
	const snippet = `\${{ ${kind}.${name} }}`;
	return (
		<>
			<button
				type="button"
				className="icon-btn"
				title="Copy the name"
				aria-label={`Copy name ${name}`}
				onClick={() => void copy(name)}
			>
				{copied === name ? (
					<Check size={17} aria-hidden="true" />
				) : (
					<Copy size={17} aria-hidden="true" />
				)}
			</button>
			<button
				type="button"
				className="icon-btn"
				title={`Copy ${snippet}`}
				aria-label={`Copy workflow snippet ${kind}.${name}`}
				onClick={() => void copy(snippet)}
			>
				{copied === snippet ? (
					<Check size={17} aria-hidden="true" />
				) : (
					<Braces size={17} aria-hidden="true" />
				)}
			</button>
		</>
	);
}

function ValueForm({
	action,
	name,
	value,
	secret,
	busy,
	error,
	onSubmit,
}: {
	action: string;
	/** Fixed when a value is replaced. */
	name?: string;
	value?: string;
	secret?: boolean;
	busy: boolean;
	error?: string;
	onSubmit: (name: string, value: string) => void;
}) {
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		onSubmit(name ?? String(fd.get("name")), String(fd.get("value")));
	};
	return (
		<form onSubmit={submit} className="fan-form">
			{!name && (
				<label className="field">
					Name
					<Input
						name="name"
						placeholder="DEPLOY_KEY"
						required
						pattern="[^\s=]+"
						title="No spaces and no equals sign"
						autoComplete="off"
					/>
				</label>
			)}
			<label className="field">
				Value
				<Input
					name="value"
					type={secret ? "password" : "text"}
					defaultValue={value}
					required
					autoComplete="new-password"
				/>
			</label>
			{error && (
				<p className="form-err" role="alert">
					{error}
				</p>
			)}
			<div className="acts">
				<Button type="submit" variant="primary" disabled={busy}>
					{busy ? "Saving..." : action}
				</Button>
			</div>
		</form>
	);
}
