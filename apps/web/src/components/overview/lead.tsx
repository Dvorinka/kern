import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Check, RotateCw } from "lucide-react";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../../lib/access";
import type { AttentionItem } from "../../lib/attention";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";
import type { Job, Run } from "../../lib/types";
import { useRunDetail } from "../../lib/use-run-details";
import { StateNode } from "../fan/marks";

const FIRST = 4;

/** The one thing to deal with now, said large, with its fix; the rest below it. */
export function Lead({
	items,
	jobsByRun,
	onReveal,
	calm,
}: {
	items: AttentionItem[];
	jobsByRun: Map<string, Job[]>;
	onReveal: (run: Run) => void;
	/** What to say when nothing needs a person. */
	calm: string;
}) {
	const [picked, setPicked] = useState<string | null>(null);
	const [all, setAll] = useState(false);
	const [done, setDone] = useState<Record<string, string>>({});
	const lead = items.find((i) => i.id === picked) ?? items[0];
	if (!lead)
		return (
			<section className="lead" aria-label="Status">
				<h1>Nothing needs you</h1>
				<p className="lead-why">{calm}</p>
			</section>
		);
	const rest = items.filter((i) => i !== lead);
	const shown = all ? rest : rest.slice(0, rest.length === FIRST + 1 ? FIRST + 1 : FIRST);
	return (
		<section className="lead" aria-label="To resolve">
			<Issue
				key={lead.id}
				item={lead}
				done={done[lead.id]}
				failedJob={lead.run && jobsByRun.get(lead.run.id)?.find((j) => j.conclusion === "failure")}
				onDone={(word) => setDone((d) => ({ ...d, [lead.id]: word }))}
				onReveal={onReveal}
			/>
			{rest.length > 0 && (
				<ul className="lead-rest" aria-label="Also needs you">
					{shown.map((item) => (
						<li key={item.id}>
							<button type="button" title={item.why} onClick={() => setPicked(item.id)}>
								<StateNode state={NODE[item.tone]} size={18} decorative />
								<span>{item.title}</span>
								{done[item.id] && <small>{done[item.id]}</small>}
							</button>
						</li>
					))}
					{shown.length < rest.length && (
						<li>
							<button type="button" className="lead-more" onClick={() => setAll(true)}>
								Show {rest.length - shown.length} more
							</button>
						</li>
					)}
				</ul>
			)}
		</section>
	);
}

const NODE = { fail: "failed", hold: "approval", off: "cancelled" } as const;

function Issue({
	item,
	done,
	failedJob,
	onDone,
	onReveal,
}: {
	item: AttentionItem;
	done?: string;
	failedJob?: Job;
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
	const detail = useRunDetail(failedJob ? run?.id : undefined);
	const step = detail.data?.jobs
		.find((j) => j.id === failedJob?.id)
		?.steps?.find((s) => s.conclusion === "failure");
	const cause = step?.diagnosis?.summary || failedJob?.error || "";
	const tip = step?.diagnosis?.suggestion;
	const allowed = kind === "rerun" ? canWrite : canAdmin;

	return (
		<div className={`issue ${item.tone}`}>
			<h1>{item.title}</h1>
			<p className="lead-why">{done ?? item.why}</p>
			{cause && <code className="lead-cause">{cause}</code>}
			{tip && <p className="lead-tip">{tip}</p>}
			{act.error && <p className="form-err">{act.error.message}</p>}
			<div className="lead-acts">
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
						{kind === "rerun" ? "Re-run failed jobs" : kind === "fix" ? "Approve fix" : "Approve"}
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
	);
}
