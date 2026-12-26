import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import { bytes, relTime, shortSha } from "../lib/format";
import type { Artifact, ArtifactProvenance, Release } from "../lib/types";
import { ProjectTile } from "../components/fan/marks";
import { Branch, Leaf, Tree, Weight } from "../components/fan/tree";
import { EmptyState, KV, Spinner } from "../components/ui";

export function ArtifactsPage() {
	const [params, setParams] = useSearchParams();
	const releases = params.get("tab") === "releases";
	const search = params.get("q") ?? "";
	const [expanded, setExpanded] = useState<string | null>(null);
	const { data, isLoading, error } = useQuery({
		queryKey: ["artifacts"],
		// The totals cover everything stored; the list itself is a bounded window.
		queryFn: async () => unwrap(await client.GET("/artifacts")),
	});
	const { data: projects } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const nameOf = (slug: string) => projects?.projects.find((p) => p.slug === slug)?.name ?? slug;

	const artifacts = useMemo(() => data?.artifacts ?? [], [data]);
	const largest = Math.max(...artifacts.map((a) => a.size_bytes), 1);

	// Files hang off the run that made them, newest run first.
	const groups = useMemo(() => {
		const needle = search.trim().toLowerCase();
		const m = new Map<string, Artifact[]>();
		for (const a of artifacts) {
			if (!`${a.name} ${a.project_slug} #${a.run_number}`.toLowerCase().includes(needle)) continue;
			m.set(a.run_id, [...(m.get(a.run_id) ?? []), a]);
		}
		return [...m.values()];
	}, [artifacts, search]);

	const setParam = (k: string, v: string) =>
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				if (v) n.set(k, v);
				else n.delete(k);
				return n;
			},
			{ replace: true },
		);

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Artifacts</h1>
					{data && data.stats.count > 0 && (
						<p>
							{bytes(data.stats.bytes)} in {data.stats.count} files from {data.stats.runs} runs.
						</p>
					)}
				</div>
			</header>
			<div className="filters">
				<div className="chips" role="tablist" aria-label="Artifacts and releases">
					{(
						[
							["", "Files from runs"],
							["releases", "Releases"],
						] as const
					).map(([id, label]) => (
						<button
							key={id}
							type="button"
							role="tab"
							className="chip"
							aria-selected={releases === (id === "releases")}
							onClick={() => setParam("tab", id)}
						>
							{label}
						</button>
					))}
				</div>
				{!releases && artifacts.length > 0 && (
					<input
						className="fld up"
						type="search"
						placeholder="File, project or #run"
						aria-label="Search artifacts"
						value={search}
						onChange={(e) => setParam("q", e.target.value)}
					/>
				)}
			</div>
			<div role="tabpanel" aria-label={releases ? "Releases" : "Files from runs"}>
				{releases ? (
					<ReleasesPanel nameOf={nameOf} />
				) : isLoading ? (
					<Spinner />
				) : error ? (
					<p className="form-err" role="alert">
						{error.message}
					</p>
				) : groups.length === 0 ? (
					<EmptyState
						title={search ? "No file matches" : "No files yet"}
						hint={
							search
								? undefined
								: "Builds and reports that a run saves with actions/upload-artifact wait here for download."
						}
					/>
				) : (
					<Tree cols="minmax(0,1fr) 230px 150px auto">
						{groups.map((items) => {
							const first = items[0]!;
							return (
								<Branch
									key={first.run_id}
									node={<ProjectTile slug={first.project_slug} size={40} />}
									title={
										<Link to={`/runs/${first.run_id}`}>
											{nameOf(first.project_slug)} run #{first.run_number}
										</Link>
									}
									note={relTime(first.created_at)}
								>
									{items.map((a) => {
										const open = expanded === a.id;
										return (
											<Leaf
												key={a.id}
												more={open && <ProvenancePanel artifact={a} id={`provenance-${a.id}`} />}
											>
												<b title={a.name}>{a.name}</b>
												<Weight bytes={a.size_bytes} of={largest} />
												<span title={a.expires_at ?? undefined}>
													{a.expires_at
														? `Deleted ${relTime(a.expires_at).replace(/^(.*) from now$/, "in $1")}`
														: "Kept"}
												</span>
												<div className="acts">
													<button
														type="button"
														className="btn"
														aria-expanded={open}
														aria-controls={`provenance-${a.id}`}
														aria-label={`Provenance for ${a.name}`}
														onClick={() => setExpanded(open ? null : a.id)}
													>
														Provenance
													</button>
													<a
														className="btn"
														href={`/api/v1/artifacts/${a.id}/download`}
														download
														aria-label={`Download ${a.name}.tar.gz`}
													>
														Download
													</a>
												</div>
											</Leaf>
										);
									})}
								</Branch>
							);
						})}
					</Tree>
				)}
			</div>
		</div>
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
		<section id={id} aria-label={`Provenance for ${artifact.name}`}>
			{isLoading ? (
				<Spinner />
			) : error ? (
				<p className="form-err" role="alert">
					Could not load provenance: {error.message}
				</p>
			) : (
				data && <ProvenanceDetail doc={data} />
			)}
			<div className="acts">
				<a
					className="btn"
					href={`/api/v1/artifacts/${artifact.id}/provenance`}
					download={`${artifact.name}.provenance.json`}
				>
					Download JSON
				</a>
			</div>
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
			<p className="mute">
				{doc.signed
					? `Signed attestation (${doc.attestation}).`
					: `Metadata attestation (${doc.attestation}). It is not signed with Sigstore or cosign.`}
			</p>
			<dl className="defs">
				<KV k="File" v={subject?.name ?? "Not recorded"} />
				<KV k="Built by" v={`${builder.id} (${builder.version || "version unknown"})`} mono />
				<KV k="Machine" v={builder.name || builder.runner_id || "Not recorded"} />
				<KV k="Source" v={`${ext.repo || "unknown"} @ ${ext.ref || "unknown"}`} mono />
				<KV k="Commit" v={ext.sha || "Not recorded"} mono />
				<KV
					k="Workflow"
					v={`${ext.workflow_name || "unnamed"} (${ext.workflow_path || "no path"})`}
					mono
				/>
				<KV k="Run" v={`${ext.run_id || meta.invocationId} #${ext.run_number}`} mono />
				<KV k="Started by" v={`${ext.actor || "unknown"} (${ext.event || "no event"})`} />
				<KV k="Run created" v={relTime(meta.run_created_at)} />
				<KV k="File created" v={relTime(meta.artifact_created_at)} />
				<KV k="SHA-256" v={subject?.digest.sha256 ?? "Not recorded"} mono />
			</dl>
			<details className="raw">
				<summary>Show the full attestation</summary>
				<pre tabIndex={0}>{JSON.stringify(doc, null, 2)}</pre>
			</details>
		</>
	);
}

