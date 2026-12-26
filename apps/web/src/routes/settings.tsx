import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent, type ReactNode } from "react";
import { Check, Copy, PlugZap, RefreshCw, Trash2 } from "lucide-react";
import { Link, useNavigate, useOutletContext } from "react-router-dom";
import type { DensityChoice, RefreshChoice, ShellContext, ThemeChoice } from "../components/layout";
import { WorkspaceNav } from "../components/fan/workspace-nav";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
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

function SettingsGate({
	enabled,
	title,
	children,
}: {
	enabled: boolean;
	title: string;
	children: ReactNode;
}) {
	return (
		<fieldset
			disabled={!enabled}
			title={!enabled ? title : undefined}
			className="m-0 min-w-0 border-0 p-0"
		>
			{children}
		</fieldset>
	);
}

function LockedCard({ title, sub }: { title: string; sub?: string }) {
	return (
		<Card className="mb-4">
			<CardHeader title={title} sub={sub} />
			<p className="px-4 pb-4 text-xs text-[var(--dim)]" role="note">
				Admin only - {ADMIN_ONLY_TITLE} required for this section.
			</p>
		</Card>
	);
}
import {
	Button,
	Card,
	CardHeader,
	EmptyState,
	Input,
	KV,
	PageHeader,
	Spinner,
} from "../components/ui";
import { Row } from "../components/layout";
import { relTime } from "../lib/format";

const SECTIONS: { id: string; label: string }[] = [
	{ id: "s-appearance", label: "Appearance" },
	{ id: "s-github", label: "GitHub" },
	{ id: "s-public", label: "Public runs" },
	{ id: "s-heal", label: "Self-heal" },
	{ id: "s-fleet", label: "Scheduling" },
	{ id: "s-auto", label: "Auto-update" },
	{ id: "s-wake", label: "Wake on demand" },
	{ id: "s-members", label: "Members" },
	{ id: "s-sessions", label: "Sessions" },
	{ id: "s-orgs", label: "Organizations" },
	{ id: "s-sso", label: "SSO" },
	{ id: "s-notify", label: "Notifications" },
	{ id: "s-tokens", label: "Tokens" },
	{ id: "s-update", label: "Update" },
	{ id: "s-instance", label: "Instance" },
	{ id: "s-audit", label: "Audit" },
];

export function SettingsPage() {
	const { canAdmin, canWrite } = useAuth();
	const [active, setActive] = useState("s-appearance");
	return (
		<>
			<WorkspaceNav />
			<PageHeader
				mark="ok"
				title="Settings"
				sub="Access tokens, automation policy, and instance information"
			/>
			{!canAdmin && (
				<p className="mb-3 text-xs text-[var(--dim)]" role="note">
					Signed in without admin access - {ADMIN_ONLY_TITLE}. Read-only sections are disabled.
				</p>
			)}
			{!canWrite && canAdmin && (
				<p className="mb-3 text-xs text-[var(--dim)]" role="note">
					{WRITE_ONLY_TITLE}; write controls are disabled.
				</p>
			)}
			<SettingsStatus />
			<div className="sidx">
				{SECTIONS.map((s) => (
					<a
						key={s.id}
						href={`#${s.id}`}
						className={active === s.id ? "on" : ""}
						onClick={() => setActive(s.id)}
					>
						{s.label}
					</a>
				))}
			</div>
			<div id="s-appearance">
				<AppearanceCard />
			</div>
			<div id="s-github">
				<GitHubCard />
			</div>
			<div id="s-public">
				<PublicCICard />
			</div>
			<div id="s-heal">
				<SelfHealCard />
			</div>
			<div id="s-fleet">
				<SchedulingCard />
			</div>
			<div id="s-auto">
				<AutoUpdateCard />
			</div>
			<div id="s-wake">
				<WakeOnDemandCard />
			</div>
			<div id="s-members">
				<MembersCard />
			</div>
			<div id="s-sessions">
				<SessionsCard />
			</div>
			<div id="s-orgs">
				<OrganizationsCard />
			</div>
			<div id="s-sso">
				<SSOCard />
			</div>
			<div id="s-notify">
				<NotifyCard />
			</div>
			<div id="s-tokens">
				<TokensCard />
			</div>
			<div id="s-update">
				<UpdateCard />
			</div>
			<div id="s-instance">
				<InstanceCard />
			</div>
			<div id="s-audit">
				<AuditCard />
			</div>
		</>
	);
}

