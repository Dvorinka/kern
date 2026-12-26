import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { useOutletContext, useParams, useSearchParams } from "react-router-dom";
import { X } from "lucide-react";
import { client, unwrap } from "../lib/client";
import { isFanActive, runFanState, waitingReason } from "../lib/fan-adapter";
import { refName } from "../lib/format";
import { listSearch } from "../lib/run-links";
import type { Job, Run } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { useRunDetails } from "../lib/use-run-details";
import { useWires, Wires } from "../components/fan/wires";
import { drawTrunk, RunRow } from "../components/runs/run-row";
import { EmptyState, Spinner } from "../components/ui";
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
	const { id } = useParams<{ id: string }>();
	return id ? <RunDetailPage key={id} id={id} /> : <RunList />;
}

function RunList() {
	const qc = useQueryClient();
	const { pollMs } = useOutletContext<ShellContext>();
	const [open, setOpen] = useState<string | null>(null);
	const [params, setParams] = useSearchParams();
	const tab = (params.get("tab") ?? "") as Tab;
	const project = params.get("project") ?? "";
	const day = params.get("day") ?? "";
	const classification = params.get("classification") ?? "";
	const branch = params.get("branch") ?? "";
	const search = params.get("q") ?? "";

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

	const ordered = groups.flatMap((g) => g.runs);
	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			const el = e.target as HTMLElement | null;
			if (e.ctrlKey || e.metaKey || e.altKey) return;
			if (el?.closest("input, textarea, select, [contenteditable], dialog")) return;
			if (e.key !== "j" && e.key !== "k") return;
			const i = ordered.findIndex((r) => r.id === open);
			const next = ordered[Math.max(0, i + (e.key === "j" ? 1 : -1))];
			if (!next || next.id === open) return;
			setOpen(next.id);
			document.querySelector(`[data-run="${next.id}"]`)?.scrollIntoView({ block: "nearest" });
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

	const [ref, strokes] = useWires<HTMLDivElement>(drawTrunk);
	const filtered = Boolean(project || branch || classification || day || search || tab);
	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Runs</h1>
					{queued.length > 0 && (
						<p>
							{queued.length} {queued.length === 1 ? "job is" : "jobs are"} waiting.{" "}
							{queued[0]?.queue_reason || waitingReason(queued, runners)}
						</p>
					)}
				</div>
				<div className="pha">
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
				</div>
			</header>
			<div className="filters">
				<div className="chips" role="group" aria-label="State">
					{TABS.map((t) => (
						<button
							key={t.key || "all"}
							type="button"
							className="chip"
							aria-pressed={tab === t.key}
							onClick={() => setParam("tab", t.key)}
						>
							{t.label} <em>{counts?.[t.key || "all"] ?? ""}</em>
						</button>
					))}
				</div>
				<input
					className="fld up"
					type="search"
					value={search}
					onChange={(e) => setParam("q", e.target.value)}
					placeholder="Commit, branch, person or #number"
					aria-label="Search runs"
				/>
				<select
					className="fld up"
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
				<select
					className="fld up"
					aria-label="Branch"
					value={branch}
					onChange={(e) => setParam("branch", e.target.value)}
				>
					<option value="">Every branch</option>
					{(branch && !branches.includes(branch) ? [branch, ...branches] : branches).map((b) => (
						<option key={b} value={b}>
							{b}
						</option>
					))}
				</select>
				<select
					className="fld up"
					aria-label="Failure cause"
					value={classification}
					onChange={(e) => setParam("classification", e.target.value)}
				>
					<option value="">Any cause</option>
					{CLASSIFICATIONS.map((c) => (
						<option key={c} value={c}>
							{c.replaceAll("_", " ")}
						</option>
					))}
				</select>
				{day && (
					<button
						type="button"
						className="chip"
						onClick={() => setParam("day", "")}
						title="Show every day"
					>
						{new Date(day).toLocaleDateString(undefined, { month: "short", day: "numeric" })}
						<X size={15} aria-hidden="true" />
					</button>
				)}
			</div>

			{isLoading ? (
				<Spinner />
			) : ordered.length === 0 ? (
				<EmptyState
					title={filtered ? "No run matches" : "No runs yet"}
					hint={
						filtered
							? undefined
							: "Push a commit to a connected project, or run a workflow yourself."
					}
					action={
						filtered && (
							<button
								type="button"
								className="btn up"
								onClick={() => setParams({}, { replace: true })}
							>
								Clear filters
							</button>
						)
					}
				/>
			) : (
				<div className="trunk" ref={ref}>
					<Wires strokes={strokes} />
					<i data-trunk aria-hidden="true" />
					{groups.map((g) => (
						<section key={g.key} aria-label={g.label}>
							<h2 className="trunk-day">{g.label}</h2>
							<ul>
								{g.runs.map((r) => (
									<RunRow
										key={r.id}
										run={r}
										jobs={jobsByRun.get(r.id)}
										search={listSearch(params)}
										open={r.id === open}
										onToggle={() => setOpen((o) => (o === r.id ? null : r.id))}
									/>
								))}
							</ul>
						</section>
					))}
				</div>
			)}
			{hasNextPage && (
				<button
					type="button"
					className="btn up more"
					disabled={isFetchingNextPage}
					onClick={() => fetchNextPage()}
				>
					{isFetchingNextPage ? "Loading..." : `Load older runs (${total - runs.length} left)`}
				</button>
			)}
		</div>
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