function ReleasesPanel({ nameOf }: { nameOf: (slug: string) => string }) {
	const { data, isLoading, error } = useQuery({
		queryKey: ["releases"],
		queryFn: async () => unwrap(await client.GET("/releases")),
	});
	if (isLoading) return <Spinner />;
	if (error)
		return (
			<p className="form-err" role="alert">
				Could not load releases: {error.message}
			</p>
		);
	const byProject = new Map<string, Release[]>();
	for (const r of data?.releases ?? [])
		byProject.set(r.project_slug, [...(byProject.get(r.project_slug) ?? []), r]);
	if (byProject.size === 0)
		return (
			<EmptyState
				title="No releases yet"
				hint="A release published on GitHub shows up here with the run that built it."
			/>
		);
	return (
		<Tree cols="minmax(110px,190px) minmax(0,1fr) 110px 110px 110px">
			{[...byProject].map(([slug, list]) => (
				<Branch
					key={slug}
					node={<ProjectTile slug={slug} size={40} />}
					title={<Link to={`/projects/${slug}`}>{nameOf(slug)}</Link>}
				>
					{list.map((r) => (
						<ReleaseRow key={r.id} release={r} />
					))}
				</Branch>
			))}
		</Tree>
	);
}

function ReleaseRow({ release: r }: { release: Release }) {
	const status = r.draft ? "draft" : r.prerelease ? "prerelease" : "published";
	const when = r.published_at ?? r.created_at;
	return (
		<Leaf>
			<b title={r.sha ? shortSha(r.sha) : undefined}>{r.tag}</b>
			<span title={r.notes || undefined}>{r.name}</span>
			<span>{status}</span>
			{r.run_id && r.run_number > 0 ? (
				<Link to={`/runs/${r.run_id}`}>run #{r.run_number}</Link>
			) : (
				<span />
			)}
			<span title={when}>{relTime(when)}</span>
		</Leaf>
	);
}
