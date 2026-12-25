import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Download, Package, ShieldCheck, Tag } from "lucide-react";
import { Link } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import type { Artifact, ArtifactProvenance, Release } from "../lib/types";
import { EmptyState, Figures, KV, PageHeader, Spinner } from "../components/ui";
import { bytes, relTime, shortSha } from "../lib/format";
import { GroupHead } from "../components/runs/group-head";

type Tab = "artifacts" | "releases";

export function ArtifactsPage() {
	const [tab, setTab] = useState<Tab>("artifacts");
	const [expanded, setExpanded] = useState<string | null>(null);
	const { data, isLoading } = useQuery({
		queryKey: ["artifacts"],
		// stats cover the whole store — the list itself is a bounded window
		queryFn: async () => unwrap(await client.GET("/artifacts")),
	});

	const artifacts = useMemo(() => data?.artifacts ?? [], [data]);
	const largest = Math.max(...artifacts.map((a) => a.size_bytes), 1);

	// artifacts belong to runs — shelf them that way, newest run first
	const groups = useMemo(() => {
		const m = new Map<
			string,
			{ runId: string; runNumber: number; project: string; items: Artifact[] }
		>();
		for (const a of artifacts) {
			const g =
				m.get(a.run_id) ??
				m
					.set(a.run_id, {
						runId: a.run_id,
						runNumber: a.run_number,
						project: a.project_slug,
						items: [],
					})
					.get(a.run_id)!;
			g.items.push(a);
		}
		return [...m.values()];
	}, [artifacts]);

	return (
		<>
			<PageHeader
				title="Artifacts"
				sub="Files uploaded by actions/upload-artifact, stored as compressed archives"
				actions={
					<div role="tablist" aria-label="Artifacts and releases" className="seg">
						<button
							type="button"
							role="tab"
							aria-selected={tab === "artifacts"}
							onClick={() => setTab("artifacts")}
						>
							Artifacts
						</button>
						<button
							type="button"
							role="tab"
							aria-selected={tab === "releases"}
							onClick={() => setTab("releases")}
						>
							Releases
						</button>
					</div>
				}
			/>
			<div role="tabpanel" aria-label={tab === "artifacts" ? "Artifacts" : "Releases"}>
				{tab === "releases" ? (
					<ReleasesPanel />
				) : isLoading ? (
					<Spinner />
				) : artifacts.length === 0 ? (
					<div className="panel">
						<EmptyState
							icon={<Package size={19} />}
							title="No artifacts"
							hint="Artifacts appear here when a run uploads files with actions/upload-artifact."
						/>
					</div>
				) : (
					<>
						<Figures
							items={[
								{ label: "Artifacts", value: data?.stats.count ?? artifacts.length },
								{ label: "Runs with artifacts", value: data?.stats.runs ?? groups.length },
								{ label: "Stored", value: bytes(data?.stats.bytes ?? 0) },
								{ label: "Largest", value: bytes(data?.stats.largest ?? largest) },
							]}
						/>
						<div className="panel">
							{groups.map((g) => (
								<div key={g.runId}>
									<GroupHead
										slug={g.project}
										label={
											<Link to={`/runs/${g.runId}`} className="lnk">
												run #{g.runNumber}
											</Link>
										}
									>
										{bytes(g.items.reduce((n, a) => n + a.size_bytes, 0))}
									</GroupHead>
									{g.items.map((a) => {
										const open = expanded === a.id;
										return (
											<div key={a.id}>
												<div className="vrow">
													<span className="font-mono min-w-0 flex-1 truncate text-[13px]">
														{a.name}
													</span>
													<div className="hidden w-28 sm:block">
														<div className="meter">
															<i
																style={{
																	width: `${Math.max(2, (a.size_bytes / largest) * 100)}%`,
																}}
															/>
														</div>
													</div>
													<span className="w-16 shrink-0 text-right font-mono max-sm:mr-auto max-sm:text-left text-xs text-[var(--dim)]">
														{bytes(a.size_bytes)}
													</span>
													<span
														className="w-28 shrink-0 text-right text-xs text-[var(--faint)]"
														title={a.expires_at ? `Expires ${a.expires_at}` : "No expiry"}
													>
														{a.expires_at
															? `expires ${relTime(a.expires_at).replace(" from now", "")}`
															: "kept"}
													</span>
													<button
														type="button"
														className="ract shrink-0 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--live)]"
														aria-expanded={open}
														aria-controls={`provenance-${a.id}`}
														title={`Inspect provenance for ${a.name}`}
														onClick={() => setExpanded(open ? null : a.id)}
													>
														<ShieldCheck size={13} aria-hidden="true" />
														<span className="sr-only">Provenance for {a.name}</span>
													</button>
													<a
														href={`/api/v1/artifacts/${a.id}/download`}
														download
														className="ract grid shrink-0 place-items-center"
														title={`Download ${a.name}.tar.gz`}
													>
														<Download size={13} aria-hidden="true" />
														<span className="sr-only">Download {a.name}.tar.gz</span>
													</a>
												</div>
												{open && <ProvenancePanel artifact={a} id={`provenance-${a.id}`} />}
											</div>
										);
									})}
								</div>
							))}
						</div>
					</>
				)}
			</div>
		</>
	);
}

