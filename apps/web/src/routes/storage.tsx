import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import { CachePanel } from "../components/storage/cache-panel";
import { DiskPanel } from "../components/storage/disk-panel";
import { FilesPanel, ReleasesPanel } from "../components/storage/files-panel";

const TABS = [
	{ id: "files", label: "Files from runs" },
	{ id: "cache", label: "Cache" },
	{ id: "releases", label: "Releases" },
	{ id: "disk", label: "Disk & cleanup" },
] as const;

type TabID = (typeof TABS)[number]["id"];
const isTab = (v: string): v is TabID => TABS.some((t) => t.id === v);

/**
 * StoragePage is the one place for everything a run leaves behind: artifacts,
 * cache, published releases, and the blob disk with bulk cleanup. The old
 * /artifacts and /cache routes redirect here.
 */
export function StoragePage() {
	const [params, setParams] = useSearchParams();
	const raw = params.get("tab") ?? "files";
	const tab: TabID = isTab(raw) ? raw : "files";
	const search = params.get("q") ?? "";
	const project = params.get("project") ?? "";
	const { data: projects } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const slugs = (projects?.projects ?? []).map((p) => p.slug);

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
					<h1>Storage</h1>
					<p>What runs leave behind: files, cache, releases, and the disk they sit on.</p>
				</div>
			</header>
			<div className="filters">
				<div className="chips" role="tablist" aria-label="Storage">
					{TABS.map((t) => (
						<button
							key={t.id}
							type="button"
							role="tab"
							className="chip"
							aria-selected={tab === t.id}
							aria-controls={`storage-${t.id}`}
							onClick={() => setParam("tab", t.id)}
						>
							{t.label}
						</button>
					))}
				</div>
				{tab === "files" && (
					<input
						className="fld up"
						type="search"
						placeholder="File, project or #run"
						aria-label="Search artifacts"
						value={search}
						onChange={(e) => setParam("q", e.target.value)}
					/>
				)}
				{slugs.length > 0 && (
					<select
						className="fld up"
						aria-label="Project"
						value={project}
						onChange={(e) => setParam("project", e.target.value)}
					>
						<option value="">Every project</option>
						{slugs.map((s) => (
							<option key={s} value={s}>
								{s}
							</option>
						))}
					</select>
				)}
			</div>
			<div id={`storage-${tab}`} role="tabpanel" aria-label={TABS.find((t) => t.id === tab)?.label}>
				{tab === "files" && <FilesPanel project={project} search={search} />}
				{tab === "cache" && <CachePanel project={project} />}
				{tab === "releases" && <ReleasesPanel project={project} />}
				{tab === "disk" && <DiskPanel project={project} />}
			</div>
		</div>
	);
}
