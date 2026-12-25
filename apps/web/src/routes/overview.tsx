import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Link, useNavigate, useOutletContext } from "react-router-dom";
import { Play } from "lucide-react";
import { client, unwrap } from "../lib/client";
import { runFanState, waitingReason } from "../lib/fan-adapter";
import { refName, relTime } from "../lib/format";
import type { DayCount, Job, Notification, Run, Runner, UsageResponse } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../components/fingerprint";
import { RunHistory, type HistoryRow } from "../components/runs/run-history";
import { Figures, Spinner } from "../components/ui";

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

interface AttentionItem {
	id: string;
	tone: "fail" | "hold" | "off";
	title: string;
	why: string;
	to: string;
	action?: { label: string; run: () => void };
}

export function OverviewPage() {
	const nav = useNavigate();
	const qc = useQueryClient();
	const { openRun, pollMs } = useOutletContext<ShellContext>();

	const { data, isLoading } = useQuery({
		queryKey: ["overview"],
		queryFn: async () => unwrap(await client.GET("/overview")),
		refetchInterval: pollMs(5000),
	});
	const { data: runsData } = useQuery({
		queryKey: ["runs", "overview"],
		queryFn: async () => unwrap(await client.GET("/runs", { params: { query: { limit: 100 } } })),
		refetchInterval: pollMs(5000),
	});
	const { data: projectData } = useQuery({
		queryKey: ["projects", "summary"],
		queryFn: async () =>
			unwrap(await client.GET("/projects", { params: { query: { summary: "1" } } })),
		refetchInterval: pollMs(15000),
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(5000),
	});
	const { data: queueData } = useQuery({
		queryKey: ["queue"],
		queryFn: async () =>
			unwrap(await client.GET("/jobs", { params: { query: { status: "queued" } } })),
		refetchInterval: pollMs(4000),
	});
	const { data: notifData } = useQuery({
		queryKey: ["notifications"],
		queryFn: async () => unwrap(await client.GET("/notifications")),
		refetchInterval: pollMs(15000),
	});
	const { data: dayCounts } = useQuery({
		queryKey: ["day-counts", 14],
		queryFn: async () =>
			unwrap(await client.GET("/runs/day-counts", { params: { query: { days: 14 } } })),
		refetchInterval: pollMs(30000),
	});
	const { data: usageData } = useQuery({
		queryKey: ["usage", 14],
		queryFn: async () => unwrap(await client.GET("/usage", { params: { query: { days: 14 } } })),
		refetchInterval: pollMs(60000),
	});

	const approveRun = useMutation({
		mutationFn: async (runId: string) =>
			unwrap(await client.POST("/runs/{id}/approve", { params: { path: { id: runId } } })),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runs"] });
			qc.invalidateQueries({ queryKey: ["overview"] });
			qc.invalidateQueries({ queryKey: ["notifications"] });
		},
	});
	const approveFix = useMutation({
		mutationFn: async (n: Notification) =>
			unwrap(
				await client.POST("/jobs/{id}/remediate", {
					params: { path: { id: n.job_id ?? "" } },
					body: { step: n.step ?? 0 },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["notifications"] });
			qc.invalidateQueries({ queryKey: ["runs"] });
		},
	});

	const runs = useMemo(() => runsData?.runs ?? [], [runsData]);
	// The feed alone starves quiet projects, so each row also takes the ten
	// recent runs its summary carries.
	const rows = useMemo<HistoryRow[]>(() => {
		const at = (r: Run) => Date.parse(r.created_at);
		return (projectData?.projects ?? [])
			.map((project) => {
				const byId = new Map(
					(projectData?.summaries?.[project.slug]?.recent_runs ?? []).map((r) => [r.id, r]),
				);
				for (const r of runs) if (r.project_id === project.id) byId.set(r.id, r);
				const summary = projectData?.summaries?.[project.slug];
				return {
					project,
					icon: summary?.icon_path,
					failing: summary?.main_run?.conclusion === "failure",
					runs: [...byId.values()].sort((a, b) => at(b) - at(a)).slice(0, 14),
				};
			})
			.filter((r) => r.runs.length > 0)
			.sort((a, b) => at(b.runs[0]!) - at(a.runs[0]!));
	}, [projectData, runs]);
	// GET /runs/jobs takes at most 200 ids.
	const detailSlice = useMemo(() => rows.flatMap((r) => r.runs).slice(0, 200), [rows]);
	const details = useRunDetails(detailSlice);
	const jobsByRun = useMemo(() => {
		const m = new Map<string, Job[]>();
		detailSlice.forEach((r, i) => {
			const jobs = details[i]?.data?.jobs;
			if (jobs) m.set(r.id, jobs);
		});
		return m;
	}, [detailSlice, details]);

	const runners = useMemo(() => runnersData?.runners ?? [], [runnersData]);
	const queued = useMemo(() => queueData?.jobs ?? [], [queueData]);

	const attention = useMemo<AttentionItem[]>(() => {
		const out: AttentionItem[] = [];
		const seenRun = new Set<string>();
		for (const r of runs) {
			if (r.status === "awaiting_approval") {
				seenRun.add(r.id);
				out.push({
					id: `appr-${r.id}`,
					tone: "hold",
					title: `${r.project_slug} awaits approval`,
					why: `${r.workflow_name} #${r.run_number} on ${refName(r.ref)}, ${relTime(r.created_at)}.`,
					to: `/runs/${r.id}`,
					action: { label: "Approve", run: () => approveRun.mutate(r.id) },
				});
			}
		}
		for (const n of notifData?.notifications ?? []) {
			if (n.kind === "remediation" && n.job_id) {
				out.push({
					id: n.id,
					tone: "hold",
					title: n.title,
					why: `${n.sub || "Suggested fix ready"}, ${relTime(n.created_at)}`,
					to: n.href,
					action: { label: "Approve fix", run: () => approveFix.mutate(n) },
				});
			} else if (n.kind === "webhook_failed") {
				out.push({
					id: n.id,
					tone: "fail",
					title: n.title,
					why: `${n.sub || "Inbound delivery failed"}, ${relTime(n.created_at)}`,
					to: "/deliveries",
				});
			}
		}
		// Surface broken main/default-branch workflows until a newer run passes.
		const seenWf = new Set<string>();
		for (const r of runs) {
			const branch = refName(r.ref);
			if (branch !== "main" && branch !== "master") continue;
			const key = `${r.project_slug}/${r.workflow_name}`;
			if (seenWf.has(key)) continue;
			const st = runFanState(r, jobsByRun.get(r.id));
			if (st === "live" || st === "queued" || st === "cancelled") continue;
			seenWf.add(key);
			if (st === "failed" && !seenRun.has(r.id)) {
				out.push({
					id: `fail-${r.id}`,
					tone: "fail",
					title: `${r.project_slug} ${branch} is broken`,
					why: `${r.workflow_name} #${r.run_number} failed, ${relTime(r.completed_at ?? r.created_at)}.`,
					to: `/runs/${r.id}`,
				});
			}
		}
		for (const r of runners) {
			if (r.status === "offline") {
				out.push({
					id: `off-${r.id}`,
					tone: "off",
					title: `${r.name} is offline`,
					why: `Last seen ${relTime(r.last_heartbeat_at)}. ${r.os} ${r.arch}.`,
					to: `/runners?runner=${r.id}`,
				});
			} else if (r.claims_paused) {
				out.push({
					id: `gate-${r.id}`,
					tone: "hold",
					title: `${r.name} paused claims`,
					why: `Gate active: ${r.claims_paused}.`,
					to: `/runners?runner=${r.id}`,
				});
			}
		}
		if ((data?.webhooks?.failed_24h ?? 0) > 0 && !out.some((x) => x.to === "/deliveries")) {
			out.push({
				id: "wh-fail",
				tone: "fail",
				title: `${plural(data!.webhooks!.failed_24h, "webhook")} failed in 24h`,
				why: data?.webhooks?.last_error || "Check inbound deliveries.",
				to: "/deliveries",
			});
		}
		return out.slice(0, 8);
	}, [runs, notifData, runners, data, jobsByRun, approveRun, approveFix]);

	if (isLoading && !data) return <Spinner />;

	const running =
		data?.overview.jobs_running ?? runners.reduce((n, r) => n + (r.active_jobs ?? 0), 0);
	const free = runners.reduce(
		(n, r) =>
			n +
			(r.status === "online" && !r.draining
				? Math.max(0, (r.concurrency ?? 1) - (r.active_jobs ?? 0))
				: 0),
		0,
	);

	const failing = rows.filter((r) => r.failing).length;
	const slots = runners.reduce((n, r) => n + (r.status === "online" ? (r.concurrency ?? 1) : 0), 0);

	return (
		<>
			<header className="fan-head overview-head">
				<div>
					<h1>Overview</h1>
				</div>
				<div className="acts">
					<button type="button" className="btn solid" onClick={() => openRun()}>
						<Play size={15} aria-hidden="true" /> Run a workflow
					</button>
				</div>
			</header>

			{rows.length > 0 && (
				<Figures
					items={[
						{
							label: "Failing on main",
							value: `${failing} of ${plural(rows.length, "project")}`,
							bad: failing > 0,
							href: "/projects",
						},
						{ label: "Jobs running", value: running, href: "/runs?tab=running" },
						{
							label: "Jobs waiting",
							value: queued.length,
							hint: queued.length > 0 ? waitingReason(queued, runners) : undefined,
							href: "/runs",
						},
						{ label: "Free slots", value: `${free} of ${slots}`, href: "/runners" },
					]}
				/>
			)}

			{rows.length > 0 ? (
				<RunHistory rows={rows} jobsByRun={jobsByRun} />
			) : (
				<section className="sheet empty-sheet">
					<h2>Your runs will appear here</h2>
					<p>Add a project, then push a commit or run one of its workflows.</p>
					<Link to="/projects" className="btn">
						Add a project
					</Link>
				</section>
			)}

			<div className="overview-split">
				{attention.length > 0 && (
					<section className="sheet attention-sheet">
						<div className="sheethead">
							<h2>Needs attention</h2>
						</div>
						{attention.map((n) => (
							<div className={`need ${n.tone}`} key={n.id}>
								<i aria-hidden="true" />
								<div>
									<Link to={n.to}>{n.title}</Link>
									<small>{n.why}</small>
								</div>
								{n.action && (
									<button type="button" className="btn" onClick={n.action.run}>
										{n.action.label}
									</button>
								)}
							</div>
						))}
					</section>
				)}
				<Bench runners={runners} />
				<FortnightChart
					dayCounts={dayCounts?.days ?? []}
					usageDays={usageData?.usage.days ?? []}
					onPickDay={(dayKey) => nav(`/runs?day=${encodeURIComponent(`${dayKey}T00:00:00Z`)}`)}
				/>
			</div>
		</>
	);
}