function AppearanceCard() {
	const { canWrite } = useAuth();
	const {
		theme,
		chooseTheme,
		reduceMotion,
		chooseMotion,
		density,
		chooseDensity,
		refreshMode,
		chooseRefreshMode,
	} = useOutletContext<ShellContext>();
	return (
		<Card className="mb-4">
			<CardHeader
				title="Appearance"
				sub="Theme, density, refresh cadence, and motion preferences"
			/>
			<SettingsGate enabled={canWrite} title={WRITE_ONLY_TITLE}>
				<div className="appearance-body">
					<div className="appearance-row">
						<div>
							<b>Theme</b>
							<p>Follow system appearance or pin light paper / dark ink.</p>
						</div>
						<div className="seg" role="group" aria-label="Theme">
							{(
								[
									["system", "System"],
									["paper", "Light"],
									["ink", "Dark"],
								] as [ThemeChoice, string][]
							).map(([id, label]) => (
								<button
									key={id}
									type="button"
									aria-pressed={theme === id}
									className={theme === id ? "on" : ""}
									onClick={() => chooseTheme(id)}
								>
									{label}
								</button>
							))}
						</div>
					</div>
					<div className="appearance-row">
						<div>
							<b>Interface density</b>
							<p>Switch between spacious reading layout and compact operator spacing.</p>
						</div>
						<div className="seg" role="group" aria-label="Interface density">
							{(
								[
									["comfortable", "Comfortable"],
									["compact", "Compact"],
								] as [DensityChoice, string][]
							).map(([id, label]) => (
								<button
									key={id}
									type="button"
									aria-pressed={density === id}
									className={density === id ? "on" : ""}
									onClick={() => chooseDensity(id)}
								>
									{label}
								</button>
							))}
						</div>
					</div>
					<div className="appearance-row">
						<div>
							<b>Live refresh cadence</b>
							<p>Control how frequently live run, fleet, and topology views poll the API.</p>
						</div>
						<div className="seg" role="group" aria-label="Live refresh cadence">
							{(
								[
									["fast", "Fast"],
									["balanced", "Balanced"],
									["manual", "Manual"],
								] as [RefreshChoice, string][]
							).map(([id, label]) => (
								<button
									key={id}
									type="button"
									aria-pressed={refreshMode === id}
									className={refreshMode === id ? "on" : ""}
									onClick={() => chooseRefreshMode(id)}
								>
									{label}
								</button>
							))}
						</div>
					</div>
					<label className="appearance-row cursor-pointer">
						<div>
							<b>Reduce interface motion</b>
							<p>Disables animated halos, flowing topology pulses, and transitions.</p>
						</div>
						<input
							type="checkbox"
							checked={reduceMotion}
							onChange={(e) => chooseMotion(e.target.checked)}
						/>
					</label>
				</div>
			</SettingsGate>
		</Card>
	);
}

// SettingsStatus is the page's own dashboard: what is wired, who is here,
// and whether the instance is current — before the ten cards below.
function SettingsStatus() {
	const { canAdmin } = useAuth();
	const gh = useQuery({
		queryKey: ["github-app"],
		queryFn: async () => unwrap(await client.GET("/github-app/status")),
	});
	const members = useQuery({
		queryKey: ["members"],
		enabled: canAdmin,
		queryFn: async () => unwrap(await client.GET("/members")),
	});
	const tokens = useQuery({
		queryKey: ["tokens"],
		queryFn: async () => unwrap(await client.GET("/auth/tokens")),
	});
	const update = useQuery({
		queryKey: ["update"],
		queryFn: async () => unwrap(await client.GET("/instance/update")),
	});
	const ghConnected = Boolean(gh.data?.env_app) || (gh.data?.apps.length ?? 0) > 0;
	const cells = [
		{
			k: "github",
			v: gh.data ? (ghConnected ? "linked" : "off") : "…",
			c: ghConnected ? "app credentials active" : "no app connected",
			bad: gh.data != null && !ghConnected,
			to: "s-github",
		},
		{
			k: "members",
			v: !canAdmin ? "locked" : members.data ? String(members.data.members.length) : "…",
			c: !canAdmin ? ADMIN_ONLY_TITLE : "people with access",
			bad: !canAdmin,
			to: "s-members",
		},
		{
			k: "api tokens",
			v: tokens.data ? String(tokens.data.tokens.length) : "…",
			c: "live credentials",
			to: "s-tokens",
		},
		{
			k: "update",
			v: update.data ? (update.data.available ? (update.data.latest ?? "new") : "current") : "…",
			c: update.data?.available ? "new version available" : "instance is current",
			bad: Boolean(update.data?.available),
			to: "s-update",
		},
	];
	return (
		<div className="panel kpis mb-4">
			{cells.map((c) => (
				<a className="kpi rowlink" key={c.k} href={`#${c.to}`}>
					<div className="k">{c.k}</div>
					<div className="v" style={c.bad ? { color: "var(--err)" } : undefined}>
						{c.v}
					</div>
					<div className="c">{c.c}</div>
				</a>
			))}
		</div>
	);
}

