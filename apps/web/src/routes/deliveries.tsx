import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Bell, ChevronDown, ChevronRight, Webhook } from "lucide-react";
import { client, unwrap } from "../lib/client";
import type { NotificationDelivery, WebhookDelivery } from "../lib/types";
import { EmptyState, PageHeader, Spinner, cn } from "../components/ui";
import { WorkspaceNav } from "../components/fan/workspace-nav";
import { StatusSq } from "../components/status";
import { CopyButton } from "./settings";
import { catColor, relTime } from "../lib/format";

type DeliveryTab = "github" | "notifications";

export function DeliveriesPage() {
	const [tab, setTab] = useState<DeliveryTab>("github");
	const [statusF, setStatusF] = useState("");
	const [eventF, setEventF] = useState("");
	// filters run server-side; total/counts/events count the whole table
	// so the KPIs and pills stay true beyond the fetched window.
	const query: { status?: string; event?: string } = {};
	if (statusF) query.status = statusF;
	if (eventF) query.event = eventF;
	const { data, isLoading } = useQuery({
		queryKey: ["deliveries", statusF, eventF],
		queryFn: async () => unwrap(await client.GET("/webhooks/deliveries", { params: { query } })),
		refetchInterval: 5000,
	});

	const deliveries = data?.deliveries ?? [];
	const total = data?.total ?? 0;
	const counts = data?.counts ?? {};
	const events = Object.entries(data?.events ?? {}).sort((a, b) => b[1] - a[1]);

	return (
		<>
			<WorkspaceNav />
			<PageHeader
				mark="build"
				title="Deliveries"
				sub="Inbound GitHub webhooks and outbound notification attempts"
			/>
			<div className="detail-tabs" role="tablist" aria-label="Delivery logs">
				{(
					[
						["github", "GitHub webhooks"],
						["notifications", "Notification deliveries"],
					] as [DeliveryTab, string][]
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
			{tab === "notifications" ? (
				<NotificationDeliveries />
			) : isLoading ? (
				<Spinner />
			) : (
				<>
					{total > 0 && (
						<div className="panel kpis mb-4">
							<div className="kpi">
								<div className="k">deliveries</div>
								<div className="v">{total}</div>
								<div className="c">last received {relTime(deliveries[0]?.received_at)}</div>
							</div>
							<div className="kpi">
								<div className="k">failed</div>
								<div className="v">{counts.failed ?? 0}</div>
								<div className="c">
									{total
										? `${Math.round(((total - (counts.failed ?? 0)) / total) * 100)}% processed`
										: "—"}
								</div>
							</div>
							<div className="kpi">
								<div className="k">top event</div>
								<div className="v flex items-center gap-2" style={{ fontSize: 22 }}>
									{events[0] && (
										<span
											className="inline-block h-2.5 w-2.5 shrink-0 rounded-full"
											style={{ background: catColor(events[0][0]) }}
										/>
									)}
									<span className="truncate">{events[0]?.[0] ?? "—"}</span>
								</div>
								<div className="c">{events[0] ? `${events[0][1]} of ${total}` : ""}</div>
							</div>
						</div>
					)}
					<div className="panel">
						{total === 0 ? (
							<EmptyState
								icon={<Webhook size={19} />}
								title="No deliveries"
								hint="Configure a GitHub webhook or App to point at /api/v1/webhooks/github."
							/>
						) : (
							<>
								<div className="flex flex-wrap items-center gap-2 border-b border-[var(--line)] px-4 py-2.5">
									{["", "processed", "failed", "received"].map((s) => {
										const n = s ? (counts[s] ?? 0) : total;
										return (
											<button
												key={s || "all"}
												type="button"
												className={cn("jpill", statusF === s && "on")}
												aria-pressed={statusF === s}
												onClick={() => setStatusF(s)}
											>
												{s || "all"} · {n}
											</button>
										);
									})}
									<select
										className="fsel ml-auto"
										value={eventF}
										aria-label="Filter by event type"
										onChange={(e) => setEventF(e.target.value)}
									>
										<option value="">All events</option>
										{events.map(([e, n]) => (
											<option key={e} value={e}>
												{e} ({n})
											</option>
										))}
									</select>
								</div>
								{deliveries.length === 0 && (
									<div className="emptynote flush">No deliveries match this filter.</div>
								)}
								{deliveries.map((d) => (
									<DeliveryRow key={d.id} d={d} />
								))}
							</>
						)}
					</div>
				</>
			)}
		</>
	);
}

function NotificationDeliveries() {
	const { data, isLoading, error } = useQuery({
		queryKey: ["notification-deliveries"],
		queryFn: async () =>
			unwrap(await client.GET("/notifications/deliveries", { params: { query: { limit: 100 } } })),
		refetchInterval: 5000,
	});
	const deliveries = data?.deliveries ?? [];
	const dead = deliveries.filter((d) => d.dead_at != null).length;
	const pending = deliveries.filter((d) => d.delivered_at == null && d.dead_at == null).length;
	const delivered = deliveries.filter((d) => d.delivered_at != null && d.dead_at == null).length;
	return (
		<>
			{deliveries.length > 0 && (
				<div className="panel kpis mb-4">
					<div className="kpi">
						<div className="k">attempts</div>
						<div className="v">{deliveries.length}</div>
						<div className="c">recent outbound notifications</div>
					</div>
					<div className="kpi">
						<div className="k">delivered</div>
						<div className="v">{delivered}</div>
						<div className="c">accepted by target</div>
					</div>
					<div className="kpi">
						<div className="k">dead</div>
						<div className="v" style={dead ? { color: "var(--err)" } : undefined}>
							{dead}
						</div>
						<div className="c">gave up after retries</div>
					</div>
					<div className="kpi">
						<div className="k">pending</div>
						<div className="v">{pending}</div>
						<div className="c">awaiting next attempt</div>
					</div>
				</div>
			)}
			<div className="panel">
				<div className="phead">
					<span className="pt">Notification deliveries</span>
					<span className="r">target URL secrets masked by server · payloads hidden</span>
				</div>
				{isLoading ? (
					<Spinner />
				) : error ? (
					<div className="px-4 py-3 text-xs text-[var(--err)]">{error.message}</div>
				) : deliveries.length === 0 ? (
					<EmptyState
						icon={<Bell size={19} />}
						title="No notification deliveries"
						hint="Outbound webhook attempts appear after a run finishes and KERN_NOTIFY_URL is configured."
					/>
				) : (
					deliveries.map((d) => <NotificationDeliveryRow key={d.id} d={d} />)
				)}
			</div>
		</>
	);
}

function NotificationDeliveryRow({ d }: { d: NotificationDelivery }) {
	const state = d.dead_at
		? { label: "dead", cls: "err" }
		: d.delivered_at
			? { label: "delivered", cls: "ok" }
			: { label: "pending", cls: "warn" };
	return (
		<div className="border-b border-[var(--line)] px-4 py-3 text-xs last:border-0">
			<div className="flex flex-wrap items-center gap-2">
				<span className={`rpill ${state.cls}`}>{state.label}</span>
				<span className="font-mono font-medium" style={{ color: catColor(d.event) }}>
					{d.event}
				</span>
				<span className="text-[var(--faint)]">
					{d.attempts} attempt{d.attempts === 1 ? "" : "s"}
				</span>
				<span className="ml-auto text-[var(--faint)]">created {relTime(d.created_at)}</span>
			</div>
			<div
				className="mt-1.5 min-w-0 break-all rounded border border-[var(--line)] bg-[var(--bg)] px-2 py-1 font-mono text-[11px] text-[var(--dim)]"
				title="Target URL with credentials and token-like segments masked"
			>
				{d.target_url}
			</div>
			<div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-[var(--faint)]">
				<span>delivered {d.delivered_at ? relTime(d.delivered_at) : "-"}</span>
				<span>dead {d.dead_at ? relTime(d.dead_at) : "-"}</span>
				{!d.delivered_at && !d.dead_at && <span>next attempt {relTime(d.next_attempt_at)}</span>}
			</div>
			{d.last_error && (
				<div className="mt-1.5 break-words text-[11px] text-[var(--err)]">
					last error: {d.last_error}
				</div>
			)}
		</div>
	);
}

function DeliveryRow({ d }: { d: WebhookDelivery }) {
	const [open, setOpen] = useState(false);
	const { data: detail } = useQuery({
		queryKey: ["delivery", d.id],
		queryFn: async () =>
			unwrap(await client.GET("/webhooks/deliveries/{id}", { params: { path: { id: d.id } } })),
		enabled: open,
	});
	return (
		<div
			className={cn("border-b border-[var(--line)] last:border-0", open && "bg-[var(--raise2)]/50")}
		>
			<button
				type="button"
				onClick={() => setOpen((o) => !o)}
				aria-expanded={open}
				className="flex w-full cursor-pointer items-center gap-3 px-4 py-2 text-left hover:bg-[var(--raise2)]"
			>
				{open ? (
					<ChevronDown size={13} className="shrink-0 text-[var(--faint)]" />
				) : (
					<ChevronRight size={13} className="shrink-0 text-[var(--faint)]" />
				)}
				<span className="flex w-24 shrink-0 items-center gap-2 font-mono text-xs text-[var(--dim)]">
					<StatusSq status={d.status} />
					{d.status}
				</span>
				<span
					className="w-28 shrink-0 text-[13px] font-medium"
					style={{ color: catColor(d.event) }}
				>
					{d.event}
				</span>
				<span className="min-w-0 flex-1 truncate font-mono text-xs text-[var(--faint)]">
					{d.delivery_id}
				</span>
				{d.error && (
					<span
						className="max-w-64 truncate text-xs"
						style={{ color: d.status === "failed" ? "var(--err)" : "var(--faint)" }}
					>
						{d.error}
					</span>
				)}
				<span className="w-20 shrink-0 text-right text-xs text-[var(--faint)]">
					{relTime(d.received_at)}
				</span>
			</button>
			{open && (
				<div className="border-t border-[var(--line)]">
					<div className="flex items-center gap-3 px-4 py-1.5 text-[11px] text-[var(--faint)]">
						<span>
							{d.processed_at ? `processed ${relTime(d.processed_at)}` : "not yet processed"}
							{d.provider ? ` · ${d.provider}` : ""}
						</span>
						{detail?.delivery.payload && (
							<span className="ml-auto flex items-center gap-1">
								Copy JSON
								<CopyButton text={JSON.stringify(detail.delivery.payload, null, 2)} />
							</span>
						)}
					</div>
					<pre className="max-h-96 overflow-auto px-4 pb-3 font-mono text-[11px] leading-relaxed text-[var(--dim)]">
						{detail?.delivery.payload
							? JSON.stringify(detail.delivery.payload, null, 2)
							: "Loading payload..."}
					</pre>
				</div>
			)}
		</div>
	);
}