/** Every runner with a cell per slot; a busy one opens the job in it. */
function Bench({ runners }: { runners: Runner[] }) {
	if (runners.length === 0) return null;
	return (
		<section className="sheet bench">
			<div className="sheethead">
				<h2>Runners</h2>
				<Link to="/runners">Open fleet</Link>
			</div>
			<ul>
				{runners.map((r) => {
					const jobs = r.active_job_list ?? [];
					const slots = Math.max(1, r.concurrency || 1, jobs.length);
					const off = r.status === "offline";
					return (
						<li key={r.id} className={off ? "off" : undefined}>
							<Link to={`/runners?runner=${r.id}`}>
								<b>{r.name}</b>
								<small>{off ? "Offline" : r.draining ? "Draining" : `${r.os} ${r.arch}`}</small>
							</Link>
							<div className="bench-slots">
								{Array.from({ length: slots }, (_, i) => {
									const j = jobs[i];
									if (!j) return <span key={i} aria-hidden="true" />;
									const label = `${j.name}, ${j.project_slug}`;
									return (
										<Link
											key={j.id}
											to={`/runs/${j.run_id}?job=${encodeURIComponent(j.key)}`}
											aria-label={label}
											title={label}
										/>
									);
								})}
							</div>
							<small className="bench-load">
								{off ? "None available" : `${jobs.length} of ${slots} busy`}
							</small>
						</li>
					);
				})}
			</ul>
		</section>
	);
}

