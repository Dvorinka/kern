import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Check, Copy, KeyRound, PlugZap, RefreshCw, ShieldCheck, Trash2 } from "lucide-react";
import { useNavigate } from "react-router-dom";
import { Card, CardHeader, Button, Input, Spinner, EmptyState, PageHeader } from "../components/ui";
import { Row } from "../components/layout";
import { CopyButton } from "../components/fan/dialog";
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
	{ id: "opencode", label: "OpenCode", where: "~/.config/opencode/opencode.json" },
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
			return `[mcp_servers.kern]\ncommand = "kern"\nargs = ["mcp", "serve"]\n\n# HTTP alternative: ${url}\n# Authorization: Bearer ${tok}`;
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
	const navigate = useNavigate();
	const qc = useQueryClient();
	const [creating, setCreating] = useState(false);
	const [clientId, setClientId] = useState<ClientId>("claude");
	const [minted, setMinted] = useState<{ token: string; name: string } | null>(null);
	const [copied, setCopied] = useState(false);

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
			setMinted({
				token: res.token,
				name: String((res.record as { name?: string } | undefined)?.name ?? "agent"),
			});
			setCreating(false);
			void qc.invalidateQueries({ queryKey: ["tokens"] });
		},
	});

	const revoke = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/auth/tokens/{id}", { params: { path: { id } } })),
		onSuccess: () => void qc.invalidateQueries({ queryKey: ["tokens"] }),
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
	const copySnippet = async () => {
		try {
			await navigator.clipboard.writeText(snippet);
			setCopied(true);
			setTimeout(() => setCopied(false), 1600);
		} catch {
			setCopied(false);
		}
	};

	return (
		<div className="mx-auto min-w-0 max-w-[1100px] px-3 py-4 sm:px-6">
			<PageHeader
				mark="ok"
				title="Connect an agent"
				sub="Create a scoped token, copy the MCP config for your client, and see when an agent last connected"
				actions={
					<Button variant="default" onClick={() => navigate("/settings#s-tokens")}>
						All tokens
					</Button>
				}
			/>

			<div className="mb-4 grid gap-3 md:grid-cols-2">
				<Card>
					<CardHeader
						title="Agent connection"
						sub="MCP over streamable HTTP or the kern mcp serve stdio bridge"
					/>
					<div className="grid gap-2 px-4 pb-4 text-xs text-[var(--dim)]">
						<p className="m-0">
							MCP endpoint:{" "}
							<code className="font-mono text-[var(--ink)]">{originBase()}/api/v1/mcp</code>
						</p>
						<p className="m-0">
							Local stdio: <code className="font-mono text-[var(--ink)]">kern mcp serve</code>
						</p>
						<p className="m-0">
							Installer:{" "}
							<code className="font-mono text-[var(--ink)]">kern mcp install {active.id}</code>{" "}
							previews a diff and keeps existing client config.
						</p>
						<div className="flex flex-wrap items-center gap-2 pt-1">
							<code className="rounded-full border border-[var(--line2)] bg-[var(--raise)] px-2.5 py-1 font-mono text-[11px] text-[var(--ink)]">
								read-only by default
							</code>
							<code className="rounded-full border border-[var(--line2)] bg-[var(--raise)] px-2.5 py-1 font-mono text-[11px] text-[var(--ink)]">
								confirm=true for risky writes
							</code>
							<code className="rounded-full border border-[var(--line2)] bg-[var(--raise)] px-2.5 py-1 font-mono text-[11px] text-[var(--ink)]">
								audited with token identity
							</code>
						</div>
					</div>
				</Card>
				<Card>
					<CardHeader
						title="Create a scoped token"
						sub="Shown once; defaults to read-only"
						actions={
							<Button
								size="sm"
								variant="primary"
								onClick={() => setCreating((v) => !v)}
								disabled={!canWrite}
								title={!canWrite ? WRITE_ONLY_TITLE : "Create a scoped API token"}
							>
								<KeyRound size={13} /> New token
							</Button>
						}
					/>
					{minted && (
						<div className="border-b border-[var(--line)] bg-[var(--ok)]/5 px-4 py-3">
							<div className="flex flex-wrap items-center gap-2">
								<span className="text-xs font-semibold text-[var(--ok)]">
									{minted.name} created - copy now, shown once:
								</span>
								<code className="min-w-0 flex-1 break-all font-mono text-[11px] text-[var(--ink)]">
									{minted.token}
								</code>
								<CopyButton text={minted.token} />
							</div>
							<p className="mb-0 mt-2 text-[11px] text-[var(--dim)]">
								The snippets below now include this token. Store it securely; revoke it here when
								the agent no longer needs access.
							</p>
						</div>
					)}
					{creating && canWrite && (
						<form onSubmit={submit} className="grid gap-3 border-b border-[var(--line)] px-4 py-3">
							<div className="flex flex-wrap items-end gap-2">
								<label className="min-w-0 flex-1 text-[11px] text-[var(--faint)]">
									Name
									<Input name="name" placeholder="agent session" required className="mt-1" />
								</label>
								<label className="w-28 text-[11px] text-[var(--faint)]">
									Days
									<Input name="days" type="number" min={0} placeholder="30" className="mt-1 w-28" />
								</label>
							</div>
							<div className="flex flex-wrap items-center gap-3">
								{(["read", "write", "admin"] as const).map((s) => (
									<label
										key={s}
										className="flex cursor-pointer items-center gap-1.5 text-xs text-[var(--dim)]"
									>
										<input
											type="checkbox"
											name={`scope_${s}`}
											defaultChecked={s === "read"}
											className="accent-[var(--ink)]"
										/>
										{s}
									</label>
								))}
								<Input
									name="projects"
									placeholder="projects (comma, empty = all)"
									className="min-w-0 flex-1"
								/>
								<Input
									name="labels"
									placeholder="runner labels (comma)"
									className="min-w-0 flex-1"
								/>
								<Input
									name="concurrency"
									type="number"
									min={0}
									max={128}
									placeholder="job cap (0 = none)"
									className="w-36"
								/>
							</div>
							<div className="flex items-center gap-2">
								<Button type="submit" variant="primary" size="sm" disabled={create.isPending}>
									Create token
								</Button>
								{create.error && (
									<span className="text-xs text-[var(--err)]">{create.error.message}</span>
								)}
							</div>
						</form>
					)}
					<div className="px-4 pb-3 pt-3 text-xs text-[var(--dim)]">
						{canWrite
							? "Every agent write is recorded in the audit log with this token's id, name and prefix."
							: `${WRITE_ONLY_TITLE}; token creation is disabled for this credential.`}
					</div>
				</Card>
			</div>

			<Card className="mb-4">
				<CardHeader
					title="Client config"
					sub="Copy the snippet for your MCP client"
					actions={<CopyButton text={snippet} label="Copy config" />}
				/>
				<div className="flex flex-wrap items-center gap-2 border-b border-[var(--line)] px-4 py-3">
					{CLIENTS.map((c) => (
						<button
							key={c.id}
							type="button"
							aria-pressed={clientId === c.id}
							className={clientId === c.id ? "chip on" : "chip"}
							onClick={() => setClientId(c.id)}
						>
							{c.label}
						</button>
					))}
					<Button size="sm" variant="ghost" onClick={() => void copySnippet()}>
						{copied ? <Check size={13} /> : <Copy size={13} />}
						{copied ? "Copied" : "Copy JSON"}
					</Button>
				</div>
				<div className="px-4 pb-4 pt-3">
					<p className="mb-2 mt-0 text-xs text-[var(--dim)]">
						{active.label} writes to{" "}
						<code className="font-mono text-[var(--ink)]">{active.where}</code>. Use{" "}
						<code className="font-mono text-[var(--ink)]">
							kern mcp install {active.id} --dry-run
						</code>{" "}
						to preview the exact diff before writing.
					</p>
					<pre className="m-0 max-h-80 max-w-full overflow-auto rounded-xl border border-[var(--line2)] bg-[var(--raise)] p-3 font-mono text-[11px] leading-relaxed text-[var(--ink)] whitespace-pre-wrap break-all">
						{snippet}
					</pre>
				</div>
			</Card>

			<Card>
				<CardHeader
					title="Agents and tokens"
					sub="Last connected updates when an agent initializes MCP"
					actions={
						<Button size="sm" variant="ghost" onClick={() => void tokens.refetch()}>
							<RefreshCw size={13} /> Refresh
						</Button>
					}
				/>
				{tokens.isLoading ? (
					<div className="px-4 py-3">
						<Spinner />
					</div>
				) : rows.length === 0 ? (
					<div className="px-4 py-3">
						<EmptyState
							icon={<PlugZap size={18} />}
							title="No agent tokens yet"
							hint="Create a scoped token above, then copy the client config or run kern mcp install."
						/>
					</div>
				) : (
					rows.map((t) => (
						<Row key={t.id} className="flex-wrap gap-x-3 gap-y-1">
							<span className="w-full min-w-0 break-all font-medium sm:w-auto sm:flex-1">
								{t.name}
							</span>
							<span className="font-mono text-[11px] text-[var(--faint)]">{t.prefix}...</span>
							<span className="min-w-0 flex-1 text-[11px] break-words text-[var(--dim)] sm:flex-none">
								{(t.scopes ?? []).join(", ")}
								{t.projects?.length ? ` · ${t.projects.join(" ")}` : ""}
								{t.labels?.length ? ` · ${t.labels.join(" ")}` : ""}
								{t.max_concurrent_jobs ? ` · cap ${t.max_concurrent_jobs}` : ""}
							</span>
							<span className="ml-auto text-right text-[11px] text-[var(--faint)]">
								{t.last_used_at ? (
									<>
										<ShieldCheck size={11} className="inline" aria-hidden="true" /> last connected{" "}
										{relTime(t.last_used_at)}
									</>
								) : (
									"never connected"
								)}
							</span>
							<Button
								size="sm"
								variant="ghost"
								aria-label={`Revoke token ${t.name}`}
								disabled={revoke.isPending || !canWrite || minted?.name === t.name}
								title={!canWrite ? WRITE_ONLY_TITLE : `Revoke token ${t.name}`}
								onClick={() => revoke.mutate(t.id)}
							>
								<Trash2 size={13} />
							</Button>
						</Row>
					))
				)}
			</Card>
		</div>
	);
}
