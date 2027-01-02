import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { ChevronDown, Server, SlidersHorizontal, UserRound, Workflow, Plug } from "lucide-react";
import { Link, useLocation, useNavigate, useOutletContext } from "react-router-dom";
import { ConfirmButton, CopyLine } from "../components/fan/dialog";
import { CommitInput, Setting, Switch } from "../components/fan/setting";
import { Branch, Tree } from "../components/fan/tree";
import { RuntimeSettingsPanel } from "../components/settings/runtime-panel";
import type { DensityChoice, RefreshChoice, ShellContext, ThemeChoice } from "../components/layout";
import { Button, Input, KV, Spinner } from "../components/ui";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { relTime } from "../lib/format";
import { connectGitHubApp } from "../lib/github";
import type { Member } from "../lib/types";

type Role = Member["role"];
type OrgSettingsPatch = {
	self_heal?: "off" | "approve" | "auto";
	public_ci?: "on" | "off";
	auto_update?: "on" | "off";
	auto_concurrency?: "on" | "off";
	runner_autostart?: "on" | "off";
	disk_alert_pct?: string;
	max_transient_retries?: string;
	notify_url?: string;
	notify_secret?: string;
	notify_events?: string;
	notify_format?: "kern" | "slack";
	toolset?: string;
};

function useOrgSettings() {
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const save = useMutation({
		mutationFn: async (body: OrgSettingsPatch) => unwrap(await client.PUT("/settings", { body })),
		onSuccess: () => {
			for (const key of ["settings", "notifications", "update"])
				qc.invalidateQueries({ queryKey: [key] });
		},
	});
	return { data, save };
}

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

export function SettingsPage() {
	const { canAdmin } = useAuth();
	const { data, save } = useOrgSettings();
	const locked = !canAdmin || save.isPending || !data;
	const title = canAdmin ? undefined : ADMIN_ONLY_TITLE;
	const onOff = (key: keyof OrgSettingsPatch, label: string, hint: ReactNode, fallback = "off") => (
		<One label={label} hint={hint}>
			<Switch
				label={label}
				on={((data as Record<string, unknown> | undefined)?.[key] ?? fallback) === "on"}
				disabled={locked}
				title={title}
				onChange={(on) => save.mutate({ [key]: on ? "on" : "off" })}
			/>
		</One>
	);

	return (
		<div className="pg settings-pg">
			<header className="ph">
				<h1>Settings</h1>
				<div className="pha">
					<Link className="btn" to="/connect">
						Connect an agent
					</Link>
				</div>
			</header>
			{!canAdmin && (
				<p className="muted-note lead-note" role="note">
					You can change your own settings. The rest {ADMIN_ONLY_TITLE.toLowerCase()}.
				</p>
			)}
			{save.error && (
				<p className="form-err" role="alert">
					{save.error.message}
				</p>
			)}
			<Tree>
				<Branch title="You" icon={<UserRound />}>
					<Appearance />
					<SessionsFold />
					<TokensFold />
				</Branch>

				<Branch title="Runs" icon={<Workflow />}>
					<One
						label="Fix known failures"
						hint="Only fixes from KERN's own list, and each is logged."
					>
						<select
							className="fsel"
							aria-label="Fix known failures"
							value={data?.self_heal ?? "off"}
							disabled={locked}
							title={title}
							onChange={(e) =>
								save.mutate({ self_heal: e.target.value as "off" | "approve" | "auto" })
							}
						>
							<option value="off">Only explain them</option>
							<option value="approve">Ask me first</option>
							<option value="auto">Fix and retry once</option>
						</select>
					</One>
					<One
						label="Retry after a network or machine fault"
						hint="The job goes to another machine."
					>
						<select
							className="fsel"
							aria-label="Retry after a network or machine fault"
							value={data?.max_transient_retries ?? "1"}
							disabled={locked}
							title={title}
							onChange={(e) => save.mutate({ max_transient_retries: e.target.value })}
						>
							{[0, 1, 2, 3, 5, 10].map((n) => (
								<option key={n} value={String(n)}>
									{n === 0 ? "Never" : n === 1 ? "Once" : `Up to ${n} times`}
								</option>
							))}
						</select>
					</One>
					{onOff(
						"auto_concurrency",
						"Cancel a run when a newer commit arrives",
						<>
							For workflows without their own <code>concurrency:</code> block.
						</>,
						"on",
					)}
					{onOff(
						"public_ci",
						"Open run pages without signing in",
						"Links from GitHub checks show status, jobs and step names. Logs stay private.",
					)}
				</Branch>

				<Branch title="Machines" icon={<Server />}>
					<One label="Warn when free disk drops below" hint="0 turns the warning off.">
						<CommitInput
							label="Percent of free disk to warn at"
							type="number"
							min={0}
							max={100}
							className="num"
							value={data?.disk_alert_pct ?? "10"}
							disabled={locked}
							onCommit={(v) => save.mutate({ disk_alert_pct: v || "0" })}
						/>
						<span>%</span>
					</One>
					<One
						label="Tools every host should have"
						hint="Checked on machines that run jobs without Docker."
					>
						<CommitInput
							label="Tools every host should have"
							placeholder="go, node, docker"
							value={data?.toolset ?? ""}
							disabled={locked}
							onCommit={(v) => save.mutate({ toolset: v })}
						/>
					</One>
					{onOff(
						"runner_autostart",
						"Start machines when jobs wait",
						"Needs a scaler on the host. Each machine can opt out on the Fleet page.",
						"on",
					)}
				</Branch>

				<Branch title="People and connections" icon={<Plug />}>
					<MembersFold />
					<GitHubFold />
					<NotifyFold />
					<Fold id="s-orgs" title="Organizations" hint="Every organization you belong to">
						<OrganizationsCard />
					</Fold>
					<SSOFold />
				</Branch>

				<Branch title="This installation" icon={<SlidersHorizontal />}>
					<UpdateFold />
					<Fold
						id="s-runtime"
						title="Runtime configuration"
						hint="Persisted overrides for images, retention, OIDC, GitHub, storage, and ENV sync"
					>
						<RuntimeSettingsPanel />
					</Fold>
					{onOff(
						"auto_update",
						"Install signed updates automatically",
						<>
							Machines started with <code>KERN_RUNNER_UPDATE=1</code> follow one at a time.
						</>,
					)}
					<AuditFold />
				</Branch>
			</Tree>
		</div>
	);
}