function GitHubCard() {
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
		<Card className="mb-4">
			<CardHeader
				title="GitHub"
				sub="App credentials KERN uses to read repos, receive webhooks, and post check runs"
				actions={
					<Button
						size="sm"
						variant="primary"
						disabled={connect.isPending || !canAdmin}
						title={!canAdmin ? ADMIN_ONLY_TITLE : "Connect a GitHub App"}
						onClick={() => connect.mutate()}
					>
						<PlugZap size={13} />
						{connected ? "Connect another org" : "Connect GitHub"}
					</Button>
				}
			/>
			{isLoading ? (
				<Spinner />
			) : !connected ? (
				<div className="px-4 py-3 text-xs text-[var(--dim)]">
					No GitHub app connected. Connect one to link repositories — GitHub walks you through app
					creation and installation.
				</div>
			) : (
				<>
					{data?.env_app && (
						<Row>
							<span className="sq ok" style={{ width: 7, height: 7 }} />
							<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
								Environment app <span className="font-mono">#{data.env_app.app_id}</span> —
								configured on the host, takes precedence over org apps.
							</span>
						</Row>
					)}
					{apps.map((a) => (
						<Row key={a.id}>
							<span className="sq ok" style={{ width: 7, height: 7 }} />
							<span className="min-w-0 flex-1 truncate text-xs text-[var(--dim)]">
								<a className="lnk" href={a.html_url} target="_blank" rel="noreferrer">
									{a.name}
								</a>{" "}
								<span className="font-mono text-[var(--faint)]">@{a.slug}</span> · added{" "}
								{relTime(a.created_at)}
							</span>
							<Button
								size="sm"
								variant="ghost"
								title={
									!canAdmin
										? ADMIN_ONLY_TITLE
										: "Stop using this app (the GitHub app itself is untouched)"
								}
								disabled={disconnect.isPending || !canAdmin}
								onClick={() => {
									if (confirm(`Disconnect ${a.name}? KERN stops using its credentials.`))
										disconnect.mutate(a.id);
								}}
							>
								<Trash2 size={13} />
							</Button>
						</Row>
					))}
				</>
			)}
			{connect.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{connect.error.message}</div>
			)}
			{disconnect.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{disconnect.error.message}</div>
			)}
		</Card>
	);
}

function PublicCICard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const setPublic = useMutation({
		mutationFn: async (v: "on" | "off") =>
			unwrap(await client.PUT("/settings", { body: { public_ci: v } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["settings"] }),
	});
	return (
		<Card className="mb-4">
			<CardHeader title="Public runs" />
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						GitHub check links open without a login. Status, jobs, and step names only. Logs stay
						private.
					</span>
					<select
						className="fsel"
						aria-label="Public runs"
						value={data?.public_ci ?? "off"}
						disabled={setPublic.isPending}
						onChange={(e) => setPublic.mutate(e.target.value as "on" | "off")}
					>
						<option value="off">off</option>
						<option value="on">on</option>
					</select>
				</Row>
			</SettingsGate>
			{setPublic.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{setPublic.error.message}</div>
			)}
		</Card>
	);
}

function SelfHealCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const setHeal = useMutation({
		mutationFn: async (v: "off" | "approve" | "auto") =>
			unwrap(await client.PUT("/settings", { body: { self_heal: v } })),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["settings"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	return (
		<Card className="mb-4">
			<CardHeader
				title="Self-heal"
				sub="allow-listed fixes for fixable step failures; every approval is audit-logged"
			/>
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						<b className="font-medium text-[var(--ink)]">off</b> diagnoses only ·{" "}
						<b className="font-medium text-[var(--ink)]">approve</b> queues the fix for your
						approval in the bell menu · <b className="font-medium text-[var(--ink)]">auto</b>{" "}
						applies the allow-listed fix and retries once.
					</span>
					<select
						className="fsel"
						aria-label="Self-heal"
						value={data?.self_heal ?? "off"}
						disabled={setHeal.isPending}
						onChange={(e) => setHeal.mutate(e.target.value as "off" | "approve" | "auto")}
					>
						<option value="off">off</option>
						<option value="approve">approve</option>
						<option value="auto">auto</option>
					</select>
				</Row>
			</SettingsGate>
			{setHeal.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{setHeal.error.message}</div>
			)}
		</Card>
	);
}

function SchedulingCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const save = useMutation({
		mutationFn: async (body: OrgSettingsPatch) => unwrap(await client.PUT("/settings", { body })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["settings"] }),
	});
	return (
		<Card className="mb-4">
			<CardHeader
				title="Scheduling &amp; fleet resilience"
				sub="Auto-concurrency, transient retries, disk protection, and host toolset verification"
			/>
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						<b className="font-medium text-[var(--ink)]">Auto-concurrency</b> — cancel superseded
						in-progress runs on the same ref when a workflow omits a{" "}
						<span className="font-mono">concurrency:</span> block.
					</span>
					<select
						className="fsel"
						aria-label="Auto-concurrency"
						value={data?.auto_concurrency ?? "on"}
						disabled={save.isPending}
						onChange={(e) => save.mutate({ auto_concurrency: e.target.value as "on" | "off" })}
					>
						<option value="on">on</option>
						<option value="off">off</option>
					</select>
				</Row>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						<b className="font-medium text-[var(--ink)]">Transient retries</b> — automatically
						requeue jobs on another runner after transient infra or network failures.
					</span>
					<select
						className="fsel"
						aria-label="Max transient retries"
						value={data?.max_transient_retries ?? "1"}
						disabled={save.isPending}
						onChange={(e) => save.mutate({ max_transient_retries: e.target.value })}
					>
						{[0, 1, 2, 3, 5, 10].map((n) => (
							<option key={n} value={String(n)}>
								{n === 0 ? "0 (off)" : String(n)}
							</option>
						))}
					</select>
				</Row>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						<b className="font-medium text-[var(--ink)]">Disk alert threshold</b> — alert when a
						runner&apos;s free disk percentage drops below this limit (0 = off).
					</span>
					<span className="flex items-center gap-1.5">
						<input
							className="fsel w-20 text-right font-mono"
							type="number"
							min={0}
							max={100}
							aria-label="Disk alert threshold percent"
							key={`disk-${data?.disk_alert_pct ?? "10"}`}
							defaultValue={data?.disk_alert_pct ?? "10"}
							onKeyDown={(e) => {
								if (e.key === "Enter")
									save.mutate({
										disk_alert_pct: (e.target as HTMLInputElement).value.trim() || "0",
									});
							}}
							onBlur={(e) => {
								const v = e.target.value.trim() || "0";
								if (v !== (data?.disk_alert_pct ?? "10")) save.mutate({ disk_alert_pct: v });
							}}
						/>
						<span className="text-xs text-[var(--faint)]">%</span>
					</span>
				</Row>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						<b className="font-medium text-[var(--ink)]">Declared host toolset</b> — comma-separated
						binaries verified on host-executor heartbeats to detect runner drift.
					</span>
					<input
						className="fsel w-56 font-mono"
						aria-label="Declared toolset"
						placeholder="e.g. go,node,pnpm,docker,gh"
						key={`tools-${data?.toolset ?? ""}`}
						defaultValue={data?.toolset ?? ""}
						onKeyDown={(e) => {
							if (e.key === "Enter")
								save.mutate({ toolset: (e.target as HTMLInputElement).value.trim() });
						}}
						onBlur={(e) => {
							const v = e.target.value.trim();
							if (v !== (data?.toolset ?? "")) save.mutate({ toolset: v });
						}}
					/>
				</Row>
			</SettingsGate>
			{save.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{save.error.message}</div>
			)}
		</Card>
	);
}

function AutoUpdateCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const setAuto = useMutation({
		mutationFn: async (v: "on" | "off") =>
			unwrap(await client.PUT("/settings", { body: { auto_update: v } })),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["settings"] });
			qc.invalidateQueries({ queryKey: ["update"] });
		},
	});
	return (
		<Card className="mb-4">
			<CardHeader
				title="Automatic updates"
				sub="off by default. A signed release is the only thing this will apply"
			/>
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						When on, the host updater fast-forwards the checkout and rebuilds the API. The API
						process cannot replace its own container. Runners with{" "}
						<span className="font-mono">KERN_RUNNER_UPDATE=1</span> pull the signed image and
						replace themselves, one at a time. An unsigned release is shown and not applied.
					</span>
					<select
						className="fsel"
						aria-label="Automatic updates"
						value={data?.auto_update ?? "off"}
						disabled={setAuto.isPending}
						onChange={(e) => setAuto.mutate(e.target.value as "on" | "off")}
					>
						<option value="off">off</option>
						<option value="on">on</option>
					</select>
				</Row>
			</SettingsGate>
			{setAuto.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{setAuto.error.message}</div>
			)}
		</Card>
	);
}

function WakeOnDemandCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const setWake = useMutation({
		mutationFn: async (v: "on" | "off") =>
			unwrap(await client.PUT("/settings", { body: { runner_autostart: v } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["settings"] }),
	});
	return (
		<Card className="mb-4">
			<CardHeader
				title="Wake on demand"
				sub="fleet-wide kill-switch for external scalers (deployments/vm-scaler.sh)"
			/>
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<Row>
					<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
						When on, a host-side scaler may power runner hosts up for queued work and back down when
						idle. When off, no host is ever started. Per-runner{" "}
						<span className="font-mono">wake_on_demand</span> toggles on the runners page opt
						individual hosts out — see deployments/vm-scaler.sh for scaler-backed hosts.
					</span>
					<select
						className="fsel"
						aria-label="Wake on demand"
						value={data?.runner_autostart ?? "on"}
						disabled={setWake.isPending}
						onChange={(e) => setWake.mutate(e.target.value as "on" | "off")}
					>
						<option value="on">on</option>
						<option value="off">off</option>
					</select>
				</Row>
			</SettingsGate>
			{setWake.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{setWake.error.message}</div>
			)}
		</Card>
	);
}

