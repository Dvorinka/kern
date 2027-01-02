import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { client, unwrap } from "../../lib/client";
import { bytes } from "../../lib/format";
import type { CleanupResult } from "../../lib/types";
import { Dialog } from "../fan/dialog";
import { Weight } from "../fan/tree";
import { Button, EmptyState, KV, Spinner } from "../ui";

const AGES = [
	{ id: "1d", label: "Older than a day", seconds: 86_400 },
	{ id: "7d", label: "Older than a week", seconds: 7 * 86_400 },
	{ id: "30d", label: "Older than a month", seconds: 30 * 86_400 },
	{ id: "90d", label: "Older than 90 days", seconds: 90 * 86_400 },
] as const;

const numOf = (m: Record<string, unknown> | undefined, k: string) => {
	const v = m?.[k];
	return typeof v === "number" ? v : 0;
};
const strOf = (m: Record<string, unknown> | undefined, k: string) => {
	const v = m?.[k];
	return typeof v === "string" ? v : "";
};

// DiskPanel is the "Disk & cleanup" view of the Storage page: the blob-store
// gauge, a storage breakdown, and the bulk prune dialogs for artifacts and
// cache. Diagnostics are admin-only, so a member sees the prune controls with
// a short explanation instead of an error.
export function DiskPanel({ project }: { project: string }) {
	const { data, isLoading, error } = useQuery({
		queryKey: ["system-diagnostics"],
		queryFn: async () => unwrap(await client.GET("/system/diagnostics")),
	});

	if (isLoading) return <Spinner />;
	if (error) return <PruneOnly project={project} reason="Disk usage needs the admin role." />;

	const blob = data?.blob_store;
	const used = numOf(blob, "used_bytes");
	const total = numOf(blob, "total_bytes");
	const free = numOf(blob, "free_bytes");
	const minFree = numOf(blob, "min_free_percent");
	const backend = strOf(blob, "backend") || "unknown";
	if (used === 0 && total === 0) {
		return (
			<PruneOnly project={project} reason="The control plane has no blob usage to report yet." />
		);
	}
	const freePct = total > 0 ? Math.round((free / total) * 100) : 0;
	const storage = data?.storage;

	return (
		<>
			<section className="sec" aria-label="Blob store">
				<h2>Blob store</h2>
				{total > 0 ? (
					<p>
						{bytes(used)} used of {bytes(total)} on the {backend} driver - {freePct}% free.
						{minFree > 0 && ` Claims pause below ${minFree}% free.`}
					</p>
				) : (
					<p className="mute">The {backend} driver reports stored bytes but no size budget.</p>
				)}
				<Weight bytes={used} of={Math.max(total, used, 1)} label="Blob store used" />
			</section>

			<section className="sec" aria-label="Stored data">
				<h2>Stored data</h2>
				<dl className="defs">
					<KV
						k="Artifacts"
						v={`${storage?.artifact_count ?? 0} - ${bytes(numOf(storage, "artifact_bytes"))}`}
					/>
					<KV
						k="Cache"
						v={`${storage?.cache_count ?? 0} - ${bytes(numOf(storage, "cache_bytes"))}`}
					/>
					<KV
						k="Step logs"
						v={`${storage?.step_log_count ?? 0} - ${bytes(numOf(storage, "step_log_bytes"))}`}
					/>
					<KV k="Runs" v={`${storage?.run_count ?? 0}`} />
					<KV k="Jobs" v={`${storage?.job_count ?? 0}`} />
					<KV k="Database" v={bytes(data?.database_bytes ?? 0)} />
				</dl>
			</section>

			<section className="sec" aria-label="Cleanup">
				<h2>Bulk cleanup</h2>
				<p className="mute">
					Deleting frees blob storage. The server also ages artifacts out on its own retention
					sweep.
				</p>
				<div className="form-grid two">
					<PruneControl kind="artifacts" project={project} />
					<PruneControl kind="cache" project={project} />
				</div>
			</section>
		</>
	);
}

function PruneOnly({ project, reason }: { project: string; reason: string }) {
	return (
		<>
			<EmptyState title="No disk figures" hint={reason} />
			<div className="form-grid two">
				<PruneControl kind="artifacts" project={project} />
				<PruneControl kind="cache" project={project} />
			</div>
		</>
	);
}

function PruneControl({ kind, project }: { kind: "artifacts" | "cache"; project: string }) {
	const qc = useQueryClient();
	const [open, setOpen] = useState(false);
	const [age, setAge] = useState<(typeof AGES)[number]["id"]>("30d");
	const [preview, setPreview] = useState<CleanupResult | null>(null);
	const label = kind === "artifacts" ? "artifacts" : "cache entries";

	const prune = useMutation({
		mutationFn: async (dryRun: boolean) => {
			const body = {
				project: project || undefined,
				older_than_seconds: AGES.find((a) => a.id === age)?.seconds ?? 2_592_000,
				dry_run: dryRun,
			};
			return kind === "artifacts"
				? unwrap(await client.POST("/artifacts/prune", { body }))
				: unwrap(await client.POST("/cache/prune", { body }));
		},
		onSuccess: (res, dryRun) => {
			if (dryRun) {
				setPreview(res);
				return;
			}
			setPreview(null);
			setOpen(false);
			qc.invalidateQueries({ queryKey: ["artifacts"] });
			qc.invalidateQueries({ queryKey: ["cache"] });
			qc.invalidateQueries({ queryKey: ["system-diagnostics"] });
		},
	});

	const scope = project ? `project ${project}` : "every project";

	return (
		<>
			<Button
				variant="danger"
				aria-label={`Prune ${label}`}
				onClick={() => {
					setPreview(null);
					setOpen(true);
				}}
			>
				Prune {label}
			</Button>
			{open && (
				<Dialog title={`Prune ${label}`} onClose={() => setOpen(false)}>
					<p>
						Remove {label} in {scope} that nothing has used since the chosen age. Preview shows what
						would go before anything is deleted.
					</p>
					<select
						className="fld up"
						aria-label={`Age for pruning ${label}`}
						value={age}
						onChange={(e) => {
							setAge(e.target.value as (typeof AGES)[number]["id"]);
							setPreview(null);
						}}
					>
						{AGES.map((a) => (
							<option key={a.id} value={a.id}>
								{a.label}
							</option>
						))}
					</select>
					{prune.error && (
						<p className="form-err" role="alert">
							{prune.error.message}
						</p>
					)}
					{preview && (
						<p role="status">
							{preview.entries === 0
								? "Nothing matches; nothing would be deleted."
								: `${preview.entries} ${label} would go, freeing ${bytes(preview.bytes)}.`}
						</p>
					)}
					<div className="acts dialog-acts">
						<Button
							variant="danger"
							disabled={prune.isPending || !preview || preview.entries === 0}
							onClick={() => prune.mutate(false)}
						>
							{preview && preview.entries > 0 ? `Delete ${preview.entries}` : `Delete ${label}`}
						</Button>
						<Button disabled={prune.isPending} onClick={() => prune.mutate(true)}>
							{prune.isPending ? "Checking..." : "Preview"}
						</Button>
						<Button variant="ghost" onClick={() => setOpen(false)}>
							Cancel
						</Button>
					</div>
				</Dialog>
			)}
		</>
	);
}