/** A setting with a single control sits right on its branch. */
function One({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
	return (
		<li className="leaf">
			<div className="leaf-row one">
				<Setting label={label} hint={hint}>
					{children}
				</Setting>
			</div>
		</li>
	);
}

/** A longer one opens in place. The address remembers which, so it can be linked. */
function Fold({
	id,
	title,
	hint,
	tone,
	children,
}: {
	id: string;
	title: string;
	hint?: ReactNode;
	tone?: "failed" | "approval";
	children: ReactNode;
}) {
	const { hash } = useLocation();
	const nav = useNavigate();
	const open = hash === `#${id}`;
	const [el, setEl] = useState<HTMLElement | null>(null);
	// Arriving by link: bring the section into view. A click leaves the page where it is.
	useEffect(() => {
		if (el && window.location.hash === `#${id}`) el.scrollIntoView({ block: "center" });
	}, [el, id]);
	return (
		<li ref={setEl} id={id} className={`leaf${tone ? ` ${tone}` : ""}${open ? " open" : ""}`}>
			<button
				type="button"
				className="leaf-row fold"
				aria-expanded={open}
				onClick={() => nav({ hash: open ? "" : id }, { replace: true, preventScrollReset: true })}
			>
				<b>{title}</b>
				<span>{hint}</span>
				<ChevronDown size={18} aria-hidden="true" />
			</button>
			{open && <div className="leaf-more">{children}</div>}
		</li>
	);
}

function Err({ of }: { of: (Error | null | undefined)[] }) {
	const error = of.find(Boolean);
	return error ? (
		<p className="form-err" role="alert">
			{error.message}
		</p>
	) : null;
}

function Choice<T extends string>({
	label,
	value,
	options,
	onChange,
	disabled,
}: {
	label: string;
	value: T;
	options: [T, string][];
	onChange: (v: T) => void;
	disabled: boolean;
}) {
	return (
		<div className="chips in-panel" role="group" aria-label={label}>
			{options.map(([id, text]) => (
				<button
					key={id}
					type="button"
					className="chip"
					aria-pressed={value === id}
					disabled={disabled}
					title={disabled ? WRITE_ONLY_TITLE : undefined}
					onClick={() => onChange(id)}
				>
					{text}
				</button>
			))}
		</div>
	);
}

function Appearance() {
	const { canWrite } = useAuth();
	const shell = useOutletContext<ShellContext>();
	return (
		<>
			<One label="Theme">
				<Choice<ThemeChoice>
					label="Theme"
					value={shell.theme}
					options={[
						["system", "System"],
						["paper", "Light"],
						["ink", "Dark"],
					]}
					disabled={!canWrite}
					onChange={shell.chooseTheme}
				/>
			</One>
			<One label="Text and spacing">
				<Choice<DensityChoice>
					label="Interface density"
					value={shell.density}
					options={[
						["comfortable", "Comfortable"],
						["compact", "Compact"],
					]}
					disabled={!canWrite}
					onChange={shell.chooseDensity}
				/>
			</One>
			<One label="Update live runs">
				<Choice<RefreshChoice>
					label="Live refresh cadence"
					value={shell.refreshMode}
					options={[
						["fast", "Fast"],
						["balanced", "Balanced"],
						["manual", "Manual"],
					]}
					disabled={!canWrite}
					onChange={shell.chooseRefreshMode}
				/>
			</One>
			<One label="Reduce motion">
				<Switch
					label="Reduce interface motion"
					on={shell.reduceMotion}
					disabled={!canWrite}
					title={canWrite ? undefined : WRITE_ONLY_TITLE}
					onChange={shell.chooseMotion}
				/>
			</One>
		</>
	);
}

function SessionsFold() {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["sessions"],
		queryFn: async () => unwrap(await client.GET("/auth/sessions")),
	});
	const revoke = useMutation({
		mutationFn: async (id: string) => {
			unwrap(await client.DELETE("/auth/sessions/{id}", { params: { path: { id } } }));
		},
		onSuccess: () => qc.invalidateQueries({ queryKey: ["sessions"] }),
	});
	const revokeOthers = useMutation({
		mutationFn: async () => {
			unwrap(await client.POST("/auth/sessions/revoke-others"));
		},
		onSuccess: () => qc.invalidateQueries({ queryKey: ["sessions"] }),
	});
	const sessions = data?.sessions ?? [];
	return (
		<Fold
			id="s-sessions"
			title="Where you are signed in"
			hint={data && plural(sessions.length, "place")}
		>
			{isLoading ? (
				<Spinner />
			) : (
				<ul className="lines">
					{sessions.map((s) => (
						<li key={s.id}>
							<b>{s.current ? "This device" : "Another device"}</b>
							<span>
								Signed in {relTime(s.created_at)}, ends {relTime(s.expires_at)}
							</span>
							<ConfirmButton
								className="btn"
								ask={s.current ? "Sign out here?" : "Sign that device out?"}
								hint={s.current ? "You will have to sign in again." : undefined}
								action="Sign out"
								disabled={revoke.isPending}
								onConfirm={() => revoke.mutate(s.id)}
							>
								Sign out
							</ConfirmButton>
						</li>
					))}
				</ul>
			)}
			{sessions.length > 1 && (
				<div className="acts">
					<ConfirmButton
						ask="Sign out everywhere else?"
						action="Sign out everywhere else"
						disabled={revokeOthers.isPending || !canWrite}
						title={canWrite ? undefined : WRITE_ONLY_TITLE}
						onConfirm={() => revokeOthers.mutate()}
					>
						Sign out everywhere else
					</ConfirmButton>
				</div>
			)}
			<Err of={[revoke.error, revokeOthers.error]} />
		</Fold>
	);
}

