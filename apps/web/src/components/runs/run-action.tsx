import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ADMIN_ONLY_TITLE, WRITE_ONLY_TITLE } from "../../lib/access";
import { useAuth } from "../../lib/auth";
import { client, unwrap } from "../../lib/client";
import type { Run } from "../../lib/types";

// RunAction offers the one thing a run in this state is waiting for.
export function RunAction({ run, solid }: { run: Run; solid?: boolean }) {
	const qc = useQueryClient();
	const { canAdmin, canWrite } = useAuth();
	const kind =
		run.status === "awaiting_approval"
			? "approve"
			: run.status === "in_progress" || run.status === "queued"
				? "cancel"
				: run.conclusion === "failure"
					? "rerun"
					: null;
	const act = useMutation({
		mutationFn: async () => {
			const params = { path: { id: run.id } };
			if (kind === "approve") {
				unwrap(await client.POST("/runs/{id}/approve", { params }));
			} else if (kind === "cancel") {
				unwrap(await client.POST("/runs/{id}/cancel", { params }));
			} else {
				unwrap(await client.POST("/runs/{id}/rerun", { params, body: { failed: true } }));
			}
		},
		onSuccess: () => {
			for (const key of ["run", "runs", "runs-jobs", "overview", "queue"])
				void qc.invalidateQueries({ queryKey: [key] });
		},
	});
	if (!kind) return null;
	const allowed = kind === "approve" ? canAdmin : canWrite;
	const label = { approve: "Approve run", cancel: "Cancel run", rerun: "Re-run failed jobs" }[kind];
	const denied = kind === "approve" ? ADMIN_ONLY_TITLE : WRITE_ONLY_TITLE;
	return (
		<button
			type="button"
			className={solid ? "btn solid" : "btn"}
			disabled={act.isPending || !allowed}
			title={act.error?.message ?? (allowed ? undefined : denied)}
			aria-label={`${label}: ${run.workflow_name} #${run.run_number}`}
			onClick={() => act.mutate()}
		>
			{act.error ? `${label} (retry)` : label}
		</button>
	);
}
