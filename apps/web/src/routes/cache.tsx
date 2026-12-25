import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { Trash2 } from "lucide-react";
import { client, unwrap } from "../lib/client";
import type { CacheEntry } from "../lib/types";
import { Button, Figures, PageHeader, Spinner } from "../components/ui";
import { bytes, relTime } from "../lib/format";

export function CachePage() {
	const qc = useQueryClient();
	const { data, isLoading } = useQuery({
		queryKey: ["cache"],
		// stats cover the whole store — the entry list is a bounded window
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

	if (isLoading) return <Spinner />;
	const entries = data?.entries ?? [];
	const stats = data?.stats;
	const totalBytes = stats?.bytes ?? entries.reduce((n, e) => n + e.size_bytes, 0);
	const entryCount = stats?.count ?? entries.length;
	const largest = Math.max(...entries.map((e) => e.size_bytes), 1);
	const slugOf = new Map((projects?.projects ?? []).map((p) => [p.id, p.slug]));
	// Entries unused for 7 days are evicted.
	const EVICT = 7 * 86_400_000;
	const evictIn = (e: CacheEntry) => Math.max(0, EVICT - (Date.now() - Date.parse(e.last_used_at)));
	const nextEviction = Math.min(...entries.map(evictIn));

	return (
		<>
			<PageHeader title="Cache" sub="Entries nobody uses for 7 days are removed." />
			{entries.length > 0 && (
				<Figures
					items={[
						{ label: "Entries", value: entryCount },
						{ label: "Stored", value: bytes(totalBytes) },
						{ label: "Largest", value: bytes(stats?.largest ?? largest) },
						{
							label: "Next removal",
							value:
								nextEviction < 86_400_000 ? "Today" : `${Math.ceil(nextEviction / 86_400_000)}d`,
							hint: "When the entry unused for the longest will be removed.",
						},
					]}
				/>
			)}
			<div className="panel">
				{entries.length === 0 ? (
					<div className="emptynote">
						No cache entries. Entries appear when a run uses actions/cache with a key and path.
					</div>
				) : (
					entries.map((e) => (
						<div
							key={e.id}
							className="flex items-center gap-3 border-b border-[var(--line)] px-5 py-2.5 last:border-0 max-sm:flex-wrap max-sm:justify-between max-sm:px-3.5"
						>
							<div className="min-w-0 flex-1 max-sm:flex-[1_0_100%]">
								<div className="truncate font-mono text-xs text-[var(--ink)]">{e.key}</div>
								<div className="mt-0.5 truncate font-mono text-xs text-[var(--faint)]">
									{slugOf.get(e.project_id) ? (
										<Link to={`/projects/${slugOf.get(e.project_id)}`} className="lnk">
											{slugOf.get(e.project_id)}
										</Link>
									) : (
										e.project_id.slice(0, 8)
									)}
									<span className="ml-3">{e.scope.replace("refs/heads/", "")}</span>
								</div>
							</div>
							<div className="hidden w-32 sm:block">
								<div
									className="meter"
									role="meter"
									aria-label={`Cache size for ${e.key}`}
									aria-valuenow={Math.round((e.size_bytes / largest) * 100)}
									aria-valuemin={0}
									aria-valuemax={100}
								>
									<i style={{ width: `${Math.max(2, (e.size_bytes / largest) * 100)}%` }} />
								</div>
							</div>
							<span className="w-20 shrink-0 text-right font-mono max-sm:w-auto text-xs text-[var(--dim)]">
								{bytes(e.size_bytes)}
							</span>
							<span
								className="w-24 shrink-0 text-right text-xs max-sm:w-auto text-[var(--faint)]"
								title={`Last used ${e.last_used_at} - evicts after 7 unused days`}
							>
								{relTime(e.last_used_at)}
								<small
									className="block"
									style={{ color: evictIn(e) < 86_400_000 ? "var(--err)" : undefined }}
								>
									{evictIn(e) < 86_400_000
										? "removed today"
										: `removed in ${Math.floor(evictIn(e) / 86_400_000)}d`}
								</small>
							</span>
							<Button
								size="sm"
								variant="ghost"
								title="Evict entry"
								aria-label={`Evict cache entry ${e.key}`}
								disabled={remove.isPending}
								onClick={() => {
									if (confirm(`Evict cache ${e.key}?`)) remove.mutate(e.id);
								}}
							>
								<Trash2 size={13} />
							</Button>
						</div>
					))
				)}
			</div>
		</>
	);
}