type ChartMeasure = "runs" | "minutes" | "failed";

function FortnightChart({
	dayCounts,
	usageDays,
	onPickDay,
}: {
	dayCounts: DayCount[];
	usageDays: UsageResponse["usage"]["days"];
	onPickDay: (dayKey: string) => void;
}) {
	const [measure, setMeasure] = useState<ChartMeasure>("runs");
	const [hover, setHover] = useState<number | null>(null);
	const [selected, setSelected] = useState<number | null>(null);

	const points = useMemo(() => {
		const map = new Map<
			string,
			{
				day: string;
				total: number;
				failed: number;
				minutes: number;
			}
		>();
		for (let i = 13; i >= 0; i--) {
			const d = new Date(Date.now() - i * 86_400_000).toISOString().slice(0, 10);
			map.set(d, { day: d, total: 0, failed: 0, minutes: 0 });
		}
		for (const c of dayCounts) {
			const slot = map.get(c.day);
			if (slot) {
				slot.total += c.total;
				slot.failed += c.failed;
			}
		}
		for (const u of usageDays) {
			const key = u.date.slice(0, 10);
			const slot = map.get(key);
			if (slot) slot.minutes += u.billable_minutes;
		}
		return [...map.values()];
	}, [dayCounts, usageDays]);

	const valueOf = (p: (typeof points)[number]) =>
		measure === "runs" ? p.total : measure === "minutes" ? p.minutes : p.failed;
	const top = Math.max(1, ...points.map(valueOf));
	const idx = hover ?? selected ?? points.length - 1;
	const cur = points[idx]!;
	const fmtDay = (d: string) =>
		new Date(`${d}T00:00:00Z`).toLocaleDateString("en", { month: "short", day: "numeric" });
	const describe = (p: (typeof points)[number]) =>
		measure === "runs"
			? `${p.total} runs, ${p.failed} failed`
			: measure === "minutes"
				? `${p.minutes} runner min`
				: `${p.failed} failed runs`;

	return (
		<section className="sheet history-sheet">
			<div className="sheethead">
				<h2>Last 14 days</h2>
				<div className="seg" role="group" aria-label="Measure">
					{(
						[
							["runs", "Runs"],
							["minutes", "Minutes"],
							["failed", "Failures"],
						] as const
					).map(([id, label]) => (
						<button
							key={id}
							type="button"
							aria-pressed={measure === id}
							onClick={() => setMeasure(id)}
						>
							{label}
						</button>
					))}
				</div>
			</div>
			<p className="chartsay">
				<b>
					{idx === points.length - 1 && hover == null && selected == null
						? "Today"
						: fmtDay(cur.day)}
				</b>{" "}
				{describe(cur)}
				<Link to="/usage" className="chart-usage-link">
					Full usage
				</Link>
			</p>
			<div className="chart" onMouseLeave={() => setHover(null)}>
				{points.map((d, i) => {
					const val = valueOf(d);
					const failH =
						measure === "runs"
							? (d.failed / top) * 100
							: measure === "failed"
								? (d.failed / top) * 100
								: 0;
					const mainH =
						measure === "runs"
							? ((d.total - d.failed) / top) * 100
							: measure === "minutes"
								? (d.minutes / top) * 100
								: 0;
					return (
						<button
							key={d.day}
							type="button"
							className={
								idx === i && (hover != null || selected != null)
									? "on"
									: hover == null && selected == null
										? ""
										: "off"
							}
							aria-pressed={selected === i}
							aria-label={`${fmtDay(d.day)}: ${describe(d)}`}
							onMouseEnter={() => setHover(i)}
							onFocus={() => setHover(i)}
							onBlur={() => setHover(null)}
							onClick={() => {
								setSelected(selected === i ? null : i);
								if (val > 0 && selected === i) onPickDay(d.day);
							}}
						>
							{failH > 0 && <i className="bad" style={{ height: `${Math.max(4, failH)}%` }} />}
							{mainH > 0 && <i style={{ height: `${Math.max(4, mainH)}%` }} />}
							{val === 0 && <i className="zero" style={{ height: "3px" }} />}
						</button>
					);
				})}
			</div>
			<div className="chartaxis">
				<span>{fmtDay(points[0]!.day)}</span>
				{measure === "runs" && (
					<span className="keys">
						<i /> Passed <i className="bad" /> Failed
					</span>
				)}
				<span>Today</span>
			</div>
		</section>
	);
}