const SCOPES = [
	["read", "Read"],
	["write", "Run and change"],
	["admin", "Administer"],
] as const;

function TokensFold() {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["tokens"],
		queryFn: async () => unwrap(await client.GET("/auth/tokens")),
	});
	const [creating, setCreating] = useState(false);
	// The plaintext token comes back exactly once, so it stays until dismissed.
	const [minted, setMinted] = useState<string | null>(null);
	const create = useMutation({
		mutationFn: async (body: {
			name: string;
			scopes: ("read" | "write" | "admin")[];
			days: number;
			projects: string[];
			labels: string[];
			max_concurrent: number;
		}) => unwrap(await client.POST("/auth/tokens", { body })),
		onSuccess: (res) => {
			setMinted(res.token);
			setCreating(false);
			qc.invalidateQueries({ queryKey: ["tokens"] });
		},
	});
	const del = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/auth/tokens/{id}", { params: { path: { id } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["tokens"] }),
	});

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const scopes = SCOPES.map(([s]) => s).filter((s) => fd.get(`scope_${s}`));
		const csv = (name: string) =>
			String(fd.get(name) ?? "")
				.split(",")
				.map((s) => s.trim())
				.filter(Boolean);
		create.mutate({
			name: String(fd.get("name")).trim(),
			scopes: scopes.length ? scopes : ["read"],
			days: parseInt(String(fd.get("days")), 10) || 0,
			projects: csv("projects"),
			labels: csv("labels"),
			max_concurrent: parseInt(String(fd.get("concurrency")), 10) || 0,
		});
	};
	const tokens = data?.tokens ?? [];

	return (
		<Fold
			id="s-tokens"
			title="API tokens"
			hint={
				data && (tokens.length ? plural(tokens.length, "token") : "For the kern CLI and scripts")
			}
		>
			{minted && (
				<div className="made">
					<b>Copy the token now</b>
					<p>KERN does not show it again.</p>
					<CopyLine text={minted} label="Copy token" />
					<div className="acts">
						<button type="button" className="btn up" onClick={() => setMinted(null)}>
							I have it
						</button>
					</div>
				</div>
			)}
			{isLoading ? (
				<Spinner />
			) : (
				tokens.length > 0 && (
					<ul className="lines">
						{tokens.map((t) => (
							<li key={t.id}>
								<div>
									<b>{t.name}</b>
									<code>{t.prefix}...</code>
								</div>
								<span>
									{[
										t.scopes.join(", "),
										t.projects?.length && `only ${t.projects.join(", ")}`,
										t.labels?.length && `on ${t.labels.join(", ")}`,
										t.max_concurrent_jobs && `up to ${plural(t.max_concurrent_jobs, "job")}`,
										t.last_used_at ? `used ${relTime(t.last_used_at)}` : "never used",
										t.expires_at && `ends ${relTime(t.expires_at)}`,
									]
										.filter(Boolean)
										.join(", ")}
								</span>
								<ConfirmButton
									className="btn"
									ask={`Revoke ${t.name}?`}
									hint="Everything that uses it stops working at once."
									action="Revoke token"
									aria-label={`Revoke ${t.name}`}
									disabled={del.isPending || !canWrite}
									title={canWrite ? undefined : WRITE_ONLY_TITLE}
									onConfirm={() => del.mutate(t.id)}
								>
									Revoke
								</ConfirmButton>
							</li>
						))}
					</ul>
				)
			)}
			{creating ? (
				<form onSubmit={submit} className="form-grid">
					<label className="field">
						Name
						<Input name="name" placeholder="laptop" required autoFocus />
					</label>
					<label className="field">
						Days until it ends
						<Input name="days" type="number" min={0} placeholder="Never" />
					</label>
					<label className="field">
						Only these projects
						<Input name="projects" placeholder="All" />
					</label>
					<label className="field">
						Only machines labelled
						<Input name="labels" placeholder="Any" />
					</label>
					<label className="field">
						Jobs at once
						<Input name="concurrency" type="number" min={0} max={128} placeholder="No limit" />
					</label>
					<fieldset className="pick-flags wide">
						{SCOPES.map(([s, label]) => (
							<label key={s}>
								<input type="checkbox" name={`scope_${s}`} defaultChecked={s === "read"} />
								{label}
							</label>
						))}
					</fieldset>
					<div className="acts wide">
						<Button type="submit" variant="primary" disabled={create.isPending}>
							Create token
						</Button>
						<Button type="button" onClick={() => setCreating(false)}>
							Cancel
						</Button>
					</div>
				</form>
			) : (
				<div className="acts">
					<Button
						onClick={() => setCreating(true)}
						disabled={!canWrite}
						title={canWrite ? undefined : WRITE_ONLY_TITLE}
					>
						New token
					</Button>
				</div>
			)}
			<Err of={[create.error, del.error]} />
		</Fold>
	);
}

