import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { client, unwrap } from "../../lib/client";
import type { Run } from "../../lib/types";
import { Dialog } from "./dialog";
import { ProjectTile } from "./marks";

export function RunWorkflowDialog({
	defaultProject,
	onClose,
	onStarted,
}: {
	defaultProject?: string;
	onClose: () => void;
	onStarted: (run: Run) => void;
}) {
	const qc = useQueryClient();
	const { data: projectsData } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const projects = projectsData?.projects ?? [];
	const [slug, setSlug] = useState(defaultProject ?? "");
	const activeSlug = slug || projects[0]?.slug || "";
	const activeProject = projects.find((p) => p.slug === activeSlug);

	const { data: wfData, isLoading: wfLoading } = useQuery({
		queryKey: ["workflows", activeSlug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/workflows", {
					params: { path: { project: activeSlug } },
				}),
			),
		enabled: Boolean(activeSlug),
	});
	const workflows = (wfData?.workflows ?? []).filter((w) => !w.disabled);
	const [wfId, setWfId] = useState("");
	const activeWf = workflows.find((w) => w.id === wfId) ?? workflows[0];
	const [branch, setBranch] = useState("");
	const [splitAuto, setSplitAuto] = useState(false);
	const [eachRunner, setEachRunner] = useState(false);

	const trigger = useMutation({
		mutationFn: async () => {
			if (!activeSlug || !activeWf) throw new Error("Choose a project and workflow.");
			const refName = (branch || activeProject?.default_branch || "main").trim();
			const ref = refName.startsWith("refs/") ? refName : `refs/heads/${refName}`;
			return unwrap(
				await client.POST("/projects/{project}/workflows/{workflowID}/runs", {
					params: { path: { project: activeSlug, workflowID: activeWf.id } },
					body: {
						event: "workflow_dispatch",
						ref,
						split_auto: splitAuto,
						each_runner: eachRunner,
					},
				}),
			);
		},
		onSuccess: (res) => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["overview"] });
			onStarted(res.run);
		},
	});

	const submit = (e: FormEvent) => {
		e.preventDefault();
		void trigger.mutateAsync().catch(() => {});
	};

	return (
		<Dialog title="Run a workflow" onClose={onClose} sheet>
			<h2 className="sheet-title">Run a workflow</h2>
			<form onSubmit={submit} className="fan-form">
				<fieldset className="picks">
					<legend>Project</legend>
					{projects.length === 0 && <p className="muted-note">No projects enrolled yet.</p>}
					{projects.map((p) => (
						<label key={p.id}>
							<input
								type="radio"
								name="project"
								checked={p.slug === activeSlug}
								onChange={() => {
									setSlug(p.slug);
									setWfId("");
									setBranch(p.default_branch || "main");
								}}
							/>
							<ProjectTile slug={p.slug} size={26} />
							<span>{p.slug}</span>
						</label>
					))}
				</fieldset>
				<fieldset className="picks">
					<legend>Workflow</legend>
					{wfLoading && <p className="muted-note">Loading workflows...</p>}
					{!wfLoading && workflows.length === 0 && (
						<p className="muted-note">No enabled workflows found. Sync the project first.</p>
					)}
					{workflows.map((w) => (
						<label key={w.id}>
							<input
								type="radio"
								name="workflow"
								checked={w.id === activeWf?.id}
								onChange={() => setWfId(w.id)}
							/>
							<span>{w.name}</span>
						</label>
					))}
				</fieldset>
				<label className="field">
					Branch or ref
					<input
						value={branch}
						placeholder={activeProject?.default_branch || "main"}
						onChange={(e) => setBranch(e.target.value)}
					/>
				</label>
				<div className="pick-flags">
					<label>
						<input
							type="checkbox"
							checked={splitAuto}
							onChange={(e) => setSplitAuto(e.target.checked)}
						/>
						Auto-split across free slots
					</label>
					<label>
						<input
							type="checkbox"
							checked={eachRunner}
							onChange={(e) => setEachRunner(e.target.checked)}
						/>
						Run once on every matching machine
					</label>
				</div>
				{trigger.error && <p className="form-err">{trigger.error.message}</p>}
				<div className="acts">
					<button type="button" className="btn" onClick={onClose}>
						Cancel
					</button>
					<button type="submit" className="btn solid" disabled={!activeWf || trigger.isPending}>
						{trigger.isPending ? "Starting..." : activeWf ? `Run ${activeWf.name}` : "Run workflow"}
					</button>
				</div>
			</form>
		</Dialog>
	);
}
