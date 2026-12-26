import { useQuery } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { useSearchParams } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import type { FanState } from "../lib/fan-adapter";
import { relTime } from "../lib/format";
import type { NotificationDelivery, WebhookDelivery } from "../lib/types";
import { CopyButton } from "../components/fan/dialog";
import { StateNode } from "../components/fan/marks";
import { EmptyState, Spinner } from "../components/ui";

const STATUS: Record<WebhookDelivery["status"], { state: FanState; label: string }> = {
	processed: { state: "done", label: "Processed" },
	received: { state: "queued", label: "Received" },
	processing: { state: "live", label: "Processing" },
	ignored: { state: "cancelled", label: "Ignored" },
	failed: { state: "failed", label: "Failed" },
};

function useParam() {
	const [params, setParams] = useSearchParams();
	const set = (k: string, v: string) =>
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				if (v) n.set(k, v);
				else n.delete(k);
				return n;
			},
			{ replace: true },
		);
	return [params, set] as const;
}

export function DeliveriesPage() {
	const [params, setParam] = useParam();
	const outbound = params.get("tab") === "notifications";
	return (
		<div className="pg">
			<header className="ph">
				<h1>Webhooks</h1>
			</header>
			<div className="chips tabs" role="tablist" aria-label="Direction">
				{(
					[
						["", "From GitHub"],
						["notifications", "Sent by KERN"],
					] as const
				).map(([id, label]) => (
					<button
						key={id}
						type="button"
						role="tab"
						className="chip"
						aria-selected={outbound === (id !== "")}
						onClick={() => setParam("tab", id)}
					>
						{label}
					</button>
				))}
			</div>
			{outbound ? <Outbound /> : <Inbound />}
		</div>
	);
}

function Inbound() {
	const [params, setParam] = useParam();
	const status = params.get("status") ?? "";
	const event = params.get("event") ?? "";
	// The server filters; the counts always cover the whole table.
	const query: { status?: string; event?: string } = {};
	if (status) query.status = status;
	if (event) query.event = event;
	const { data, isLoading, error } = useQuery({
		queryKey: ["deliveries", status, event],
		queryFn: async () => unwrap(await client.GET("/webhooks/deliveries", { params: { query } })),
		refetchInterval: 5000,
	});
	if (isLoading) return <Spinner />;
	if (error)
		return (
			<p className="form-err" role="alert">
				{error.message}
			</p>
		);
	const deliveries = data?.deliveries ?? [];
	const total = data?.total ?? 0;
	const counts = data?.counts ?? {};
	const events = Object.entries(data?.events ?? {}).sort((a, b) => b[1] - a[1]);
	if (total === 0)
		return (
			<EmptyState
				title="GitHub has not sent anything yet"
				hint="Point a GitHub App or repository webhook at /api/v1/webhooks/github. Every push and pull request it sends is listed here."
			/>
		);
	return (
		<>
			<div className="filters">
				<div className="chips" role="group" aria-label="Status">
					{["", "processed", "failed", "received"].map((s) => (
						<button
							key={s || "all"}
							type="button"
							className="chip"
							aria-pressed={status === s}
							onClick={() => setParam("status", s)}
						>
							{s ? STATUS[s as WebhookDelivery["status"]].label : "All"}{" "}
							<em>{s ? (counts[s as keyof typeof counts] ?? 0) : total}</em>
						</button>
					))}
				</div>
				<select
					className="fld up"
					value={event}
					aria-label="Filter by event type"
					onChange={(e) => setParam("event", e.target.value)}
				>
					<option value="">Every event</option>
					{events.map(([e, n]) => (
						<option key={e} value={e}>
							{e} ({n})
						</option>
					))}
				</select>
			</div>
			{deliveries.length === 0 ? (
				<EmptyState title="No delivery matches" />
			) : (
				<ul className="feed">
					{deliveries.map((d) => (
						<Inbox key={d.id} d={d} />
					))}
				</ul>
			)}
		</>
	);
}