function MembersFold() {
	const { canAdmin, user } = useAuth();
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["members"],
		enabled: canAdmin,
		queryFn: async () => unwrap(await client.GET("/members")),
	});
	const [creating, setCreating] = useState(false);
	const refresh = () => qc.invalidateQueries({ queryKey: ["members"] });
	const create = useMutation({
		mutationFn: async (body: { email: string; name: string; password: string; role: Role }) =>
			unwrap(await client.POST("/members", { body })),
		onSuccess: () => {
			setCreating(false);
			refresh();
		},
	});
	const setRole = useMutation({
		mutationFn: async ({ id, role }: { id: string; role: Role }) =>
			unwrap(await client.PATCH("/members/{id}", { params: { path: { id } }, body: { role } })),
		onSuccess: refresh,
	});
	const del = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/members/{id}", { params: { path: { id } } })),
		onSuccess: refresh,
	});
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			email: String(fd.get("email")).trim(),
			name: String(fd.get("name")).trim(),
			password: String(fd.get("password")),
			role: String(fd.get("role")) as Role,
		});
	};
	const members = data?.members ?? [];
	return (
		<Fold
			id="s-members"
			title="Members"
			hint={
				canAdmin
					? data && plural(members.length, "person").replace("persons", "people")
					: "Admins only"
			}
		>
			{!canAdmin ? (
				<p className="muted-note" role="note">
					{ADMIN_ONLY_TITLE} to see and change members.
				</p>
			) : isLoading ? (
				<Spinner />
			) : (
				<>
					<ul className="lines">
						{members.map((m) => (
							<li key={m.id}>
								<div>
									<b>{m.name || m.email}</b>
									{m.id === user?.id && <span>you</span>}
								</div>
								<span>{m.name ? m.email : ""}</span>
								<div className="acts">
									<select
										className="fsel"
										aria-label={`Role for ${m.email}`}
										value={m.role}
										disabled={setRole.isPending}
										onChange={(e) => setRole.mutate({ id: m.id, role: e.target.value as Role })}
									>
										<option value="member">Member</option>
										<option value="admin">Admin</option>
										<option value="owner">Owner</option>
									</select>
									{m.id !== user?.id && (
										<ConfirmButton
											className="btn"
											ask={`Remove ${m.email}?`}
											hint="Their sessions and tokens stop working at once."
											action="Remove member"
											aria-label={`Remove ${m.email}`}
											disabled={del.isPending}
											onConfirm={() => del.mutate(m.id)}
										>
											Remove
										</ConfirmButton>
									)}
								</div>
							</li>
						))}
					</ul>
					{creating ? (
						<form onSubmit={submit} className="form-grid">
							<label className="field">
								Email
								<Input name="email" type="email" required autoFocus />
							</label>
							<label className="field">
								Name
								<Input name="name" />
							</label>
							<label className="field">
								Password, 8 characters or more
								<Input
									name="password"
									type="password"
									required
									minLength={8}
									autoComplete="new-password"
								/>
							</label>
							<label className="field">
								Role
								<select name="role" defaultValue="member">
									<option value="member">Member</option>
									<option value="admin">Admin</option>
									{user?.role === "owner" && <option value="owner">Owner</option>}
								</select>
							</label>
							<div className="acts wide">
								<Button type="submit" variant="primary" disabled={create.isPending}>
									Add member
								</Button>
								<Button type="button" onClick={() => setCreating(false)}>
									Cancel
								</Button>
							</div>
						</form>
					) : (
						<div className="acts">
							<Button onClick={() => setCreating(true)}>Add member</Button>
						</div>
					)}
				</>
			)}
			<Err of={[create.error, setRole.error, del.error]} />
		</Fold>
	);
}