function UpdateCard() {
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["update"],
		queryFn: async () => unwrap(await client.GET("/instance/update")),
		retry: 0,
	});
	const refresh = useMutation({
		mutationFn: async () =>
			unwrap(await client.GET("/instance/update", { params: { query: { refresh: "1" } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["update"] }),
	});
	return (
		<Card className="mb-4">
			<CardHeader
				title="Updates"
				sub={data?.checked_at ? `checked ${relTime(data.checked_at)}` : "checking releases"}
				actions={
					<Button
						size="sm"
						variant="ghost"
						disabled={refresh.isPending}
						onClick={() => refresh.mutate()}
					>
						<RefreshCw size={12} className={refresh.isPending ? "animate-spin" : ""} />
						Check now
					</Button>
				}
			/>
			{!data ? (
				<Spinner />
			) : (
				<>
					{!data.ok ? (
						<div className="px-4 py-3 text-xs text-[var(--faint)]">
							Could not reach {data.repo} releases{data.error ? ` — ${data.error}` : ""}.
						</div>
					) : data.available ? (
						<Row>
							<span className="sq warn" style={{ width: 7, height: 7 }} />
							<span className="min-w-0 flex-1 text-xs">
								<span className="text-[var(--warn)]">{data.latest}</span> is available — you run{" "}
								<span className="font-mono">{data.current}</span>
							</span>
							<a className="lnk text-xs" href={data.url} target="_blank" rel="noreferrer">
								Release
							</a>
						</Row>
					) : (
						<Row>
							<span className="sq ok" style={{ width: 7, height: 7 }} />
							<span className="min-w-0 flex-1 text-xs text-[var(--dim)]">
								Running <span className="font-mono">{data.current}</span> — latest release of{" "}
								{data.repo} is{" "}
								<a className="lnk" href={data.url} target="_blank" rel="noreferrer">
									{data.latest}
								</a>
								.
							</span>
						</Row>
					)}
					<div className="border-t border-[var(--line)] px-4 py-2 text-xs text-[var(--dim)]">
						{data.manifest_ok
							? `Signed manifest for ${data.latest}${data.git_sha ? ` (${data.git_sha.slice(0, 7)})` : ""}.`
							: data.manifest_error || "No signed manifest on this release."}
						{data.auto_update === "on" &&
						data.ok &&
						data.apply_block &&
						data.apply_block !== data.manifest_error
							? ` ${data.apply_block}.`
							: ""}
						{data.auto_update === "on" && !data.apply_block && data.available
							? " The host updater will fast-forward master and rebuild the API."
							: ""}
					</div>
					<div className="px-4 pb-3 text-xs text-[var(--faint)]">
						Host updater: {data.updater}
						{data.updater_at ? ` · ${relTime(data.updater_at)}` : ""}
						{data.updater_error ? ` — ${data.updater_error}` : ""}
						{data.updater === "not_seen" ? ". Start it with compose profile update." : ""}
					</div>
				</>
			)}
		</Card>
	);
}

// Audit targets point at the resource that changed — send the reader to the
// page that owns it instead of making them hunt for the id.
function auditHref(action: string, target: string): string | null {
	if (action.startsWith("run.")) return `/runs/${target}`;
	if (action.startsWith("environment.") || action.startsWith("deployment.")) return "/environments";
	if (action.startsWith("secret.")) return "/secrets";
	if (action.startsWith("cache.")) return "/cache";
	if (action.startsWith("artifact.")) return "/artifacts";
	if (action.startsWith("runner.")) return "/runners";
	if (
		action.startsWith("member.") ||
		action.startsWith("token.") ||
		action.startsWith("github_app.") ||
		action.startsWith("settings.")
	)
		return "/settings";
	return null;
}

function AuditCard() {
	const { canAdmin } = useAuth();
	const { data, isLoading } = useQuery({
		queryKey: ["audit"],
		enabled: canAdmin,
		queryFn: async () => unwrap(await client.GET("/audit", { params: { query: { limit: 30 } } })),
	});
	if (!canAdmin)
		return <LockedCard title="Audit trail" sub="approvals, settings changes, and secrets writes" />;
	return (
		<Card className="mb-4">
			<CardHeader title="Audit trail" sub="approvals, settings changes, and secrets writes" />
			{isLoading ? (
				<Spinner />
			) : !data || data.events.length === 0 ? (
				<EmptyState title="No audit events yet" hint="Approvals and settings changes land here." />
			) : (
				data.events.map((e) => {
					const href = auditHref(e.action, e.target);
					return (
						<Row key={e.id} className="flex-wrap gap-y-1">
							<span className="w-44 flex-none font-mono text-xs text-[var(--ink)] max-sm:w-full">
								{e.action}
							</span>
							<span className="min-w-0 flex-1 truncate font-mono text-xs text-[var(--dim)] max-sm:w-full max-sm:flex-none max-sm:whitespace-normal max-sm:break-all">
								{href ? (
									<Link to={href} className="lnk">
										{e.target || "—"}
									</Link>
								) : (
									e.target || "—"
								)}
							</span>
							<span className="w-40 flex-none truncate text-right text-xs text-[var(--faint)] max-sm:w-full max-sm:text-left">
								{e.actor || "system"}
							</span>
							<span className="w-20 flex-none text-right text-xs text-[var(--faint)] max-sm:w-full max-sm:text-left">
								{relTime(e.created_at)}
							</span>
						</Row>
					);
				})
			)}
		</Card>
	);
}

function MembersCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data: me } = useQuery({
		queryKey: ["me"],
		queryFn: async () => unwrap(await client.GET("/auth/me")),
	});
	const { data, isLoading } = useQuery({
		queryKey: ["members"],
		enabled: canAdmin,
		queryFn: async () => unwrap(await client.GET("/members")),
	});
	const [creating, setCreating] = useState(false);
	const create = useMutation({
		mutationFn: async (body: { email: string; name: string; password: string; role: Role }) =>
			unwrap(await client.POST("/members", { body })),
		onSuccess: () => {
			setCreating(false);
			qc.invalidateQueries({ queryKey: ["members"] });
		},
	});
	const setRole = useMutation({
		mutationFn: async ({ id, role }: { id: string; role: Role }) =>
			unwrap(
				await client.PATCH("/members/{id}", {
					params: { path: { id } },
					body: { role },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["members"] }),
	});
	const del = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/members/{id}", { params: { path: { id } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["members"] }),
	});

	if (!canAdmin) {
		return (
			<LockedCard
				title="Members"
				sub="org accounts — admins manage the fleet, members run pipelines"
			/>
		);
	}

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			email: String(fd.get("email")).trim(),
			name: String(fd.get("name")).trim(),
			password: String(fd.get("password")),
			role: String(fd.get("role")) as Role,
		});
		e.currentTarget.reset();
	};

	return (
		<Card className="mb-4">
			<CardHeader
				title="Members"
				sub="org accounts — admins manage the fleet, members run pipelines"
				actions={
					<Button size="sm" variant="primary" onClick={() => setCreating((v) => !v)}>
						Add member
					</Button>
				}
			/>
			{creating && (
				<form
					onSubmit={submit}
					className="flex flex-wrap items-center gap-3 border-b border-[var(--line)] px-4 py-3"
				>
					<Input name="email" type="email" placeholder="email" required className="w-56" />
					<Input name="name" placeholder="name" className="w-40" />
					<Input
						name="password"
						type="password"
						placeholder="password (8+)"
						required
						minLength={8}
						className="w-44"
					/>
					<select name="role" className="fsel" defaultValue="member" aria-label="Role">
						<option value="member">member</option>
						<option value="admin">admin</option>
						{me?.user.role === "owner" && <option value="owner">owner</option>}
					</select>
					<Button type="submit" variant="primary" size="sm" disabled={create.isPending}>
						Create
					</Button>
					{create.error && (
						<span className="text-xs text-[var(--err)]">{create.error.message}</span>
					)}
				</form>
			)}
			{isLoading ? (
				<Spinner />
			) : !data || data.members.length === 0 ? (
				<EmptyState title="No members" hint="The bootstrap admin is the only account." />
			) : (
				data.members.map((m) => (
					<Row key={m.id} className="flex-wrap">
						<span className="min-w-0 flex-1 truncate font-medium">
							{m.email}
							{m.id === me?.user.id && <span className="text-[var(--faint)]"> · you</span>}
						</span>
						<span className="w-32 flex-none truncate text-xs text-[var(--dim)]">
							{m.name || "—"}
						</span>
						<select
							className="fsel"
							aria-label={`Role for ${m.email}`}
							value={m.role}
							disabled={setRole.isPending}
							onChange={(e) => setRole.mutate({ id: m.id, role: e.target.value as Role })}
						>
							<option value="member">member</option>
							<option value="admin">admin</option>
							<option value="owner">owner</option>
						</select>
						{m.id !== me?.user.id && (
							<Button
								size="sm"
								variant="ghost"
								disabled={del.isPending}
								onClick={() => {
									if (
										confirm(
											`Remove ${m.email} from the org? Their sessions and tokens are revoked.`,
										)
									)
										del.mutate(m.id);
								}}
							>
								<Trash2 size={13} />
							</Button>
						)}
					</Row>
				))
			)}
			{setRole.error && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">{setRole.error.message}</div>
			)}
			{del.error && <div className="px-4 py-2 text-xs text-[var(--err)]">{del.error.message}</div>}
		</Card>
	);
}

