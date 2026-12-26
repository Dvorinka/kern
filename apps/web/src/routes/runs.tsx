import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useOutletContext, useParams, useSearchParams } from "react-router-dom";
import { Search, SlidersHorizontal, X } from "lucide-react";
import { client, unwrap } from "../lib/client";
import {
	fmtSecs,
	isFanActive,
	runElapsedSeconds,
	runFanState,
	waitingReason,
} from "../lib/fan-adapter";
import { refName, relTime } from "../lib/format";
import { listSearch } from "../lib/run-links";
import type { Job, Run } from "../lib/types";
import { useWide } from "../lib/use-wide";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../lib/use-run-details";
import { ProjectTile, StateNode, STATE_WORD } from "../components/fan/marks";
import { RunStrip } from "../components/runs/run-strip";
import { Spinner } from "../components/ui";
import { RunDetailPage } from "./run-detail";

type Tab = "" | "running" | "failed" | "cancelled";

const PAGE_SIZE = 60;
const DETAIL_CAP = 120;

const TABS: { key: Tab; label: string; status?: string; conclusion?: string }[] = [
	{ key: "", label: "All" },
	{ key: "running", label: "Active", status: "awaiting_approval,queued,in_progress" },
	{ key: "failed", label: "Failed", conclusion: "failure" },
	{ key: "cancelled", label: "Cancelled", status: "cancelled" },
];

const CLASSIFICATIONS = [
	"compile_error",
	"missing_binary",
	"oom",
	"disk_full",
	"network",
	"cache_permissions",
	"stale_lock",
	"pkg_lock",
	"npm_cache",
	"script_failure",
];