function GitHubFold() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["github-app"],
		queryFn: async () => unwrap(await client.GET("/github-app/status")),
	});
	const connect = useMutation({ mutationFn: connectGitHubApp });
	const disconnect = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/github-app/{id}", { params: { path: { id } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["github-app"] }),
	});
	const apps = data?.apps ?? [];
	const connected = Boolean(data?.env_app) || apps.length > 0;
	return (
		<Fold
			id="s-github"
			title="GitHub"
			tone={data && !connected ? "approval" : undefined}
			hint={data && (connected ? "Connected" : "Not connected")}
		>
			<p className="muted-note">
				KERN reads repositories, receives webhooks and posts checks through a GitHub app.
			</p>
			{isLoading ? (
				<Spinner />
			) : (
				connected && (
					<ul className="lines">
						{data?.env_app && (
							<li>
								<b>App {data.env_app.app_id}</b>
								<span>Set on the KERN host. It is used before the others.</span>
							</li>
						)}
						{apps.map((a) => (
							<li key={a.id}>
								<a className="lnk" href={a.html_url} target="_blank" rel="noreferrer">
									{a.name}
								</a>
								<span>Added {relTime(a.created_at)}</span>
								<ConfirmButton
									className="btn"
									ask={`Disconnect ${a.name}?`}
									hint="KERN stops using its credentials. The app itself stays on GitHub."
									action="Disconnect"
									aria-label={`Disconnect ${a.name}`}
									title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
									disabled={disconnect.isPending || !canAdmin}
									onConfirm={() => disconnect.mutate(a.id)}
								>
									Disconnect
								</ConfirmButton>
							</li>
						))}
					</ul>
				)
			)}
			<div className="acts">
				<Button
					variant={connected ? "default" : "primary"}
					disabled={connect.isPending || !canAdmin}
					title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
					onClick={() => connect.mutate()}
				>
					{connected ? "Connect another organization" : "Connect GitHub"}
				</Button>
			</div>
			<Err of={[connect.error, disconnect.error]} />
		</Fold>
	);
}

