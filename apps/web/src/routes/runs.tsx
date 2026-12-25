import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { Pause, Play, Search, X } from "lucide-react";
import { client, unwrap } from "../lib/client";
import {
	groupRunsByPush,
	isFanActive,
	pushFanState,
	waitingReason,
	type FanState,
	type PushGroup,
} from "../lib/fan-adapter";
import { refName } from "../lib/format";
import type { Job, Run } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../components/fingerprint";
import { ProjectTile } from "../components/fan/marks";
import { LedgerPush } from "../components/runs/ledger";
import { PageHeader, Spinner } from "../components/ui";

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
	const { openRun, paused, togglePlayback, pollMs } = useOutletContext<ShellContext>();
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

	const pushes = useMemo(() => groupRunsByPush(visibleRuns, jobsByRun), [visibleRuns, jobsByRun]);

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
		const out: { key: string; label: string; pushes: PushGroup[] }[] = [];
		const activePushes = pushes.filter((p) => isFanActive(pushFanState(p)));
		if (activePushes.length > 0) out.push({ key: "active", label: "Active", pushes: activePushes });
		const rest = pushes.filter((p) => !isFanActive(pushFanState(p)));
		for (const p of rest) {
			const d = new Date(p.at);
			const key = `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
			const label = dayLabel(d);
			if (out[out.length - 1]?.key !== key) out.push({ key, label, pushes: [] });
			out[out.length - 1]!.pushes.push(p);
		}
		return out;
	}, [pushes]);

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

	const preferredState: FanState | undefined =
		tab === "failed"
			? "failed"
			: tab === "running"
				? "live"
				: tab === "cancelled"
					? "cancelled"
					: undefined;

	return (
		<>
			<PageHeader
				title="Runs"
				actions={
					<>
						<button type="button" className="btn" aria-pressed={paused} onClick={togglePlayback}>
							{paused ? (
								<Play size={14} aria-hidden="true" />
							) : (
								<Pause size={14} aria-hidden="true" />
							)}
							{paused ? "Resume updates" : "Pause updates"}
						</button>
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
						<button
							type="button"
							className="btn solid"
							onClick={() => openRun(project || undefined)}
						>
							<Play size={15} aria-hidden="true" /> Run a workflow
						</button>
					</>
				}
			/>

			{queued.length > 0 && (
				<section className="waiting" aria-label="Queued jobs">
					<p>
						<b>
							{queued.length} {queued.length === 1 ? "job is" : "jobs are"} waiting for a runner
						</b>
						<span>{waitingReason(queued, runners)}</span>
					</p>
					<ul>
						{queued.slice(0, 6).map((q) => (
							<li key={q.id}>
								<Link to={`/runs/${q.run_id}?job=${encodeURIComponent(q.job_key)}`}>
									<ProjectTile slug={q.project_slug} size={20} />
									<b>{q.name}</b>
									<code>{q.runs_on.join(", ") || "any"}</code>
								</Link>
							</li>
						))}
						{queued.length > 6 && <li className="more">and {queued.length - 6} more</li>}
					</ul>
				</section>
			)}

			<div className="filters">
				<div className="seg" role="group" aria-label="State">
					{TABS.map((t) => (
						<button
							key={t.key || "all"}
							type="button"
							aria-pressed={tab === t.key}
							onClick={() => setParam("tab", t.key)}
						>
							{t.label}
							<small>{counts?.[t.key || "all"] ?? "-"}</small>
						</button>
					))}
				</div>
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
				<select aria-label="Branch" value={branch} onChange={(e) => setBranch(e.target.value)}>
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
							{c}
						</option>
					))}
				</select>
				{day && (
					<button
						type="button"
						className="btn"
						onClick={() => setParam("day", "")}
						title="Clear day filter"
					>
						{new Date(day).toLocaleDateString(undefined, { month: "short", day: "numeric" })}
						<X size={13} aria-hidden="true" />
					</button>
				)}
				<label className="find">
					<Search size={15} aria-hidden="true" />
					<input
						value={search}
						onChange={(e) => setSearch(e.target.value)}
						placeholder="Project, workflow, branch, SHA or #number"
						aria-label="Search runs"
					/>
				</label>
			</div>

			{isLoading ? (
				<Spinner />
			) : pushes.length === 0 ? (
				<section className="sheet empty-sheet">
					<h2>No runs match</h2>
					<p>Try clearing filters or triggering a new workflow run.</p>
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
				</section>
			) : (
				<div className="ledger">
					{groups.map((g) => (
						<section key={g.key}>
							<h2>{g.label}</h2>
							<ol>
								{g.pushes.map((p) => (
									<LedgerPush key={p.id} push={p} preferred={preferredState} />
								))}
							</ol>
						</section>
					))}
					{hasNextPage && (
						<div className="ledger-more">
							<button
								type="button"
								className="btn"
								disabled={isFetchingNextPage}
								onClick={() => fetchNextPage()}
							>
								{isFetchingNextPage
									? "Loading..."
									: `Load older runs (${total - runs.length} left)`}
							</button>
						</div>
					)}
				</div>
			)}
		</>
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
