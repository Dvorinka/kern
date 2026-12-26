import type { Project, ProjectSummary } from "../../lib/types";
import { ProjectTile } from "../fan/marks";

/** Every project: how main is doing, and a way to narrow the picture to it. */
export function ProjectHealth({
	projects,
	summaries,
	solo,
	onSolo,
}: {
	projects: Project[];
	summaries: Record<string, ProjectSummary>;
	solo: string | null;
	onSolo: (slug: string) => void;
}) {
	const rank = (p: Project) => {
		const s = summaries[p.slug];
		if (s?.main_run?.conclusion === "failure") return 0;
		return s?.active_runs ? 1 : 2;
	};
	const last = (p: Project) => summaries[p.slug]?.recent_runs[0]?.created_at ?? "";
	const ordered = [...projects].sort((a, b) => rank(a) - rank(b) || last(b).localeCompare(last(a)));
	return (
		<section className="health" aria-label="Project health">
			<ul>
				{ordered.map((p) => {
					const s = summaries[p.slug];
					const bad = s?.main_run?.conclusion === "failure";
					const finished = s ? s.success_runs + s.failed_runs : 0;
					return (
						<li key={p.id} className={solo === p.slug ? "on" : undefined}>
							<button
								type="button"
								className="health-name"
								aria-pressed={solo === p.slug}
								title={solo === p.slug ? "Show every project" : `Show only ${p.name}`}
								onClick={() => onSolo(p.slug)}
							>
								<ProjectTile
									slug={p.slug}
									size={30}
									iconPath={s?.icon_path}
									repoFullName={p.repo_full_name}
									defaultBranch={p.default_branch}
									localPath={p.local_path}
								/>
								<span>
									<b>{p.name}</b>
									<small className={bad ? "bad" : undefined}>
										{bad
											? "Failing on main"
											: s?.active_runs
												? `${s.active_runs} running`
												: finished > 0
													? `${Math.round((s!.success_runs / finished) * 100)}% passing`
													: "No runs yet"}
									</small>
								</span>
							</button>
						</li>
					);
				})}
			</ul>
		</section>
	);
}