function NotifyFold() {
	const { canAdmin } = useAuth();
	const { data, save } = useOrgSettings();
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const secret = String(fd.get("secret"));
		save.mutate({
			notify_url: String(fd.get("url")).trim(),
			notify_events: String(fd.get("events")).trim(),
			notify_format: String(fd.get("format")) as "kern" | "slack",
			...(secret ? { notify_secret: secret } : {}),
		});
	};
	return (
		<Fold
			id="s-notify"
			title="Report finished runs"
			hint={data && (data.notify_url ? data.notify_url : "Off")}
		>
			{data && (
				<form onSubmit={submit}>
					<fieldset
						className="form-grid"
						disabled={!canAdmin}
						title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
					>
						<label className="field wide">
							Send a webhook to
							<Input
								name="url"
								type="url"
								placeholder="https://hooks.example.com/kern"
								defaultValue={data.notify_url ?? ""}
							/>
						</label>
						<label className="field">
							Results to report
							<Input
								name="events"
								placeholder="All"
								title="For example failure, cancelled"
								defaultValue={data.notify_events ?? ""}
							/>
						</label>
						<label className="field">
							Format
							<select name="format" defaultValue={data.notify_format ?? "kern"}>
								<option value="kern">KERN</option>
								<option value="slack">Slack</option>
							</select>
						</label>
						<label className="field">
							Signing secret
							<Input
								name="secret"
								type="password"
								autoComplete="new-password"
								placeholder={data.notify_secret_set ? "Set, type to replace" : "None"}
							/>
						</label>
						<div className="acts wide">
							<Button type="submit" variant="primary" disabled={save.isPending}>
								Save
							</Button>
							<span role="status">{save.isSuccess && "Saved"}</span>
						</div>
					</fieldset>
				</form>
			)}
			<Err of={[save.error]} />
		</Fold>
	);
}

