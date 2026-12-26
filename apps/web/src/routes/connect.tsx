import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { KeyRound, RefreshCw, ShieldCheck } from "lucide-react";
import { Link } from "react-router-dom";
import { Button, EmptyState, Input, KV, Spinner } from "../components/ui";
import { ConfirmButton, CopyButton, CopyLine } from "../components/fan/dialog";
import { useAuth } from "../lib/auth";
import { WRITE_ONLY_TITLE } from "../lib/access";
import { client, unwrap } from "../lib/client";
import { relTime } from "../lib/format";

type Scope = "read" | "write" | "admin";
type ClientId = "claude" | "codex" | "cursor" | "opencode" | "vscode";

const CLIENTS: { id: ClientId; label: string; where: string }[] = [
	{ id: "claude", label: "Claude Code", where: "~/.claude.json" },
	{ id: "cursor", label: "Cursor", where: "~/.cursor/mcp.json" },
	{ id: "vscode", label: "VS Code", where: ".vscode/mcp.json" },
	{
		id: "opencode",
		label: "OpenCode",
		where: "$XDG_CONFIG_HOME/opencode/opencode.json (~/.config/...)",
	},
	{ id: "codex", label: "Codex", where: "~/.codex/config.toml" },
];

function originBase(): string {
	if (
		typeof window !== "undefined" &&
		window.location?.origin &&
		window.location.origin !== "null"
	) {
		return window.location.origin;
	}
	return "https://kern.example.com";
}

export function mcpSnippet(clientId: ClientId, token: string, origin = originBase()): string {
	const tok = token || "<kern_api_token>";
	const url = `${origin}/api/v1/mcp`;
	switch (clientId) {
		case "claude":
		case "cursor":
			return JSON.stringify(
				{
					mcpServers: {
						kern: {
							type: "http",
							url,
							headers: { Authorization: `Bearer ${tok}` },
						},
					},
				},
				null,
				2,
			);
		case "vscode":
			return JSON.stringify(
				{
					servers: {
						kern: {
							type: "http",
							url,
							headers: { Authorization: `Bearer ${tok}` },
						},
					},
				},
				null,
				2,
			);
		case "opencode":
			return JSON.stringify(
				{
					mcp: {
						kern: {
							type: "remote",
							url,
							headers: { Authorization: `Bearer ${tok}` },
							enabled: true,
						},
					},
				},
				null,
				2,
			);
		case "codex":
			// Codex uses TOML stdio: no bearer token is embedded in the file.
			// kern mcp serve reads the active CLI profile or KERN_TOKEN.
			return `[mcp_servers.kern]\ncommand = "kern"\nargs = ["mcp", "serve"]\n`;
	}
}

type TokenRow = {
	id: string;
	name: string;
	prefix: string;
	scopes: Scope[];
	projects?: string[];
	labels?: string[];
	max_concurrent_jobs?: number;
	last_used_at?: string | null;
	expires_at?: string | null;
	created_at?: string;
};