export function RunsPage() {
	const qc = useQueryClient();
	const { id } = useParams<{ id: string }>();
	const nav = useNavigate();
	const { pollMs } = useOutletContext<ShellContext>();
	const wide = useWide();
	const [moreFilters, setMoreFilters] = useState(false);
	const listRef = useRef<HTMLDivElement>(null);
	const [params, setParams] = useSearchParams();
	const tab = (params.get("tab") ?? "") as Tab;
	const project = params.get("project") ?? "";
	const day = params.get("day") ?? "";
	const classification = params.get("classification") ?? "";
	const [branch, setBranch] = useState("");
	const [search, setSearch] = useState("");

	const active = TABS.find((t) => t.key === tab) ?? TABS[0]!;
	const { data, isLoading, fetchNextPage, hasNextPage, isFetchingNextPage } = useInfiniteQuery({
		queryKey: ["runs", "all", tab, project, day, classification],
		queryFn: async ({ pageParam }) => {
			const query: {
				limit: number;
				offset: number;
				status?: string;
				conclusion?: string;
				project?: string;
				day?: string;
				classification?: string;
			} = { limit: PAGE_SIZE, offset: pageParam };
			if (active.status) query.status = active.status;
			if (active.conclusion) query.conclusion = active.conclusion;
			if (project) query.project = project;
			if (day) query.day = day;
			if (classification) query.classification = classification;
			return unwrap(await client.GET("/runs", { params: { query } }));
		},
		initialPageParam: 0,
		getNextPageParam: (last, pages) => {
			const loaded = pages.reduce((n, p) => n + p.runs.length, 0);
			return loaded < last.total ? loaded : undefined;
		},
		refetchInterval: pollMs(4000),
	});
	const { data: projectList } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const { data: runnersData } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(8000),
	});
	const { data: queueData } = useQuery({
		queryKey: ["queue"],
		queryFn: async () =>
			unwrap(await client.GET("/jobs", { params: { query: { status: "queued" } } })),
		refetchInterval: pollMs(4000),
	});

	const runs = useMemo(() => {
		const seen = new Set<string>();
		const out: Run[] = [];
		for (const p of data?.pages ?? []) {
			for (const r of p.runs) {
				if (!seen.has(r.id)) {
					seen.add(r.id);
					out.push(r);
				}
			}
		}
		return out;
	}, [data]);

	const counts = data?.pages[0]?.counts;
	const total = data?.pages[0]?.total ?? 0;
	const branches = useMemo(() => [...new Set(runs.map((r) => refName(r.ref)))].sort(), [runs]);
	const projects = useMemo(
		() => (projectList?.projects ?? []).map((p) => p.slug).sort(),
		[projectList],
	);

	const terms = search.trim().toLowerCase().split(/\s+/).filter(Boolean);
	const visibleRuns = useMemo(
		() =>
			runs.filter((r) => {
				if (branch && refName(r.ref) !== branch) return false;
				if (terms.length > 0) {
					const hay =
						`${r.commit_message} ${r.workflow_name} #${r.run_number} ${r.actor} ${r.sha} ${r.project_slug} ${refName(r.ref)}`.toLowerCase();
					if (!terms.every((t) => hay.includes(t))) return false;
				}
				return true;
			}),
		[runs, branch, terms],
	);

	const detailRuns = useMemo(() => visibleRuns.slice(0, DETAIL_CAP), [visibleRuns]);
	const details = useRunDetails(detailRuns);
	const jobsByRun = useMemo(() => {
		const m = new Map<string, Job[]>();
		detailRuns.forEach((r, i) => {
			const jobs = details[i]?.data?.jobs;
			if (jobs) m.set(r.id, jobs);
		});
		return m;
	}, [detailRuns, details]);

	const runners = runnersData?.runners ?? [];
	const queued = queueData?.jobs ?? [];

	const clearCancelled = useMutation({
		mutationFn: async () => {
			if (project) {
				return unwrap(
					await client.POST("/runs/clear-cancelled", {
						params: { query: { project } },
					}),
				);
			}
			return unwrap(await client.POST("/runs/clear-cancelled"));
		},
		onSuccess: () => qc.invalidateQueries({ queryKey: ["runs"] }),
	});
	const groups = useMemo(() => {
		const out: { key: string; label: string; runs: Run[] }[] = [];
		const live = (r: Run) => isFanActive(runFanState(r));
		const active = visibleRuns.filter(live);
		if (active.length > 0) out.push({ key: "active", label: "Active", runs: active });
		for (const r of visibleRuns) {
			if (live(r)) continue;
			const label = dayLabel(new Date(r.created_at));
			if (out.at(-1)?.label !== label) out.push({ key: label, label, runs: [] });
			out.at(-1)!.runs.push(r);
		}
		return out;
	}, [visibleRuns]);

	// With room for both, the first run in the list is open until one is picked.
	const ordered = groups.flatMap((g) => g.runs);
	const openId = id ?? (wide ? ordered[0]?.id : undefined);
	const toRun = (runId: string) => ({ pathname: `/runs/${runId}`, search: listSearch(params) });

	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			const el = e.target as HTMLElement | null;
			if (e.ctrlKey || e.metaKey || e.altKey) return;
			if (el?.closest("input, textarea, select, [contenteditable], dialog")) return;
			if (e.key !== "j" && e.key !== "k") return;
			const i = ordered.findIndex((r) => r.id === openId);
			const next = ordered[Math.max(0, i + (e.key === "j" ? 1 : -1))];
			if (!next || next.id === openId) return;
			nav(toRun(next.id), { replace: true });
			listRef.current
				?.querySelector(`[data-run="${next.id}"]`)
				?.scrollIntoView({ block: "nearest" });
		};
		window.addEventListener("keydown", onKey);
		return () => window.removeEventListener("keydown", onKey);
	});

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

	const extra = [branch, classification].filter(Boolean).length;

	return (
		<div className={id ? "desk reading" : "desk"}>
			<section className="desk-list" aria-label="Runs">
				<header>
					<h1>Runs</h1>
					{tab === "cancelled" && (counts?.cancelled ?? 0) > 0 && (
						<button
							type="button"
							className="btn"
							disabled={clearCancelled.isPending}
							onClick={() => clearCancelled.mutate()}
						>
							{clearCancelled.isPending ? "Clearing..." : `Clear ${counts?.cancelled} cancelled`}
						</button>
					)}
					<label className="desk-find">
						<Search size={16} aria-hidden="true" />
						<input
							value={search}
							onChange={(e) => setSearch(e.target.value)}
							placeholder="Commit, branch, person or #number"
							aria-label="Search runs"
						/>
					</label>
					<div className="desk-tabs" role="group" aria-label="State">
						{TABS.map((t) => (
							<button
								key={t.key || "all"}
								type="button"
								aria-pressed={tab === t.key}
								onClick={() => setParam("tab", t.key)}
							>
								{t.label} <small>{counts?.[t.key || "all"] ?? ""}</small>
							</button>
						))}
					</div>
					<div className="desk-filters">
						<select
							aria-label="Project"
							value={project}
							onChange={(e) => setParam("project", e.target.value)}
						>
							<option value="">Every project</option>
							{projects.map((p) => (
								<option key={p} value={p}>
									{p}
								</option>
							))}
						</select>
						<button
							type="button"
							className="btn"
							aria-expanded={moreFilters || extra > 0}
							onClick={() => setMoreFilters((v) => !v)}
						>
							<SlidersHorizontal size={15} aria-hidden="true" /> Filters
							{extra > 0 && ` (${extra})`}
						</button>
						{(moreFilters || extra > 0) && (
							<>
								<select
									aria-label="Branch"
									value={branch}
									onChange={(e) => setBranch(e.target.value)}
								>
									<option value="">All branches</option>
									{branches.map((b) => (
										<option key={b} value={b}>
											{b}
										</option>
									))}
								</select>
								<select
									aria-label="Failure cause"
									value={classification}
									onChange={(e) => setParam("classification", e.target.value)}
								>
									<option value="">All causes</option>
									{CLASSIFICATIONS.map((c) => (
										<option key={c} value={c}>
											{c.replaceAll("_", " ")}
										</option>
									))}
								</select>
							</>
						)}
						{day && (
							<button
								type="button"
								className="btn"
								onClick={() => setParam("day", "")}
								title="Clear day filter"
							>
								{new Date(day).toLocaleDateString(undefined, { month: "short", day: "numeric" })}
								<X size={14} aria-hidden="true" />
							</button>
						)}
					</div>
				</header>

				<div className="desk-scroll" ref={listRef}>
					{queued.length > 0 && (
						<p className="desk-wait">
							<b>
								{queued.length} {queued.length === 1 ? "job is" : "jobs are"} waiting
							</b>{" "}
							{waitingReason(queued, runners)}
						</p>
					)}
					{isLoading ? (
						<Spinner />
					) : ordered.length === 0 ? (
						<div className="desk-none">
							<p>No runs match.</p>
							<button
								type="button"
								className="btn"
								onClick={() => {
									setSearch("");
									setBranch("");
									setParams({}, { replace: true });
								}}
							>
								Clear filters
							</button>
						</div>
					) : (
						groups.map((g) => (
							<section key={g.key}>
								<h2>{g.label}</h2>
								<ul>
									{g.runs.map((r) => (
										<li key={r.id}>
											<RunRow
												run={r}
												jobs={jobsByRun.get(r.id)}
												to={toRun(r.id)}
												open={r.id === openId}
											/>
										</li>
									))}
								</ul>
							</section>
						))
					)}
					{hasNextPage && (
						<button
							type="button"
							className="btn desk-more"
							disabled={isFetchingNextPage}
							onClick={() => fetchNextPage()}
						>
							{isFetchingNextPage ? "Loading..." : `Load older runs (${total - runs.length} left)`}
						</button>
					)}
				</div>
			</section>
			<div className="desk-run">
				{openId ? (
					<RunDetailPage key={openId} id={openId} />
				) : (
					!isLoading && <p className="desk-none">Pick a run to see its jobs and logs.</p>
				)}
			</div>
		</div>
	);
}

