import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Bell } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import type { Notification } from "../lib/types";
import type { FanState } from "../lib/fan-adapter";
import { relTime } from "../lib/format";
import { StateNode } from "./fan/marks";

const KIND_STATE: Record<Notification["kind"], FanState> = {
	run_approval: "approval",
	remediation: "approval",
	run_failed: "failed",
	runner_offline: "cancelled",
	webhook_failed: "failed",
};

// Attention feed, fully derived server-side — a row vanishes the moment its
// cause is resolved. The bell badge counts only actionable kinds.
export function NotificationsBell() {
	const qc = useQueryClient();
	const [open, setOpen] = useState(false);
	const ref = useRef<HTMLDivElement>(null);

	const { data } = useQuery({
		queryKey: ["notifications"],
		queryFn: async () => unwrap(await client.GET("/notifications")),
		refetchInterval: 15000,
	});
	const approve = useMutation({
		mutationFn: async (n: Notification) =>
			unwrap(
				await client.POST("/jobs/{id}/remediate", {
					params: { path: { id: n.job_id ?? "" } },
					body: { step: n.step ?? 0 },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["notifications"] });
			qc.invalidateQueries({ queryKey: ["run"] });
		},
	});
	const dismiss = useMutation({
		mutationFn: async (n: Notification) =>
			unwrap(
				await client.POST("/jobs/{id}/remediate-dismiss", {
					params: { path: { id: n.job_id ?? "" } },
					body: { step: n.step ?? 0 },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["notifications"] }),
	});

	useEffect(() => {
		if (!open) return;
		const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
		const onDown = (e: PointerEvent) => {
			if (!ref.current?.contains(e.target as Node)) setOpen(false);
		};
		window.addEventListener("keydown", onKey);
		window.addEventListener("pointerdown", onDown);
		return () => {
			window.removeEventListener("keydown", onKey);
			window.removeEventListener("pointerdown", onDown);
		};
	}, [open]);

	const items = data?.notifications ?? [];
	const actionable = items.filter(
		(n) => n.kind === "run_approval" || n.kind === "remediation",
	).length;

	return (
		<div ref={ref}>
			<button
				type="button"
				className="dock-icon"
				onClick={() => setOpen((o) => !o)}
				aria-label="Notifications"
				aria-expanded={open}
				title={actionable ? `${actionable} waiting for you` : "Notifications"}
			>
				<Bell size={20} strokeWidth={2.2} />
				{actionable > 0 && <i aria-hidden="true" />}
			</button>
			{open && (
				<section className="ndrop" aria-label="Notifications">
					<h2>Notifications</h2>
					{items.length === 0 && <p className="nempty">Nothing needs attention.</p>}
					{items.map((n) => (
						<div className="nrow" key={n.id}>
							<StateNode state={KIND_STATE[n.kind]} size={28} decorative />
							<Link to={n.href} onClick={() => setOpen(false)}>
								{n.title}
							</Link>
							<div className="ns">
								{n.kind === "runner_offline" && n.sub
									? n.sub
									: [n.sub, relTime(n.created_at)].filter(Boolean).join(", ")}
								{n.fix?.map((f) => (
									<code key={f} className="nfix" title={f}>
										{f}
									</code>
								))}
								{n.kind === "remediation" && (
									<div className="na">
										<button
											type="button"
											disabled={approve.isPending}
											onClick={() => approve.mutate(n)}
										>
											Approve fix
										</button>
										<button
											type="button"
											disabled={dismiss.isPending}
											onClick={() => dismiss.mutate(n)}
										>
											Dismiss
										</button>
									</div>
								)}
							</div>
						</div>
					))}
				</section>
			)}
		</div>
	);
}