export function OrganizationsCard() {
	const qc = useQueryClient();
	const nav = useNavigate();
	const { data: meta } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	const { data, isLoading } = useQuery({
		queryKey: ["orgs"],
		queryFn: async () => unwrap(await client.GET("/orgs")),
	});
	const [creating, setCreating] = useState(false);
	const switchOrg = useMutation({
		mutationFn: async (orgId: string) =>
			unwrap(await client.POST("/auth/switch-org", { body: { org_id: orgId } })),
		onSuccess: () => {
			nav("/");
			void qc.resetQueries();
		},
	});
	const create = useMutation({
		mutationFn: async (body: { name: string; slug: string }) =>
			unwrap(await client.POST("/orgs", { body })),
		onSuccess: () => {
			setCreating(false);
			qc.invalidateQueries({ queryKey: ["orgs"] });
		},
	});
	const allowCreate = Boolean(meta?.allow_org_create);
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			name: String(fd.get("name")).trim(),
			slug: String(fd.get("slug")).trim(),
		});
	};
	return (
		<>
			{isLoading ? (
				<Spinner />
			) : (
				<ul className="lines">
					{(data?.orgs ?? []).map((o) => (
						<li key={o.id}>
							<div>
								<b>{o.name}</b>
								{o.active && <span className="tag">active</span>}
							</div>
							<span>{o.role}</span>
							{!o.active && (
								<Button disabled={switchOrg.isPending} onClick={() => switchOrg.mutate(o.id)}>
									Switch
								</Button>
							)}
						</li>
					))}
				</ul>
			)}
			{!allowCreate ? (
				meta && (
					<p className="muted-note" role="note">
						New organizations are turned off on this installation (KERN_ALLOW_ORG_CREATE=false).
					</p>
				)
			) : creating ? (
				<form onSubmit={submit} className="form-grid">
					<label className="field">
						Name
						<Input name="name" placeholder="organization name" required />
					</label>
					<label className="field">
						Short name in links
						<Input name="slug" placeholder="slug (optional)" pattern="[a-z0-9][a-z0-9-]*" />
					</label>
					<div className="acts wide">
						<Button type="submit" variant="primary" disabled={create.isPending}>
							Create
						</Button>
						<Button type="button" onClick={() => setCreating(false)}>
							Cancel
						</Button>
					</div>
				</form>
			) : (
				<div className="acts">
					<Button onClick={() => setCreating(true)}>New organization</Button>
				</div>
			)}
			<Err of={[switchOrg.error, create.error]} />
		</>
	);
}

function SSOFold() {
	const { data } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	return (
		<Fold id="s-sso" title="Single sign-on" hint={data && (data.oidc_enabled ? "On" : "Off")}>
			<SSOCard />
		</Fold>
	);
}

export function SSOCard() {
	const { data } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	const enabled = Boolean(data?.oidc_enabled);
	return (
		<>
			<dl className="defs">
				<KV k="OpenID Connect" v={enabled ? "Enabled" : "Disabled"} />
				{enabled && (
					<>
						<KV k="Issuer" v={data?.oidc_issuer || "None"} mono />
						<KV k="Role for new people" v={data?.oidc_default_role || "member"} />
						<KV k="Create accounts on first sign-in" v={data?.oidc_jit ? "On" : "Off"} />
					</>
				)}
			</dl>
			<p className="muted-note" role="note">
				{enabled
					? "Roles sync from the IdP group map at each sign-in. Local passwords keep working as a way back in."
					: "Set KERN_OIDC_ISSUER and the KERN_OIDC_* client settings on the API host to enable it."}
			</p>
		</>
	);
}