function RunRow({
	run,
	jobs,
	to,
	open,
}: {
	run: Run;
	jobs?: Job[];
	to: { pathname: string; search: string };
	open: boolean;
}) {
	const state = runFanState(run, jobs);
	const failed = jobs?.find((j) => j.conclusion === "failure");
	const secs = runElapsedSeconds(run);
	return (
		<Link
			className="desk-row"
			to={to}
			data-run={run.id}
			aria-current={open ? "true" : undefined}
			draggable={false}
		>
			<StateNode state={state} size={19} />
			<span className="desk-row-main">
				<b>{run.commit_message?.split("\n")[0] || run.workflow_name}</b>
				<small>
					<ProjectTile slug={run.project_slug} size={16} /> {run.project_slug}
					<span>
						{run.workflow_name} #{run.run_number}
					</span>
				</small>
				<span className="desk-row-strip">
					<RunStrip run={run} jobs={jobs} />
				</span>
			</span>
			<span className="desk-row-end">
				<small>{relTime(run.created_at)}</small>
				<small
					className={`state-word ${state}`}
					title={failed ? `${failed.name} failed` : undefined}
				>
					{state === "live" || state === "done" ? fmtSecs(secs) : STATE_WORD[state]}
				</small>
			</span>
		</Link>
	);
}

function dayLabel(d: Date): string {
	const now = new Date();
	const today = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
	const target = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
	const diff = Math.round((today - target) / 86_400_000);
	if (diff === 0) return "Today";
	if (diff === 1) return "Yesterday";
	return d.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric" });
}