function ProvenancePanel({ artifact, id }: { artifact: Artifact; id: string }) {
	const { data, isLoading, error } = useQuery({
		queryKey: ["artifact-provenance", artifact.id],
		queryFn: async () =>
			unwrap(
				await client.GET("/artifacts/{id}/provenance", {
					params: { path: { id: artifact.id } },
				}),
			),
	});
	return (
		<section
			id={id}
			aria-label={`Provenance for ${artifact.name}`}
			className="mx-4 mb-3 rounded-2xl border border-[var(--line)] bg-[var(--well)] p-4 sm:mx-5"
		>
			<div className="flex flex-wrap items-center justify-between gap-2">
				<div className="flex items-center gap-2 text-xs font-semibold text-[var(--ink)]">
					<ShieldCheck size={14} aria-hidden="true" />
					Provenance attestation
				</div>
				<a
					href={`/api/v1/artifacts/${artifact.id}/provenance`}
					download={`${artifact.name}.provenance.json`}
					className="lnk inline-flex items-center gap-1 text-xs"
				>
					<Download size={12} aria-hidden="true" />
					Download JSON
				</a>
			</div>
			{isLoading ? (
				<p className="mt-2 text-xs text-[var(--dim)]" role="status">
					Loading provenance...
				</p>
			) : error ? (
				<p className="mt-2 text-xs text-[var(--err)]" role="alert">
					Could not load provenance: {error.message}
				</p>
			) : data ? (
				<ProvenanceDetail doc={data} />
			) : null}
		</section>
	);
}

function ProvenanceDetail({ doc }: { doc: ArtifactProvenance }) {
	const subject = doc.subject[0];
	const ext = doc.predicate.buildDefinition.externalParameters;
	const builder = doc.predicate.runDetails.builder;
	const meta = doc.predicate.runDetails.metadata;
	return (
		<>
			<p className="mt-2 text-xs text-[var(--dim)]">
				{doc.signed
					? `Signed attestation (${doc.attestation}).`
					: `Metadata attestation (${doc.attestation}). It is not signed with Sigstore or cosign.`}
			</p>
			<div className="mt-2 grid grid-cols-1 gap-x-6 sm:grid-cols-2">
				<KV k="subject" v={subject?.name ?? "-"} />
				<KV k="SHA-256" v={subject?.digest.sha256 ?? "-"} mono />
				<KV k="builder" v={`${builder.id} (${builder.version || "version unknown"})`} mono />
				<KV k="runner" v={builder.name || builder.runner_id || "not recorded"} />
				<KV k="repo / ref" v={`${ext.repo || "-"} @ ${ext.ref || "-"}`} mono />
				<KV k="commit" v={ext.sha || "-"} mono />
				<KV k="workflow" v={`${ext.workflow_name || "-"} (${ext.workflow_path || "-"})`} mono />
				<KV k="run" v={`${ext.run_id || meta.invocationId} #${ext.run_number}`} mono />
				<KV k="actor / event" v={`${ext.actor || "-"} (${ext.event || "-"})`} />
				<KV
					k="timestamps"
					v={`run ${relTime(meta.run_created_at)}, artifact ${relTime(meta.artifact_created_at)}`}
				/>
			</div>
			<details className="mt-3">
				<summary className="cursor-pointer text-xs font-semibold text-[var(--dim)]">
					Raw attestation JSON
				</summary>
				<pre
					tabIndex={0}
					className="mt-2 max-h-64 overflow-auto rounded-xl border border-[var(--line)] bg-[var(--paper)] p-3 font-mono text-xs leading-relaxed text-[var(--ink)]"
				>
					{JSON.stringify(doc, null, 2)}
				</pre>
			</details>
		</>
	);
}

function ReleasesPanel() {
	const { data, isLoading, error } = useQuery({
		queryKey: ["releases"],
		queryFn: async () => unwrap(await client.GET("/releases")),
	});
	const releases = data?.releases ?? [];
	if (isLoading) return <Spinner />;
	if (error) {
		return (
			<div className="panel p-4 text-xs text-[var(--err)]" role="alert">
				Could not load releases: {error.message}
			</div>
		);
	}
	if (releases.length === 0) {
		return (
			<div className="panel">
				<EmptyState
					icon={<Tag size={19} />}
					title="No releases recorded"
					hint="Releases appear when GitHub sends release webhooks for a bound project."
				/>
			</div>
		);
	}
	return (
		<div className="panel">
			<div className="vgh">
				<span>Releases</span>
				<span>{releases.length} recorded</span>
			</div>
			{releases.map((r) => (
				<ReleaseRow key={r.id} release={r} />
			))}
		</div>
	);
}

function ReleaseRow({ release }: { release: Release }) {
	const status = release.draft ? "draft" : release.prerelease ? "prerelease" : "published";
	const when = release.published_at ?? release.created_at;
	return (
		<div className="vrow !h-auto min-h-[46px] flex-wrap gap-y-1 py-2">
			<div className="flex min-w-0 flex-1 basis-48 items-center gap-2">
				<span className="shrink-0 font-mono text-[13px] font-semibold">{release.tag}</span>
				<span className="chip2 shrink-0">{status}</span>
				{release.name && (
					<span
						className="min-w-0 truncate text-xs text-[var(--dim)]"
						title={release.notes || release.name}
					>
						{release.name}
					</span>
				)}
			</div>
			<div className="flex shrink-0 items-center gap-3">
				<Link to={`/projects/${release.project_slug}`} className="lnk text-xs">
					{release.project_slug}
				</Link>
				<span className="hidden font-mono text-xs text-[var(--dim)] md:inline" title={release.sha}>
					{release.sha ? shortSha(release.sha) : "-"}
				</span>
				{release.run_id && release.run_number > 0 ? (
					<Link to={`/runs/${release.run_id}`} className="lnk text-xs">
						run #{release.run_number}
					</Link>
				) : (
					<span className="hidden text-xs text-[var(--faint)] sm:inline">no run</span>
				)}
				<span className="w-20 shrink-0 text-right text-xs text-[var(--faint)]" title={when}>
					{relTime(when)}
				</span>
			</div>
		</div>
	);
}