// SessionsCard is the first domain on the generated OpenAPI client
// (src/lib/client.ts) — sessions endpoints exist only there.
function SessionsCard() {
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
		<Card className="mb-4">
			<CardHeader
				title="Sessions"
				sub="Active sign-ins for your account — revoke any that are not yours"
				actions={
					sessions.length > 1 ? (
						<Button
							size="sm"
							variant="ghost"
							disabled={revokeOthers.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Sign out of every other session"}
							onClick={() => {
								if (confirm("Sign out of every other session?")) revokeOthers.mutate();
							}}
						>
							Sign out others
						</Button>
					) : undefined
				}
			/>
			{isLoading ? (
				<Spinner />
			) : sessions.length === 0 ? (
				<EmptyState title="No sessions" hint="Sign in again to create one." />
			) : (
				sessions.map((s) => (
					<Row key={s.id} className="flex-wrap">
						<span className="min-w-0 flex-1 truncate font-medium">
							{s.current ? "This device" : "Session"}
							{s.current && (
								<span className="ml-2 rounded bg-[var(--ok)]/15 px-1.5 py-0.5 text-[10px] text-[var(--ok)]">
									current
								</span>
							)}
						</span>
						<span className="w-32 text-right text-xs text-[var(--faint)]">
							signed in {relTime(s.created_at)}
						</span>
						<span className="w-32 text-right text-xs text-[var(--faint)]">
							expires {relTime(s.expires_at)}
						</span>
						<Button
							size="sm"
							variant="ghost"
							disabled={revoke.isPending}
							onClick={() => {
								if (
									s.current
										? confirm("Revoke this session? You will be signed out.")
										: confirm("Revoke this session?")
								)
									revoke.mutate(s.id);
							}}
						>
							<Trash2 size={13} />
						</Button>
					</Row>
				))
			)}
			{(revoke.error || revokeOthers.error) && (
				<div className="px-4 py-2 text-xs text-[var(--err)]">
					{(revoke.error ?? revokeOthers.error)?.message}
				</div>
			)}
		</Card>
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
	const orgs = data?.orgs ?? [];
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			name: String(fd.get("name")).trim(),
			slug: String(fd.get("slug")).trim(),
		});
		e.currentTarget.reset();
	};
	return (
		<Card className="mb-4">
			<CardHeader
				title="Organizations"
				sub="Every org you belong to - switching changes the console tenant and session scope"
				actions={
					allowCreate ? (
						<Button size="sm" variant="primary" onClick={() => setCreating((v) => !v)}>
							New organization
						</Button>
					) : undefined
				}
			/>
			{creating && allowCreate && (
				<form
					onSubmit={submit}
					className="flex flex-wrap items-center gap-3 border-b border-[var(--line)] px-4 py-3"
				>
					<Input name="name" placeholder="organization name" required className="w-56" />
					<Input
						name="slug"
						placeholder="slug (optional)"
						pattern="[a-z0-9][a-z0-9-]*"
						className="w-44"
					/>
					<Button type="submit" variant="primary" size="sm" disabled={create.isPending}>
						Create
					</Button>
					{create.error && (
						<span className="text-xs text-[var(--err)]">{create.error.message}</span>
					)}
				</form>
			)}
			{isLoading ? (
				<Spinner />
			) : orgs.length === 0 ? (
				<EmptyState title="No organizations" hint="You are not a member of any organization." />
			) : (
				orgs.map((o) => (
					<Row key={o.id} className="flex-wrap">
						<span className="min-w-0 flex-1 truncate font-medium">
							{o.name}
							<span className="ml-2 font-mono text-xs text-[var(--faint)]">{o.slug}</span>
							{o.active && (
								<span className="ml-2 rounded bg-[var(--ok)]/15 px-1.5 py-0.5 text-[10px] text-[var(--ok)]">
									active
								</span>
							)}
						</span>
						<span className="w-24 flex-none text-xs text-[var(--dim)]">{o.role}</span>
						{!o.active && (
							<Button
								size="sm"
								variant="ghost"
								disabled={switchOrg.isPending}
								onClick={() => switchOrg.mutate(o.id)}
							>
								Switch
							</Button>
						)}
					</Row>
				))
			)}
			{!allowCreate && (
				<p className="px-4 pb-3 pt-2 text-xs text-[var(--dim)]" role="note">
					Organization creation is disabled on this instance (KERN_ALLOW_ORG_CREATE=false).
				</p>
			)}
			{(switchOrg.error || create.error) && (
				<div className="px-4 py-2 text-xs text-[var(--err)]" role="alert">
					{(switchOrg.error ?? create.error)?.message}
				</div>
			)}
		</Card>
	);
}

