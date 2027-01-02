import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Input, Spinner } from "../ui";
import { ADMIN_ONLY_TITLE } from "../../lib/access";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";

type SettingGroup = { id: string; label: string };
type RuntimeSetting = {
	key: string;
	env_var: string;
	group: string;
	label: string;
	description: string;
	type: "string" | "int" | "bool" | "duration" | "url" | "csv" | "enum" | "secret";
	default: string;
	value: string;
	secret: boolean;
	secret_set: boolean;
	bootstrap_only: boolean;
	hot_reload: boolean;
	allowed?: string[];
	min?: number;
	max?: number;
	source: "override" | "env" | "default";
	revision: number;
	drift: boolean;
	env_present: boolean;
};

type EnvSyncStatus = {
	status: "synced" | "unconfigured" | "error";
	path?: string;
	updated?: string[];
	removed?: string[];
	drifted?: string[];
	backup?: string;
	error?: string;
};

type RuntimeResponse = {
	groups: SettingGroup[];
	settings: RuntimeSetting[];
	env_sync: EnvSyncStatus;
	env_file_configured: boolean;
};

function sourceLabel(source: RuntimeSetting["source"]) {
	if (source === "override") return "App override";
	if (source === "env") return "Environment";
	return "Default";
}

export function RuntimeSettingsPanel() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const [drafts, setDrafts] = useState<Record<string, string>>({});
	const [preview, setPreview] = useState<{
		changes: Array<{ key: string; env_var: string; value: string; restart_required: boolean }>;
		restart_required?: string[];
	} | null>(null);
	const [notice, setNotice] = useState<string>("");

	const query = useQuery({
		queryKey: ["runtime-settings"],
		enabled: canAdmin,
		queryFn: async () =>
			unwrap(await client.GET("/settings/runtime")) as unknown as RuntimeResponse,
	});

	const save = useMutation({
		mutationFn: async (vars: { values: Record<string, string>; dry_run: boolean }) =>
			unwrap(
				await client.PATCH("/settings/runtime", {
					body: {
						values: vars.values,
						dry_run: vars.dry_run,
					},
				}),
			) as unknown as {
				env_sync?: EnvSyncStatus;
				restart_required?: string[];
				changes?: Array<{
					key: string;
					env_var: string;
					value: string;
					restart_required: boolean;
				}>;
			},
		onSuccess: (res, vars) => {
			if (vars.dry_run) {
				setPreview({ changes: res.changes ?? [], restart_required: res.restart_required });
				return;
			}
			setDrafts({});
			setPreview(null);
			const restart = res.restart_required?.length
				? ` Restart required for: ${res.restart_required.join(", ")}.`
				: "";
			const syncMsg =
				res.env_sync?.status === "error"
					? ` ENV sync failed: ${res.env_sync.error ?? "unknown error"}.`
					: res.env_sync?.status === "unconfigured"
						? " Managed ENV file is not configured."
						: " ENV file synced.";
			setNotice(`Saved.${restart}${syncMsg}`);
			qc.invalidateQueries({ queryKey: ["runtime-settings"] });
		},
	});

	const resetKey = useMutation({
		mutationFn: async (key: string) =>
			unwrap(
				await client.DELETE("/settings/runtime/{key}", {
					params: { path: { key } },
				}),
			) as unknown as { env_sync?: EnvSyncStatus },
		onSuccess: (_, key) => {
			setNotice(`Reset ${key} to environment/default.`);
			qc.invalidateQueries({ queryKey: ["runtime-settings"] });
		},
	});

	const syncEnv = useMutation({
		mutationFn: async () =>
			unwrap(await client.POST("/settings/runtime/sync")) as unknown as {
				env_sync?: EnvSyncStatus;
			},
		onSuccess: (res) => {
			const status = res.env_sync?.status ?? "unknown";
			setNotice(
				status === "error"
					? `ENV sync error: ${res.env_sync?.error ?? "unknown error"}`
					: `ENV sync: ${status}.`,
			);
			qc.invalidateQueries({ queryKey: ["runtime-settings"] });
		},
	});

	if (!canAdmin) {
		return <p className="muted-note">{ADMIN_ONLY_TITLE}</p>;
	}
	if (query.isPending) {
		return <Spinner />;
	}
	if (query.error) {
		return (
			<p className="form-err" role="alert">
				{query.error.message}
			</p>
		);
	}
	const data = query.data;
	const pendingKeys = Object.keys(drafts);
	const drifted = data.env_sync?.drifted ?? [];

	return (
		<div className="stack" data-testid="runtime-settings-panel">
			<div className="row" style={{ flexWrap: "wrap", gap: "0.5rem", alignItems: "center" }}>
				<span className="muted-note">
					ENV sync: <strong>{data.env_sync?.status ?? "unknown"}</strong>
					{data.env_sync?.path ? ` (${data.env_sync.path})` : ""}
					{drifted.length > 0 ? ` - drifted: ${drifted.join(", ")}` : ""}
				</span>
				<Button variant="ghost" disabled={syncEnv.isPending} onClick={() => syncEnv.mutate()}>
					{syncEnv.isPending ? "Syncing..." : "Sync ENV"}
				</Button>
				{pendingKeys.length > 0 && (
					<>
						<Button
							variant="ghost"
							disabled={save.isPending}
							onClick={() => save.mutate({ values: drafts, dry_run: true })}
						>
							Preview ({pendingKeys.length})
						</Button>
						<Button
							disabled={save.isPending}
							onClick={() => save.mutate({ values: drafts, dry_run: false })}
						>
							{save.isPending ? "Saving..." : `Save (${pendingKeys.length})`}
						</Button>
					</>
				)}
			</div>

			{data.env_sync?.status === "error" && (
				<p className="form-err" role="alert">
					ENV writeback error: {data.env_sync.error}
				</p>
			)}
			{(save.error || resetKey.error || syncEnv.error) && (
				<p className="form-err" role="alert">
					{(save.error ?? resetKey.error ?? syncEnv.error)?.message}
				</p>
			)}
			{notice && (
				<p className="muted-note" role="status">
					{notice}
				</p>
			)}
			{preview && (
				<div className="muted-note" role="region" aria-label="Pending setting changes">
					<strong>Preview:</strong> {preview.changes.map((c) => `${c.key}=${c.value}`).join(", ")}
				</div>
			)}

			{data.groups.map((group) => {
				const items = data.settings.filter((s) => s.group === group.id);
				if (items.length === 0) return null;
				return (
					<section key={group.id} className="stack" aria-label={group.label}>
						<h3 style={{ margin: 0 }}>{group.label}</h3>
						<dl className="kv">
							{items.map((item) => {
								const dirty = Object.prototype.hasOwnProperty.call(drafts, item.key);
								const shownValue = dirty ? drafts[item.key] : item.value;
								return (
									<div
										key={item.key}
										style={{
											display: "grid",
											gap: "0.35rem",
											padding: "0.5rem 0",
											borderBottom: "1px solid var(--line)",
										}}
									>
										<dt>
											<strong>{item.label}</strong>{" "}
											<code style={{ fontSize: "0.8em" }}>{item.env_var}</code>{" "}
											<span className="pill">{sourceLabel(item.source)}</span>{" "}
											{!item.bootstrap_only && !item.hot_reload && (
												<span className="pill">Restart</span>
											)}
											{item.drift && <span className="pill">Drift</span>}
										</dt>
										<dd style={{ margin: 0, display: "flex", flexWrap: "wrap", gap: "0.5rem" }}>
											{item.bootstrap_only ? (
												<span className="muted-note">
													{item.secret
														? item.secret_set
															? "set (bootstrap-only)"
															: "not set (bootstrap-only)"
														: item.value || item.default || "(empty)"}
												</span>
											) : item.type === "bool" ? (
												<select
													className="fsel"
													aria-label={item.label}
													value={shownValue || item.default || "false"}
													onChange={(e) => setDrafts((d) => ({ ...d, [item.key]: e.target.value }))}
												>
													<option value="true">true</option>
													<option value="false">false</option>
												</select>
											) : item.type === "enum" ? (
												<select
													className="fsel"
													aria-label={item.label}
													value={shownValue || item.default}
													onChange={(e) => setDrafts((d) => ({ ...d, [item.key]: e.target.value }))}
												>
													{(item.allowed ?? []).map((opt) => (
														<option key={opt} value={opt}>
															{opt}
														</option>
													))}
												</select>
											) : (
												<Input
													type={item.secret ? "password" : "text"}
													aria-label={item.label}
													placeholder={
														item.secret
															? item.secret_set
																? "set (enter new value to replace)"
																: "not set"
															: item.default || ""
													}
													value={item.secret ? (drafts[item.key] ?? "") : shownValue}
													onChange={(e) => setDrafts((d) => ({ ...d, [item.key]: e.target.value }))}
												/>
											)}
											{!item.bootstrap_only && item.source === "override" && (
												<Button
													variant="ghost"
													disabled={resetKey.isPending}
													onClick={() => resetKey.mutate(item.key)}
												>
													Reset
												</Button>
											)}
										</dd>
										<span className="muted-note" style={{ fontSize: "0.85em" }}>
											{item.description}
										</span>
									</div>
								);
							})}
						</dl>
					</section>
				);
			})}
		</div>
	);
}
