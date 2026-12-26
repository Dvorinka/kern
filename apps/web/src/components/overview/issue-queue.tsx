import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Check, ChevronDown, RotateCw } from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../../lib/access";
import type { AttentionItem } from "../../lib/attention";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";
import type { Job, Run } from "../../lib/types";
import { useRunDetail } from "../../lib/use-run-details";
import { StateNode } from "../fan/marks";

/** Everything that needs a person, each with the way to fix it. */
export function IssueQueue({
	items,
	jobsByRun,
	onReveal,
	activeRun,
}: {
	items: AttentionItem[];
	jobsByRun: Map<string, Job[]>;
	onReveal: (run: Run) => void;
	activeRun?: string;
}) {
	// The first issue is open until someone picks another, or closes it.
	const [picked, setPicked] = useState<string | null | undefined>(undefined);
	const [done, setDone] = useState<Record<string, string>>({});
	const open = picked === undefined ? items[0]?.id : picked;

	if (items.length === 0) {
		return (
			<section className="queue clear">
				<Check size={18} aria-hidden="true" />
				<p>Nothing needs you. Failures and approvals show up here with their fix.</p>
			</section>
		);
	}
	return (
		<section className="queue">
			<h2>Resolve</h2>
			<ol>
				{items.map((item) => (
					<Issue
						key={item.id}
						item={item}
						open={item.id === open}
						active={item.run != null && item.run.id === activeRun}
						done={done[item.id]}
						failedJob={
							item.run && jobsByRun.get(item.run.id)?.find((j) => j.conclusion === "failure")
						}
						onToggle={() => setPicked(item.id === open ? null : item.id)}
						onDone={(word) => setDone((d) => ({ ...d, [item.id]: word }))}
						onReveal={onReveal}
					/>
				))}
			</ol>
		</section>
	);
}

function Issue({
	item,
	open,
	active,
	done,
	failedJob,
	onToggle,
	onDone,
	onReveal,
}: {
	item: AttentionItem;
	open: boolean;
	active: boolean;
	done?: string;
	failedJob?: Job;
	onToggle: () => void;
	onDone: (word: string) => void;
	onReveal: (run: Run) => void;
}) {
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const { run, fix } = item;
	const kind = fix ? "fix" : item.approve ? "approve" : run ? "rerun" : null;
	const act = useMutation({
		mutationFn: async () => {
			if (kind === "fix") {
				unwrap(
					await client.POST("/jobs/{id}/remediate", {
						params: { path: { id: fix!.job_id ?? "" } },
						body: { step: fix!.step ?? 0 },
					}),
				);
			} else if (kind === "approve") {
				unwrap(await client.POST("/runs/{id}/approve", { params: { path: { id: run!.id } } }));
			} else {
				unwrap(
					await client.POST("/runs/{id}/rerun", {
						params: { path: { id: run!.id } },
						body: { failed: true },
					}),
				);
			}
		},
		onSuccess: () => {
			onDone(kind === "rerun" ? "Running again" : "Approved");
			for (const key of [
				"run",
				"runs",
				"overview",
				"notifications",
				"runs-jobs",
				"projects",
				"queue",
			])
				void qc.invalidateQueries({ queryKey: [key] });
		},
	});
	const detail = useRunDetail(open && failedJob ? run?.id : undefined);
	const step = detail.data?.jobs
		.find((j) => j.id === failedJob?.id)
		?.steps?.find((s) => s.conclusion === "failure");
	const cause = step?.diagnosis?.summary || failedJob?.error || "";
	const tip = step?.diagnosis?.suggestion;
	const allowed = kind === "rerun" ? canWrite : canAdmin;
	const id = `issue-${item.id}`;

	return (
		<li className={`issue ${item.tone}${open ? " open" : ""}${active ? " active" : ""}`}>
			<button
				type="button"
				className="issue-head"
				aria-expanded={open}
				aria-controls={id}
				onClick={onToggle}
			>
				<StateNode
					state={item.tone === "fail" ? "failed" : item.tone === "hold" ? "approval" : "cancelled"}
					size={20}
					decorative
				/>
				<span>
					<b>{item.title}</b>
					<small>{done ?? item.why}</small>
				</span>
				<ChevronDown size={16} aria-hidden="true" />
			</button>
			{open && (
				<div className="issue-body" id={id}>
					{cause && <code>{cause}</code>}
					{tip && <p>{tip}</p>}
					{act.error && <p className="form-err">{act.error.message}</p>}
					<div>
						{kind && !done && (
							<button
								type="button"
								className="btn solid"
								disabled={act.isPending || !allowed}
								title={allowed ? undefined : kind === "rerun" ? WRITE_ONLY_TITLE : ADMIN_ONLY_TITLE}
								onClick={() => act.mutate()}
							>
								{kind === "rerun" ? (
									<RotateCw size={14} aria-hidden="true" />
								) : (
									<Check size={15} aria-hidden="true" />
								)}
								{kind === "rerun"
									? "Re-run failed jobs"
									: kind === "fix"
										? "Approve fix"
										: "Approve"}
							</button>
						)}
						{run ? (
							<button type="button" className="btn" onClick={() => onReveal(run)}>
								{item.tone === "fail" ? "Show the log" : "Show the run"}
							</button>
						) : (
							<Link className="btn" to={item.to}>
								{item.to === "/runners"
									? "Open Fleet"
									: item.to.startsWith("/runners")
										? "Open runner"
										: item.to === "/deliveries"
											? "Open webhooks"
											: "Open run"}
							</Link>
						)}
					</div>
				</div>
			)}
		</li>
	);
}