function NotifyCard() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { data } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});
	const save = useMutation({
		mutationFn: async (body: OrgSettingsPatch) => unwrap(await client.PUT("/settings", { body })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["settings"] }),
	});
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
		<Card className="mb-4">
			<CardHeader
				title="Notifications"
				sub="POST run.completed to a webhook when a run finishes — retried with backoff, HMAC-signed if a secret is set"
			/>
			<SettingsGate enabled={canAdmin} title={ADMIN_ONLY_TITLE}>
				<form onSubmit={submit} className="flex flex-wrap items-center gap-3 px-4 py-3">
					<Input
						name="url"
						type="url"
						placeholder="https://hooks.example.com/kern (empty = off)"
						defaultValue={data?.notify_url ?? ""}
						className="min-w-0 flex-1"
					/>
					<Input
						name="events"
						placeholder="conclusions: failure,cancelled (empty = all)"
						defaultValue={data?.notify_events ?? ""}
						className="w-56"
					/>
					<select
						name="format"
						defaultValue={data?.notify_format ?? "kern"}
						className="h-9 rounded-lg border border-[var(--ctl)] bg-transparent px-2 text-xs"
					>
						<option value="kern">kern envelope</option>
						<option value="slack">slack text</option>
					</select>
					<Input
						name="secret"
						type="password"
						placeholder={
							data?.notify_secret_set ? "secret set — enter to rotate" : "signing secret (optional)"
						}
						className="w-56"
					/>
					<Button type="submit" variant="primary" size="sm" disabled={save.isPending}>
						Save
					</Button>
					{save.error && <span className="text-xs text-[var(--err)]">{save.error.message}</span>}
					{save.isSuccess && <span className="text-xs text-[var(--ok)]">saved</span>}
				</form>
			</SettingsGate>
		</Card>
	);
}

