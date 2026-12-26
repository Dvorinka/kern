import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import { bytes, refName, relTime } from "../lib/format";
import type { CacheEntry } from "../lib/types";
import { ConfirmButton } from "../components/fan/dialog";
import { ProjectTile } from "../components/fan/marks";
import { Branch, Leaf, Tree, Weight } from "../components/fan/tree";
import { EmptyState, Spinner } from "../components/ui";

const DAY = 86_400_000;
/** The server removes entries nobody used for a week. */
const evictIn = (e: CacheEntry) => 7 * DAY - (Date.now() - Date.parse(e.last_used_at));

export function CachePage() {
	const qc = useQueryClient();
	const { data, isLoading, error } = useQuery({
		queryKey: ["cache"],
		// The totals cover everything stored; the list itself is a bounded window.
		queryFn: async () => unwrap(await client.GET("/cache")),
	});
	const { data: projects } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const remove = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/cache/{id}", { params: { path: { id } } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["cache"] }),
	});
	// The project holding the most comes first, its largest entry on top.
	const groups = useMemo(() => {
		const m = new Map<string, { size: number; items: CacheEntry[] }>();
		for (const e of data?.entries ?? []) {
			const g = m.get(e.project_id) ?? { size: 0, items: [] };
			g.size += e.size_bytes;
			g.items.push(e);
			m.set(e.project_id, g);
		}
		for (const g of m.values()) g.items.sort((a, b) => b.size_bytes - a.size_bytes);
		return [...m].sort((a, b) => b[1].size - a[1].size);
	}, [data]);

	if (isLoading) return <Spinner />;
	const entries = data?.entries ?? [];
	const largest = Math.max(...entries.map((e) => e.size_bytes), 1);
	const byID = new Map((projects?.projects ?? []).map((p) => [p.id, p]));
	const failed = error ?? remove.error;

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Cache</h1>
					{entries.length > 0 && (
						<p>
							{bytes(data?.stats.bytes ?? 0)} in {data?.stats.count ?? entries.length} entries. What
							no run uses for 7 days is removed.
						</p>
					)}
				</div>
			</header>
			{failed && (
				<p className="form-err" role="alert">
					{failed.message}
				</p>
			)}
			{entries.length === 0 ? (
				!error && (
					<EmptyState
						title="Nothing cached yet"
						hint="Use actions/cache with a key and a path, and the next run starts with the files of the last one."
					/>
				)
			) : (
				<Tree cols="minmax(0,1.4fr) minmax(0,.8fr) 230px 180px auto">
					{groups.map(([id, g]) => {
						const p = byID.get(id);
						return (
							<Branch
								key={id}
								node={<ProjectTile slug={p?.slug ?? id} size={40} />}
								title={p ? <Link to={`/projects/${p.slug}`}>{p.name}</Link> : id.slice(0, 8)}
								note={bytes(g.size)}
							>
								{g.items.map((e) => {
									const left = evictIn(e);
									return (
										<Leaf key={e.id} tone={left < DAY ? "approval" : undefined}>
											<code title={e.key}>{e.key}</code>
											<span title="Branch">{refName(e.scope)}</span>
											<Weight bytes={e.size_bytes} of={largest} label={`Cache size for ${e.key}`} />
											<span
												className={left < DAY ? "warn-text" : undefined}
												title={`Last used ${e.last_used_at}`}
											>
												{left < DAY
													? "Removed today unless used"
													: `Used ${relTime(e.last_used_at)}`}
											</span>
											<ConfirmButton
												ask="Evict this entry?"
												hint={
													<>
														<code>{e.key}</code> has to be built again by the next run that needs
														it.
													</>
												}
												action="Evict"
												aria-label={`Evict cache entry ${e.key}`}
												disabled={remove.isPending}
												onConfirm={() => remove.mutate(e.id)}
											>
												Evict
											</ConfirmButton>
										</Leaf>
									);
								})}
							</Branch>
						);
					})}
				</Tree>
			)}
		</div>
	);
}