function Inbox({ d }: { d: WebhookDelivery }) {
	const [open, setOpen] = useState(false);
	const { data: detail, error } = useQuery({
		queryKey: ["delivery", d.id],
		queryFn: async () =>
			unwrap(await client.GET("/webhooks/deliveries/{id}", { params: { path: { id: d.id } } })),
		enabled: open,
	});
	const { state, label } = STATUS[d.status];
	const payload = detail?.delivery.payload;
	const json = payload ? JSON.stringify(payload, null, 2) : "";
	return (
		<FeedRow
			state={state}
			title={d.event}
			sub={<code>{d.delivery_id}</code>}
			note={d.error || label}
			at={d.received_at}
			open={open}
			onToggle={() => setOpen((o) => !o)}
		>
			<div className="feed-head">
				<span>
					{d.processed_at ? `Handled ${relTime(d.processed_at)}` : "Not handled yet"}
					{d.provider ? `, sent by ${d.provider}` : ""}
				</span>
				{json && <CopyButton text={json} label="Copy payload" />}
			</div>
			<pre className="payload" tabIndex={0}>
				{json || (error ? error.message : detail ? "No payload was kept." : "Loading payload...")}
			</pre>
		</FeedRow>
	);
}

function Outbound() {
	const { data, isLoading, error } = useQuery({
		queryKey: ["notification-deliveries"],
		queryFn: async () =>
			unwrap(await client.GET("/notifications/deliveries", { params: { query: { limit: 100 } } })),
		refetchInterval: 5000,
	});
	if (isLoading) return <Spinner />;
	if (error)
		return (
			<p className="form-err" role="alert">
				{error.message}
			</p>
		);
	const deliveries = data?.deliveries ?? [];
	if (deliveries.length === 0)
		return (
			<EmptyState
				title="KERN has not sent anything yet"
				hint="Set KERN_NOTIFY_URL, or a notify address in a project's settings, and finished runs are reported there."
			/>
		);
	return (
		<ul className="feed">
			{deliveries.map((d) => (
				<Outgoing key={d.id} d={d} />
			))}
		</ul>
	);
}

function Outgoing({ d }: { d: NotificationDelivery }) {
	const [open, setOpen] = useState(false);
	const state: FanState = d.dead_at ? "failed" : d.delivered_at ? "done" : "queued";
	const tries = `${d.attempts} ${d.attempts === 1 ? "try" : "tries"}`;
	return (
		<FeedRow
			state={state}
			title={d.event}
			sub={<code>{d.target_url}</code>}
			note={
				d.dead_at
					? `Gave up after ${tries}`
					: d.delivered_at
						? `Delivered${d.attempts > 1 ? ` after ${tries}` : ""}`
						: `Next try ${relTime(d.next_attempt_at)}`
			}
			at={d.created_at}
			open={open}
			onToggle={() => setOpen((o) => !o)}
		>
			<p className="mute">
				Sent to <code>{d.target_url}</code>. Passwords and tokens in the address are hidden.
			</p>
			{d.last_error && <p className="form-err">{d.last_error}</p>}
		</FeedRow>
	);
}

/** One event on the line, newest on top. */
function FeedRow({
	state,
	title,
	sub,
	note,
	at,
	open,
	onToggle,
	children,
}: {
	state: FanState;
	title: string;
	sub: ReactNode;
	note: string;
	at: string;
	open: boolean;
	onToggle: () => void;
	children: ReactNode;
}) {
	return (
		<li className={`${state}${open ? " open" : ""}`}>
			<StateNode state={state} size={28} decorative />
			<button type="button" aria-expanded={open} onClick={onToggle}>
				<b>{title}</b>
				<span>{sub}</span>
				<span className="feed-note">{note}</span>
				<small>{relTime(at)}</small>
			</button>
			{open && <div className="feed-more">{children}</div>}
		</li>
	);
}
