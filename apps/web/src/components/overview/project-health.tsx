import { Link } from "react-router-dom";
import { Play } from "lucide-react";
import { useAuth } from "../../lib/auth";
import { WRITE_ONLY_TITLE } from "../../lib/access";
import { fmtSecs, runElapsedSeconds, runFanState } from "../../lib/fan-adapter";
import { relTime } from "../../lib/format";
import type { Project, ProjectSummary } from "../../lib/types";
import { ProjectTile, STATE_WORD } from "../fan/marks";

/** Every project: how main is doing, its last runs, and a way to narrow the timeline to it. */
export function ProjectHealth({
	projects,
	summaries,
	solo,
	onSolo,
	onRun,
}: {
	projects: Project[];
	summaries: Record<string, ProjectSummary>;
	solo: string | null;
	onSolo: (slug: string) => void;
	onRun: (slug: string) => void;
}) {
	const { canWrite } = useAuth();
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
					const recent = (s?.recent_runs ?? []).slice(0, 14).reverse();
					const longest = Math.max(1, ...recent.map((r) => runElapsedSeconds(r)));
					return (
						<li key={p.id} className={solo === p.slug ? "on" : undefined}>
							<button
								type="button"
								className="health-name"
								aria-pressed={solo === p.slug}
								title={
									solo === p.slug ? "Show every project" : `Show only ${p.name} on the timeline`
								}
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
							<button
								type="button"
								className="icon-btn"
								aria-label={`Run a workflow in ${p.name}`}
								title={canWrite ? "Run a workflow" : WRITE_ONLY_TITLE}
								disabled={!canWrite}
								onClick={() => onRun(p.slug)}
							>
								<Play size={15} aria-hidden="true" />
							</button>
							<div className="health-bars" role="group" aria-label={`Recent runs of ${p.name}`}>
								{recent.map((r) => {
									const st = runFanState(r);
									const secs = runElapsedSeconds(r);
									return (
										<Link
											key={r.id}
											to={`/runs/${r.id}`}
											className={st}
											title={`${r.workflow_name} #${r.run_number}: ${STATE_WORD[st].toLowerCase()}, ${fmtSecs(secs)}, ${relTime(r.created_at)}`}
											aria-label={`${r.workflow_name} #${r.run_number}, ${STATE_WORD[st]}`}
										>
											<i style={{ height: `${Math.max(18, (secs / longest) * 100)}%` }} />
										</Link>
									);
								})}
							</div>
						</li>
					);
				})}
			</ul>
		</section>
	);
}