function TokensCard() {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["tokens"],
		queryFn: async () => unwrap(await client.GET("/auth/tokens")),
	});
	const [creating, setCreating] = useState(false);
	// The plaintext token is returned exactly once — hold it until dismissed.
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
		const scopes = (["read", "write", "admin"] as const).filter((s) => fd.get(`scope_${s}`));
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

	return (
		<Card className="mb-4">
			<CardHeader
				title="API tokens"
				sub="Bearer auth for the kern CLI and scripts. Projects and labels limit a token to one tenant and one runner pool."
				actions={
					<Button
						size="sm"
						variant="primary"
						onClick={() => setCreating((c) => !c)}
						disabled={!canWrite}
						title={!canWrite ? WRITE_ONLY_TITLE : "Mint an API token"}
					>
						New token
					</Button>
				}
			/>
			<div className="border-b border-[var(--line)] px-4 py-2 text-xs">
				<Link to="/connect" className="lnk">
					Connect an agent (MCP) - client config and last-connected status
				</Link>
			</div>
			{minted && (
				<div className="flex items-center gap-2 border-b border-[var(--line)] bg-[var(--ok)]/5 px-4 py-2.5">
					<span className="text-xs text-[var(--ok)]">
						Token created — copy it now, it will not be shown again:
					</span>
					<code className="min-w-0 flex-1 truncate font-mono text-xs">{minted}</code>
					<CopyButton text={minted} />
					<Button size="sm" variant="ghost" onClick={() => setMinted(null)}>
						Dismiss
					</Button>
				</div>
			)}
			{creating && canWrite && (
				<form
					onSubmit={submit}
					className="flex flex-wrap items-center gap-3 border-b border-[var(--line)] px-4 py-3"
				>
					<Input name="name" placeholder="token name" required className="w-48" />
					{["read", "write", "admin"].map((s) => (
						<label
							key={s}
							className="flex cursor-pointer items-center gap-1.5 text-xs text-[var(--dim)]"
						>
							<input
								type="checkbox"
								name={`scope_${s}`}
								defaultChecked={s === "read"}
								className="accent-[#f2f2f2]"
							/>
							{s}
						</label>
					))}
					<Input
						name="days"
						type="number"
						min={0}
						placeholder="days (0 = never)"
						className="w-32"
					/>
					<Input name="projects" placeholder="projects (comma, empty = all)" className="w-56" />
					<Input name="labels" placeholder="runner labels (comma)" className="w-52" />
					<Input
						name="concurrency"
						type="number"
						min={0}
						max={128}
						placeholder="job cap (0 = ∞)"
						className="w-32"
					/>
					<Button type="submit" variant="primary" size="sm" disabled={create.isPending}>
						Create
					</Button>
					{create.error && (
						<span className="text-xs text-[var(--err)]">{create.error.message}</span>
					)}
				</form>
			)}
			{isLoading ? (
				<Spinner />
			) : !data || data.tokens.length === 0 ? (
				<EmptyState
					title="No tokens"
					hint="Create one to authenticate the kern CLI or external scripts."
				/>
			) : (
				data.tokens.map((t) => (
					<Row key={t.id} className="flex-wrap">
						<span className="min-w-0 flex-1 truncate font-medium">{t.name}</span>
						<span className="font-mono text-xs text-[var(--faint)]">{t.prefix}…</span>
						<span className="text-xs text-[var(--dim)]">
							{t.scopes.join(", ")}
							{t.projects?.length ? ` · ${t.projects.join(" ")}` : ""}
							{t.labels?.length ? ` · ${t.labels.join(" ")}` : ""}
							{t.max_concurrent_jobs ? ` · cap ${t.max_concurrent_jobs}` : ""}
						</span>
						<span className="w-24 text-right text-xs text-[var(--faint)]">
							{t.expires_at ? `expires ${relTime(t.expires_at)}` : "no expiry"}
						</span>
						<span className="w-24 text-right text-xs text-[var(--faint)]">
							{t.last_used_at ? `used ${relTime(t.last_used_at)}` : "never used"}
						</span>
						<Button
							size="sm"
							variant="ghost"
							disabled={del.isPending || !canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Revoke API token"}
							onClick={() => {
								if (confirm(`Delete token ${t.name}?`)) del.mutate(t.id);
							}}
						>
							<Trash2 size={13} />
						</Button>
					</Row>
				))
			)}
		</Card>
	);
}

export function SSOCard() {
	const { data } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	const enabled = Boolean(data?.oidc_enabled);
	return (
		<Card className="mb-4">
			<CardHeader
				title="SSO"
				sub="Generic OpenID Connect sign-in (read-only; configured on the API host)"
			/>
			<div className="grid grid-cols-2 gap-x-8 px-4 pb-3 md:grid-cols-4">
				<KV k="Status" v={enabled ? "Enabled" : "Disabled"} />
				<KV k="Issuer" v={enabled ? data?.oidc_issuer || "-" : "-"} mono />
				<KV k="Default role" v={enabled ? data?.oidc_default_role || "member" : "-"} />
				<KV k="JIT provisioning" v={enabled ? (data?.oidc_jit ? "On" : "Off") : "-"} />
			</div>
			<p className="px-4 pb-4 text-xs text-[var(--dim)]" role="note">
				{enabled
					? "Roles sync from the IdP group map at each SSO login. Local password login remains available as break-glass."
					: "SSO is off. Set KERN_OIDC_ISSUER and the KERN_OIDC_* client settings on the API host to enable it."}
			</p>
		</Card>
	);
}

function InstanceCard() {
	const { data } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
	});
	return (
		<Card className="p-4">
			<div className="grid grid-cols-2 gap-x-8 md:grid-cols-3">
				<KV k="Instance" v={data?.name ?? "KERN"} />
				<KV k="Version" v={data?.version ?? "—"} mono />
				<KV k="Environment" v={data?.env ?? "—"} mono />
			</div>
		</Card>
	);
}

export function CopyButton({ text }: { text: string }) {
	const [copied, setCopied] = useState(false);
	return (
		<button
			onClick={async () => {
				await navigator.clipboard.writeText(text);
				setCopied(true);
				setTimeout(() => setCopied(false), 1500);
			}}
			className="cursor-pointer rounded p-1 text-[var(--dim)] hover:bg-[var(--raise2)] hover:text-[var(--ink)]"
			title="Copy"
		>
			{copied ? <Check size={13} className="text-[var(--ok)]" /> : <Copy size={13} />}
		</button>
	);
}