function UpdateFold() {
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["update"],
		queryFn: async () => unwrap(await client.GET("/instance/update")),
		retry: 0,
	});
	const { data: meta } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	const refresh = useMutation({
		mutationFn: async () =>
			unwrap(await client.GET("/instance/update", { params: { query: { refresh: "1" } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["update"] }),
	});
	const signed = data?.manifest_ok
		? `Signed${data.git_sha ? ` (${data.git_sha.slice(0, 7)})` : ""}`
		: data?.manifest_error || "Not signed, so it will not be installed automatically";
	return (
		<Fold
			id="s-update"
			title="Version"
			tone={data?.available ? "approval" : undefined}
			hint={
				data?.available
					? `${data.latest} is available`
					: `${data?.current ?? meta?.version ?? ""}${data?.ok ? ", up to date" : ""}`
			}
		>
			{!data ? (
				<Spinner />
			) : (
				<>
					{!data.ok && (
						<p className="form-err">
							Could not read the releases of {data.repo}
							{data.error ? `: ${data.error}` : ""}.
						</p>
					)}
					<dl className="defs">
						<KV k="You run" v={data.current} mono />
						<KV
							k="Latest release"
							v={
								<a className="lnk" href={data.url} target="_blank" rel="noreferrer">
									{data.latest || data.repo}
								</a>
							}
						/>
						<KV k="Signature" v={signed} />
						<KV
							k="Updater on the host"
							v={`${data.updater === "not_seen" ? "Not running. Start it with the compose profile update" : data.updater}${data.updater_at ? `, ${relTime(data.updater_at)}` : ""}${data.updater_error ? `: ${data.updater_error}` : ""}`}
						/>
						<KV k="Installation" v={`${meta?.name ?? "KERN"}, ${meta?.env ?? ""}`} />
					</dl>
					{data.auto_update === "on" &&
						data.ok &&
						(data.apply_block && data.apply_block !== data.manifest_error ? (
							<p className="muted-note">{data.apply_block}.</p>
						) : (
							!data.apply_block &&
							data.available && (
								<p className="muted-note">The host updater installs it and rebuilds the API.</p>
							)
						))}
					<div className="acts">
						<Button disabled={refresh.isPending} onClick={() => refresh.mutate()}>
							{refresh.isPending ? "Checking" : "Check now"}
						</Button>
						<span className="mute">Checked {relTime(data.checked_at)}</span>
					</div>
				</>
			)}
			<Err of={[refresh.error]} />
		</Fold>
	);
}

// Each entry links to the page that owns the thing that changed.
function auditHref(action: string, target: string): string | null {
	if (action.startsWith("run.")) return `/runs/${target}`;
	if (action.startsWith("environment.") || action.startsWith("deployment.")) return "/environments";
	if (action.startsWith("secret.")) return "/secrets";
	if (action.startsWith("cache.")) return "/storage?tab=cache";
	if (action.startsWith("artifact.")) return "/storage?tab=files";
	if (action.startsWith("release.")) return "/storage?tab=releases";
	if (action.startsWith("settings.")) return "/settings#s-runtime";
	if (action.startsWith("runner.")) return "/runners";
	if (action.startsWith("member.")) return "/settings#s-members";
	if (action.startsWith("token.")) return "/settings#s-tokens";
	if (action.startsWith("github_app.")) return "/settings#s-github";
	return null;
}

function AuditFold() {
	const { canAdmin } = useAuth();
	const { data, isLoading } = useQuery({
		queryKey: ["audit"],
		enabled: canAdmin,
		queryFn: async () => unwrap(await client.GET("/audit", { params: { query: { limit: 30 } } })),
	});
	return (
		<Fold
			id="s-audit"
			title="Audit log"
			hint={canAdmin ? "Approvals, settings and secrets, who changed what" : "Admins only"}
		>
			{!canAdmin ? (
				<p className="muted-note" role="note">
					{ADMIN_ONLY_TITLE} to read the audit log.
				</p>
			) : isLoading ? (
				<Spinner />
			) : !data || data.events.length === 0 ? (
				<p className="muted-note">Nothing logged yet.</p>
			) : (
				<ul className="lines audit">
					{data.events.map((e) => {
						const href = auditHref(e.action, e.target);
						return (
							<li key={e.id}>
								<code>{e.action}</code>
								{href ? (
									<Link to={href} className="lnk">
										{e.target || "open"}
									</Link>
								) : (
									<span>{e.target}</span>
								)}
								<span>
									{e.actor || "KERN"}, {relTime(e.created_at)}
								</span>
							</li>
						);
					})}
				</ul>
			)}
		</Fold>
	);
}
