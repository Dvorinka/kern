import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../../lib/access";
import type { AttentionItem } from "../../lib/attention";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";
import type { Job, Run } from "../../lib/types";
import { useRunDetail } from "../../lib/use-run-details";

const REFRESH = ["run", "runs", "overview", "notifications", "runs-jobs", "projects", "queue"];

/** What is wrong, why, and the button that deals with it. */
export function Issue({
	item,
	failedJob,
	onReveal,
}: {
	item: AttentionItem;
	failedJob?: Job;
	onReveal: (run: Run) => void;
}) {
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const [done, setDone] = useState("");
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
			setDone(kind === "rerun" ? "Running again" : "Approved");
			for (const key of REFRESH) void qc.invalidateQueries({ queryKey: [key] });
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
		<>
			<h1>{item.title}</h1>
			<p className="why" role={done ? "status" : undefined}>
				{done || item.why}
			</p>
			{cause && <code>{cause}</code>}
			{tip && <p className="tip">{tip}</p>}
			{act.error && <p className="form-err">{act.error.message}</p>}
			<div className="acts">
				{kind && !done && (
					<button
						type="button"
						className="btn solid"
						disabled={act.isPending || !allowed}
						title={allowed ? undefined : kind === "rerun" ? WRITE_ONLY_TITLE : ADMIN_ONLY_TITLE}
						onClick={() => act.mutate()}
					>
						{kind === "rerun" ? "Re-run failed jobs" : kind === "fix" ? "Approve fix" : "Approve"}
					</button>
				)}
				{run ? (
					<button type="button" className="btn" onClick={() => onReveal(run)}>
						{item.tone === "fail" ? "Show the log" : "Show the run"}
					</button>
				) : (
					<Link className="btn" to={item.to}>
						{item.to === "/deliveries" ? "Open webhooks" : "Open run"}
					</Link>
				)}
			</div>
		</>
	);
}