export function ConnectPage() {
	const { canWrite } = useAuth();
	const qc = useQueryClient();
	const [creating, setCreating] = useState(false);
	const [clientId, setClientId] = useState<ClientId>("claude");
	const [minted, setMinted] = useState<{ id: string; token: string; name: string } | null>(null);
	const [notice, setNotice] = useState("");

	const tokens = useQuery({
		queryKey: ["tokens"],
		queryFn: async () => unwrap(await client.GET("/auth/tokens")),
	});

	const create = useMutation({
		mutationFn: async (body: {
			name: string;
			scopes: Scope[];
			days: number;
			projects: string[];
			labels: string[];
			max_concurrent: number;
		}) => unwrap(await client.POST("/auth/tokens", { body })),
		onSuccess: (res) => {
			const record = res.record as { id?: string; name?: string } | undefined;
			setMinted({
				id: String(record?.id ?? ""),
				token: res.token,
				name: String(record?.name ?? "agent"),
			});
			setNotice("");
			setCreating(false);
			void qc.invalidateQueries({ queryKey: ["tokens"] });
		},
	});

	const revoke = useMutation({
		mutationFn: async (target: { id: string; name: string }) => {
			unwrap(await client.DELETE("/auth/tokens/{id}", { params: { path: { id: target.id } } }));
			return target;
		},
		onSuccess: (target) => {
			setMinted((current) => (current?.id === target.id ? null : current));
			setNotice(`Token ${target.name} revoked.`);
			void qc.invalidateQueries({ queryKey: ["tokens"] });
		},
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
			name: String(fd.get("name") ?? "").trim() || "agent session",
			scopes: scopes.length ? scopes : ["read"],
			days: parseInt(String(fd.get("days")), 10) || 0,
			projects: csv("projects"),
			labels: csv("labels"),
			max_concurrent: parseFloat(String(fd.get("concurrency"))) || 0,
		});
	};

	const rows: TokenRow[] = (tokens.data?.tokens ?? []) as TokenRow[];
	const active = CLIENTS.find((c) => c.id === clientId) ?? CLIENTS[0]!;
	const snippet = mcpSnippet(active.id, minted?.token ?? "");

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Connect an agent</h1>
					<p>
						Create a scoped token, copy the MCP config for your client, and see when an agent last
						connected.
					</p>
				</div>
				<div className="pha">
					<Link className="btn" to="/settings#s-tokens">
						All tokens
					</Link>
				</div>
			</header>

			<div className="mb-4 grid items-start gap-4 md:grid-cols-2">
				<section className="panel pad" aria-label="Agent connection">
					<header className="sec-head">
						<h2 className="sec">Agent connection</h2>
					</header>
					<p className="muted-note">
						Two ways in: a manual HTTP config that embeds a bearer token, or the CLI stdio installer
						that runs <code>kern mcp serve</code>.
					</p>
					<dl className="defs">
						<KV className="wide" k="Manual HTTP endpoint" v={`${originBase()}/api/v1/mcp`} mono />
						<KV
							className="wide"
							k="CLI stdio bridge"
							v="kern mcp serve (active profile or KERN_TOKEN)"
							mono
						/>
						<KV className="wide" k="CLI stdio installer" v={`kern mcp install ${active.id}`} mono />
					</dl>
					<p className="muted-note pt-3">
						Manual HTTP snippets below carry the bearer token in the client config file. CLI stdio
						installation writes a <code>kern mcp serve</code> entry that uses the active{" "}
						<code>kern</code> CLI profile or <code>KERN_TOKEN</code> at runtime, so no token is
						stored in the client config.
					</p>
					<div className="flex flex-wrap items-center gap-2 pt-4">
						<code className="chip">read-only by default</code>
						<code className="chip">confirm=true for risky writes</code>
						<code className="chip">audited with token identity</code>
					</div>
				</section>
				<section className="panel pad" aria-label="Create a scoped token">
					<header className="sec-head">
						<h2 className="sec">Create a scoped token</h2>
						<Button
							size="sm"
							variant="primary"
							onClick={() => setCreating((v) => !v)}
							disabled={!canWrite}
							title={!canWrite ? WRITE_ONLY_TITLE : "Create a scoped API token"}
						>
							<KeyRound size={13} /> New token
						</Button>
					</header>
					<p className="muted-note">Shown once; defaults to read-only.</p>
					{minted && (
						<div className="made">
							<b>{minted.name} created - copy now, shown once</b>
							<CopyLine text={minted.token} label="Copy token" />
							<p>
								Manual HTTP snippets below now include this token. Store it securely; revoke it here
								when the agent no longer needs access.
							</p>
						</div>
					)}
					{creating && canWrite && (
						<form onSubmit={submit} className="form-grid">
							<label className="field">
								Name
								<Input name="name" placeholder="agent session" required autoFocus />
							</label>
							<label className="field">
								Days until it ends
								<Input name="days" type="number" min={0} placeholder="Never" />
							</label>
							<label className="field">
								Only these projects
								<Input name="projects" placeholder="projects (comma, empty = all)" />
							</label>
							<label className="field">
								Only machines labelled
								<Input name="labels" placeholder="machines (comma)" />
							</label>
							<label className="field">
								Jobs at once
								<Input name="concurrency" type="number" min={0} max={128} placeholder="No limit" />
							</label>
							<fieldset className="pick-flags wide">
								{(["read", "write", "admin"] as const).map((s) => (
									<label key={s}>
										<input type="checkbox" name={`scope_${s}`} defaultChecked={s === "read"} />
										{s}
									</label>
								))}
							</fieldset>
							<div className="acts wide">
								<Button type="submit" variant="primary" disabled={create.isPending}>
									Create token
								</Button>
								{create.error && (
									<span className="form-err" role="alert">
										{create.error.message}
									</span>
								)}
							</div>
						</form>
					)}
					<p className="muted-note pt-3">
						{canWrite
							? "Every agent write is recorded in the audit log with this token's id, name and prefix."
							: `${WRITE_ONLY_TITLE}; token creation is disabled for this credential.`}
					</p>
				</section>
			</div>

			<section className="panel pad mb-4" aria-label="Client config">
				<header className="sec-head">
					<h2 className="sec">Client config</h2>
					<CopyButton text={snippet} label={active.id === "codex" ? "Copy TOML" : "Copy JSON"} />
				</header>
				<div className="chips mb-3" role="group" aria-label="MCP client">
					{CLIENTS.map((c) => (
						<button
							key={c.id}
							type="button"
							aria-pressed={clientId === c.id}
							className="chip"
							onClick={() => setClientId(c.id)}
						>
							{c.label}
						</button>
					))}
				</div>
				{active.id === "codex" ? (
					<p className="muted-note">
						<b>CLI stdio TOML.</b> Codex writes to <code>{active.where}</code> and runs{" "}
						<code>kern mcp serve</code>, which uses the active <code>kern</code> CLI profile or{" "}
						<code>KERN_TOKEN</code>. No token is stored in this file. Use{" "}
						<code>kern mcp install codex --dry-run</code> to preview the exact entry before writing.
					</p>
				) : (
					<p className="muted-note">
						<b>Manual HTTP JSON.</b> {active.label} writes to <code>{active.where}</code>; this
						snippet embeds the bearer token in the client config. For CLI stdio instead, run{" "}
						<code>kern mcp install {active.id}</code> (or add <code>--dry-run</code>) to write a{" "}
						<code>kern mcp serve</code> entry that uses the active profile or{" "}
						<code>KERN_TOKEN</code>.
					</p>
				)}
				<pre className="payload max-w-full whitespace-pre-wrap break-all">{snippet}</pre>
			</section>

			<section className="panel pad" aria-label="Agents and tokens">
				<header className="sec-head">
					<h2 className="sec">Agents and tokens</h2>
					<Button variant="ghost" onClick={() => void tokens.refetch()}>
						<RefreshCw size={13} /> Refresh
					</Button>
				</header>
				<p className="muted-note">Last connected updates when an agent initializes MCP.</p>
				<p className={notice ? "muted-note" : "sr-only"} role="status" aria-live="polite">
					{notice}
				</p>
				{tokens.isLoading ? (
					<Spinner />
				) : tokens.isError ? (
					<div role="alert">
						<EmptyState
							title="Could not load agent tokens"
							hint={
								tokens.error instanceof Error && tokens.error.message
									? tokens.error.message
									: "The token list could not be fetched. Check the connection and retry."
							}
							action={
								<Button
									variant="ghost"
									onClick={() => void tokens.refetch()}
									disabled={tokens.isFetching}
								>
									<RefreshCw size={13} /> Retry
								</Button>
							}
						/>
					</div>
				) : rows.length === 0 ? (
					<EmptyState
						title="No agent tokens yet"
						hint="Create a scoped token above, then copy the client config or run kern mcp install."
					/>
				) : (
					<div role="list" aria-label="Agent tokens">
						{rows.map((t) => (
							<div
								key={t.id}
								role="listitem"
								className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-[var(--line)] py-3 last:border-0"
							>
								<div className="flex w-full min-w-0 flex-wrap items-baseline gap-x-2 sm:w-auto sm:flex-1">
									<span className="min-w-0 break-all font-medium text-[var(--ink)]">{t.name}</span>
									<code className="text-xs text-[var(--mute)]">{t.prefix}...</code>
								</div>
								<span className="min-w-0 flex-1 text-xs break-words text-[var(--mute)] sm:flex-none">
									{(t.scopes ?? []).join(", ")}
									{t.projects?.length ? ` - ${t.projects.join(", ")}` : ""}
									{t.labels?.length ? ` - ${t.labels.join(", ")}` : ""}
									{t.max_concurrent_jobs ? ` - cap ${t.max_concurrent_jobs}` : ""}
									{t.expires_at ? ` - ends ${relTime(t.expires_at)}` : " - never expires"}
								</span>
								<span className="ml-auto text-right text-xs text-[var(--mute)]">
									{t.last_used_at ? (
										<>
											<ShieldCheck size={11} className="inline" aria-hidden="true" /> last connected{" "}
											{relTime(t.last_used_at)}
										</>
									) : (
										"never connected"
									)}
								</span>
								<ConfirmButton
									className="btn sm"
									ask={`Revoke ${t.name}?`}
									hint="Everything that uses it stops working at once."
									action="Revoke token"
									aria-label={`Revoke token ${t.name}`}
									disabled={revoke.isPending || !canWrite}
									title={canWrite ? undefined : WRITE_ONLY_TITLE}
									onConfirm={() => revoke.mutate({ id: t.id, name: t.name })}
								>
									Revoke
								</ConfirmButton>
							</div>
						))}
					</div>
				)}
				{revoke.error && (
					<p className="form-err" role="alert">
						{revoke.error.message}
					</p>
				)}
			</section>
		</div>
	);
}
