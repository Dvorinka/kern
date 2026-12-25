import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import {
	AlertTriangle,
	Cpu,
	Image as ImageIcon,
	LocateFixed,
	MoreHorizontal,
	Pause,
	Pencil,
	Play,
	Plus,
	RefreshCw,
	Terminal,
	Trash2,
	X,
	Zap,
} from "lucide-react";
import { ADMIN_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { runBulkRunnerAction, type BulkRunnerOp } from "../lib/runner-actions";
import type { ActiveJobSummary, Runner } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { Button, EmptyState, Input, RunnerIcon, Spinner, cn } from "../components/ui";
import { CopyButton, Dialog } from "../components/fan/dialog";
import { Swatch } from "../components/fan/marks";
import { fmtSecs, inferJobKind } from "../lib/fan-adapter";
import { fleetSites, type Site } from "../components/fleet-sites";
import { bytes, relTime } from "../lib/format";

// FleetMap and GeoPicker pull in ~164KB of world-land SVG path data. Lazy-load
// them so the runners route chunk stays small; the map only renders when
// fleet data is available and the geo editor only when opened.
const FleetMap = lazy(() =>
	import("../components/fleetmap").then((m) => ({ default: m.FleetMap })),
);
const GeoPicker = lazy(() =>
	import("../components/fleetmap").then((m) => ({ default: m.GeoPicker })),
);

type FleetFilter = "all" | "online" | "busy" | "issues";
type FleetSort = "name" | "active" | "cpu" | "disk" | "seen";

function runnerDiskPct(r: Runner): number {
	if (r.disk_free_bytes == null || r.disk_bytes <= 0) return -1;
	return Math.max(0, Math.round(100 - (r.disk_free_bytes / r.disk_bytes) * 100));
}

function activeElapsed(j: ActiveJobSummary, now: number): string {
	const ref = j.started_at ?? j.queued_at;
	const ts = Date.parse(ref);
	if (!Number.isFinite(ts)) return "0s";
	return fmtSecs(Math.max(0, Math.round((now - ts) / 1000)));
}

// drainingSummary reports in-flight work and the oldest job's elapsed time so
// an operator can tell whether a draining host is close to idle.
function drainingSummary(r: Runner, now: number): string {
	const active = r.active_jobs ?? 0;
	if (active <= 0) return "draining - 0 in flight";
	const list = r.active_job_list ?? [];
	let oldest: ActiveJobSummary | null = null;
	let oldestTs = Number.POSITIVE_INFINITY;
	for (const j of list) {
		const ts = Date.parse(j.started_at ?? j.queued_at);
		if (Number.isFinite(ts) && ts < oldestTs) {
			oldestTs = ts;
			oldest = j;
		}
	}
	if (oldest) {
		return `draining - ${active} in flight - ${activeElapsed(oldest, now)} elapsed`;
	}
	return `draining - ${active} in flight`;
}

function newestRunnerVersion(runners: Runner[]): string | null {
	const versions = [...new Set(runners.map((r) => r.version).filter(Boolean))];
	if (versions.length === 0) return null;
	versions.sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
	return versions[versions.length - 1] ?? null;
}

export function RunnersPage() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { paused, togglePlayback, pollMs } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const selectedId = params.get("runner");
	const setSelectedId = (id: string | null) => {
		const copy = new URLSearchParams(params);
		if (id) copy.set("runner", id);
		else copy.delete("runner");
		setParams(copy, { replace: true });
	};

	const [enrolling, setEnrolling] = useState(false);
	const [geoEdit, setGeoEdit] = useState<string | null>(null);
	const [iconEdit, setIconEdit] = useState<string | null>(null);
	const [envEdit, setEnvEdit] = useState<string | null>(null);
	const [menuOpen, setMenuOpen] = useState<string | null>(null);
	const [filter, setFilter] = useState<FleetFilter>("all");
	const [sort, setSort] = useState<FleetSort>("name");
	const [labelFilter, setLabelFilter] = useState<string | null>(null);
	const [siteFilter, setSiteFilter] = useState<string | null>(null);
	const [search, setSearch] = useState("");
	const [staleDismissed, setStaleDismissed] = useState(false);
	const [confirmDel, setConfirmDel] = useState<string | null>(null);
	const [sel, setSel] = useState<Set<string>>(new Set());
	const [bulkDeleteOpen, setBulkDeleteOpen] = useState(false);
	const [now, setNow] = useState(() => Date.now());
	const cpuHistory = useRef<Map<string, number[]>>(new Map());

	const { data, isLoading } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(5000),
	});
	const { data: mapData } = useQuery({
		queryKey: ["fleetmap"],
		queryFn: async () => unwrap(await client.GET("/instance/map")),
		refetchInterval: pollMs(10_000),
	});
	const { data: settings } = useQuery({
		queryKey: ["settings"],
		queryFn: async () => unwrap(await client.GET("/settings")),
	});

	const allRunners = useMemo(() => data?.runners ?? [], [data]);
	const latestVersion = useMemo(() => newestRunnerVersion(allRunners), [allRunners]);

	useEffect(() => {
		if (paused) return;
		const hasActive = allRunners.some((r) => (r.active_jobs ?? 0) > 0);
		if (!hasActive) return;
		const t = setInterval(() => setNow(Date.now()), 1000);
		return () => clearInterval(t);
	}, [allRunners, paused]);

	useEffect(() => {
		for (const r of allRunners) {
			if (r.cpu_percent == null) continue;
			const arr = cpuHistory.current.get(r.id) ?? [];
			const nextVal = Math.max(0, Math.min(100, Math.round(r.cpu_percent)));
			const last = arr[arr.length - 1];
			if (last === nextVal && arr.length >= 2) continue;
			arr.push(nextVal);
			if (arr.length > 20) arr.shift();
			cpuHistory.current.set(r.id, arr);
		}
	}, [allRunners]);

	useEffect(() => {
		if (!menuOpen) return;
		const onKey = (e: KeyboardEvent) => {
			if (e.key === "Escape") setMenuOpen(null);
		};
		const onClick = (e: MouseEvent) => {
			if (!(e.target as Element | null)?.closest(".fleet-menu-wrap")) setMenuOpen(null);
		};
		window.addEventListener("keydown", onKey);
		window.addEventListener("click", onClick);
		return () => {
			window.removeEventListener("keydown", onKey);
			window.removeEventListener("click", onClick);
		};
	}, [menuOpen]);

	const setHeal = useMutation({
		mutationFn: async (v: "off" | "approve" | "auto") =>
			unwrap(await client.PUT("/settings", { body: { self_heal: v } })),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["settings"] }),
	});
	const setUpdate = useMutation({
		mutationFn: async (v: { id: string; on: boolean }) =>
			unwrap(
				await client.POST("/runners/{id}/auto-update", {
					params: { path: { id: v.id } },
					body: { enabled: v.on },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["runners"] }),
	});
	const setWake = useMutation({
		mutationFn: async (v: { id: string; on: boolean }) =>
			unwrap(
				await client.PATCH("/runners/{id}", {
					params: { path: { id: v.id } },
					body: { wake_on_demand: v.on },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["runners"] }),
	});
	const drain = useMutation({
		mutationFn: async (v: { id: string; draining: boolean }) =>
			unwrap(
				await client.POST("/runners/{id}/drain", {
					params: { path: { id: v.id } },
					body: { draining: v.draining },
				}),
			),
		onSuccess: () => qc.invalidateQueries({ queryKey: ["runners"] }),
	});
	const remove = useMutation({
		mutationFn: async (id: string) =>
			unwrap(await client.DELETE("/runners/{id}", { params: { path: { id } } })),
		onSuccess: () => {
			setSelectedId(null);
			qc.invalidateQueries({ queryKey: ["runners"] });
		},
	});
	const bulk = useMutation({
		mutationFn: async (v: { ids: string[]; op: BulkRunnerOp }) => {
			await Promise.all(v.ids.map((id) => runBulkRunnerAction(id, v.op)));
		},
		onSuccess: () => {
			setSel(new Set());
			setBulkDeleteOpen(false);
			qc.invalidateQueries({ queryKey: ["runners"] });
		},
	});

	const toggleSel = (id: string) =>
		setSel((s) => {
			const n = new Set(s);
			if (n.has(id)) n.delete(id);
			else n.add(id);
			return n;
		});

	const sites = useMemo<Site[]>(() => (mapData ? fleetSites(mapData.runners) : []), [mapData]);
	const siteRunnerIds = useMemo(() => {
		if (!siteFilter) return null;
		const s = sites.find((x) => x.key === siteFilter);
		return s ? new Set(s.runners.map((r) => r.id)) : null;
	}, [siteFilter, sites]);
	const activeSite = siteFilter ? sites.find((x) => x.key === siteFilter) : null;

	const fleet = useMemo(() => {
		let online = 0;
		let draining = 0;
		let activeJobs = 0;
		let totalSlots = 0;
		let pausedCount = 0;
		let drift = 0;
		const versions = new Set<string>();
		for (const r of allRunners) {
			if (r.version) versions.add(r.version);
			if (r.status === "online" || r.status === "draining") {
				online++;
				totalSlots += Math.max(1, r.concurrency || 1);
			}
			if (r.draining || r.status === "draining") draining++;
			activeJobs += r.active_jobs ?? 0;
			if (r.claims_paused || r.disk_alerted) pausedCount++;
			if ((r.missing_tools?.length ?? 0) > 0) drift++;
		}
		const freeSlots = Math.max(0, totalSlots - activeJobs);
		return {
			online,
			draining,
			activeJobs,
			totalSlots,
			freeSlots,
			paused: pausedCount,
			drift,
			versionSkew: versions.size > 1,
		};
	}, [allRunners]);

	const topLabels = useMemo(() => {
		const counts = new Map<string, number>();
		for (const r of allRunners) {
			for (const l of r.labels ?? []) {
				counts.set(l, (counts.get(l) ?? 0) + 1);
			}
		}
		return [...counts.entries()].sort((a, b) => b[1] - a[1]).slice(0, 10);
	}, [allRunners]);

	const hasIssue = (r: Runner) =>
		r.status === "offline" ||
		r.draining ||
		r.status === "draining" ||
		Boolean(r.claims_paused) ||
		Boolean(r.disk_alerted) ||
		(r.missing_tools?.length ?? 0) > 0;

	const visible = useMemo(() => {
		const needle = search.trim().toLowerCase();
		const list = allRunners.filter((r) => {
			if (filter === "online" && r.status !== "online") return false;
			if (filter === "busy" && (r.active_jobs ?? 0) === 0) return false;
			if (filter === "issues" && !hasIssue(r)) return false;
			if (labelFilter && !(r.labels ?? []).includes(labelFilter)) return false;
			if (siteRunnerIds && !siteRunnerIds.has(r.id)) return false;
			if (needle) {
				const hay = [r.name, r.hostname, r.geo_city, r.arch, r.executor, ...(r.labels ?? [])]
					.filter(Boolean)
					.join(" ")
					.toLowerCase();
				if (!hay.includes(needle)) return false;
			}
			return true;
		});
		return [...list].sort((a, b) => {
			if (sort === "active")
				return (b.active_jobs ?? 0) - (a.active_jobs ?? 0) || a.name.localeCompare(b.name);
			if (sort === "cpu")
				return (b.cpu_percent ?? -1) - (a.cpu_percent ?? -1) || a.name.localeCompare(b.name);
			if (sort === "disk")
				return runnerDiskPct(b) - runnerDiskPct(a) || a.name.localeCompare(b.name);
			if (sort === "seen") {
				const at = a.last_heartbeat_at ? Date.parse(a.last_heartbeat_at) : 0;
				const bt = b.last_heartbeat_at ? Date.parse(b.last_heartbeat_at) : 0;
				return bt - at || a.name.localeCompare(b.name);
			}
			return a.name.localeCompare(b.name);
		});
	}, [allRunners, filter, sort, labelFilter, siteRunnerIds, search]);

	const stale = allRunners.filter(
		(r) =>
			r.status === "offline" &&
			r.last_heartbeat_at != null &&
			Date.now() - new Date(r.last_heartbeat_at).getTime() > 7 * 24 * 3600 * 1000,
	);

	const selectedRunner = allRunners.find((r) => r.id === selectedId) ?? null;

	const headline =
		allRunners.length === 0
			? "No runners yet."
			: fleet.online === 0
				? `${allRunners.length} runner${allRunners.length === 1 ? "" : "s"} offline`
				: fleet.freeSlots > 0
					? `${fleet.freeSlots} free slot${fleet.freeSlots === 1 ? "" : "s"}`
					: "All slots busy";

	const handleSelectSite = (site: Site) => {
		setSiteFilter((cur) => (cur === site.key ? null : site.key));
	};

	return (
		<div className="fan-page">
			<section className="fleet-shell" aria-label="Fleet status">
				<header className="fleet-heading">
					<div>
						<h1 className="big">{headline}</h1>
						<p>
							{fleet.online}/{allRunners.length} online - {fleet.activeJobs}/{fleet.totalSlots}{" "}
							slots active
							{fleet.draining > 0 ? ` - ${fleet.draining} draining` : ""}
							{fleet.paused > 0 ? ` - ${fleet.paused} gated` : ""}
							{fleet.drift > 0 ? ` - ${fleet.drift} tool drift` : ""}
							{fleet.versionSkew ? " - version skew" : ""}
							{allRunners.some((r) => r.draining || r.status === "draining")
								? ` - ${allRunners
										.filter((r) => r.draining || r.status === "draining")
										.map((r) => drainingSummary(r, now))
										.join("; ")}`
								: ""}
						</p>
						{!canAdmin && (
							<p className="text-[11px] text-[var(--dim)]" role="note">
								Read-only - {ADMIN_ONLY_TITLE} to manage runners.
							</p>
						)}
					</div>
					<div className="acts">
						<button
							type="button"
							className={paused ? "stage-live-btn paused" : "stage-live-btn"}
							onClick={togglePlayback}
						>
							<i aria-hidden="true" />
							{paused ? (
								<Play size={13} aria-hidden="true" />
							) : (
								<Pause size={13} aria-hidden="true" />
							)}
							{paused ? "Resume" : "Pause"}
						</button>
						<label className="fleet-heal">
							<span>Self-heal</span>
							<select
								aria-label="Org self-heal mode"
								value={settings?.self_heal ?? "off"}
								disabled={setHeal.isPending || !canAdmin}
								title={!canAdmin ? ADMIN_ONLY_TITLE : "Org self-heal mode"}
								onChange={(e) => setHeal.mutate(e.target.value as "off" | "approve" | "auto")}
							>
								<option value="off">off</option>
								<option value="auto">auto</option>
								<option value="approve">approve</option>
							</select>
						</label>
						<button
							type="button"
							className="btn solid"
							onClick={() => setEnrolling((e) => !e)}
							disabled={!canAdmin}
							title={!canAdmin ? ADMIN_ONLY_TITLE : "Enroll a runner"}
						>
							<Plus size={14} aria-hidden="true" />
							Enroll runner
						</button>
					</div>
				</header>

				{allRunners.length > 0 && (
					<div className="fleet-stage">
						<div className="fleet-matrix-pane">
							<div className="fleet-pane-head">
								<b>Slot matrix</b>
								<span>Select a runner to inspect live jobs</span>
							</div>
							<div className="fleet-matrix" role="group" aria-label="Runner slot matrix">
								{allRunners.map((r) => {
									const slots = Math.max(1, r.concurrency || 1, r.active_jobs ?? 0);
									const active = r.active_jobs ?? 0;
									const jobList = r.active_job_list ?? [];
									const isSel = selectedId === r.id;
									const isDraining = r.draining || r.status === "draining";
									const dotClass =
										r.status === "offline"
											? "off"
											: isDraining || r.claims_paused
												? "warn"
												: active > 0
													? "live"
													: "idle";
									return (
										<button
											key={r.id}
											type="button"
											aria-pressed={isSel}
											className={isSel ? "frail on" : "frail"}
											title={
												isDraining
													? `${r.name} - ${drainingSummary(r, now)}`
													: `${r.name} - ${r.status}`
											}
											onClick={() => setSelectedId(isSel ? null : r.id)}
										>
											<span className={`frail-dot ${dotClass}`} aria-hidden="true" />
											<span className="frail-name">{r.name}</span>
											<span className="frail-beads" aria-hidden="true">
												{Array.from({ length: Math.min(8, slots) }, (_, i) => {
													const job = jobList[i];
													if (job) {
														return (
															<Swatch
																key={job.id}
																kind={inferJobKind(job.job_key, job.name)}
																tone="stage-live"
																size={12}
															/>
														);
													}
													if (i < active) return <i key={i} className="fbead live" />;
													return <i key={i} className="fbead" />;
												})}
											</span>
											<span className="frail-cap">
												{active}/{slots}
											</span>
										</button>
									);
								})}
							</div>
						</div>

						<div className="mapstage">
							<div className="fleet-pane-head">
								<b>World topology</b>
								<span>
									{activeSite ? `Filtered: ${activeSite.city}` : "Click a site pin to filter"}
								</span>
							</div>
							{mapData ? (
								<Suspense fallback={<div className="mapstage-empty">Loading map...</div>}>
									<FleetMap
										data={mapData}
										tone="stage"
										activeSiteKey={siteFilter}
										onSelectSite={handleSelectSite}
									/>
								</Suspense>
							) : (
								<div className="mapstage-empty">Loading topology...</div>
							)}
							{sites.length > 0 && (
								<div className="mapstage-chips">
									{sites.map((s) => (
										<button
											key={s.key}
											type="button"
											className={siteFilter === s.key ? "site-chip on" : "site-chip"}
											onClick={() => handleSelectSite(s)}
										>
											<i className={s.st} aria-hidden="true" />
											<span>{s.city}</span>
											<small>{s.runners.length}</small>
										</button>
									))}
								</div>
							)}
						</div>
					</div>
				)}
			</section>

			{selectedRunner && (
				<section className="sheet fleet-inspector" aria-label={`Inspect ${selectedRunner.name}`}>
					<header className="finsp-head">
						<div className="flex items-center gap-3">
							{selectedRunner.icon && (
								<RunnerIcon icon={selectedRunner.icon} className="rricon rrname" />
							)}
							<div>
								<h2>{selectedRunner.name}</h2>
								<p>
									{selectedRunner.cpus} cores - {selectedRunner.arch}
									{selectedRunner.executor ? ` - ${selectedRunner.executor}` : ""}
									{selectedRunner.hostname ? ` - ${selectedRunner.hostname}` : ""}
									{selectedRunner.geo_city ? ` - ${selectedRunner.geo_city}` : ""}
									{` - ${selectedRunner.version || "dev"}`}
									{(selectedRunner.egress_24h_bytes ?? 0) > 0
										? ` - 24h egress ${bytes(selectedRunner.egress_24h_bytes)}`
										: ""}
									{` - seen ${relTime(selectedRunner.last_heartbeat_at)}`}
									{selectedRunner.draining || selectedRunner.status === "draining"
										? ` - ${drainingSummary(selectedRunner, now)}`
										: ""}
								</p>
							</div>
						</div>
						<div className="acts">
							{canAdmin && (
								<>
									<button
										type="button"
										className="btn"
										disabled={drain.isPending}
										aria-pressed={selectedRunner.draining || selectedRunner.status === "draining"}
										onClick={() =>
											drain.mutate({ id: selectedRunner.id, draining: !selectedRunner.draining })
										}
									>
										{selectedRunner.draining ? <Play size={13} /> : <Pause size={13} />}
										{selectedRunner.draining ? "Undrain" : "Drain"}
									</button>
									<button
										type="button"
										className="btn"
										onClick={() =>
											setEnvEdit((g) => (g === selectedRunner.id ? null : selectedRunner.id))
										}
									>
										Env
									</button>
									<button
										type="button"
										className="btn"
										onClick={() =>
											setGeoEdit((g) => (g === selectedRunner.id ? null : selectedRunner.id))
										}
									>
										Location
									</button>
									<button
										type="button"
										className="btn"
										onClick={() =>
											setIconEdit((g) => (g === selectedRunner.id ? null : selectedRunner.id))
										}
									>
										Icon
									</button>
								</>
							)}
							<button
								type="button"
								className="icon-btn"
								aria-label="Close inspector"
								onClick={() => setSelectedId(null)}
							>
								<X size={16} />
							</button>
						</div>
					</header>

					<div className="finsp-jobs">
						{(selectedRunner.active_job_list ?? []).length > 0 ? (
							(selectedRunner.active_job_list ?? []).map((j) => (
								<Link
									key={j.id}
									to={`/runs/${j.run_id}?job=${encodeURIComponent(j.key)}`}
									className="finsp-job"
								>
									<Swatch kind={inferJobKind(j.job_key, j.name)} tone="live" size={14} />
									<div>
										<b>{j.name}</b>
										<small>
											{j.project_slug} - {j.workflow_name}
										</small>
									</div>
									<time>{activeElapsed(j, now)}</time>
								</Link>
							))
						) : (selectedRunner.active_jobs ?? 0) > 0 ? (
							<p className="fan-empty-inline">
								{selectedRunner.active_jobs} active job
								{selectedRunner.active_jobs === 1 ? "" : "s"} running.
							</p>
						) : (
							<p className="fan-empty-inline">
								No active jobs on this runner right now. Ready for matching work.
							</p>
						)}
					</div>
				</section>
			)}

			{enrolling && canAdmin && <EnrollCard onDone={() => setEnrolling(false)} />}

			{canAdmin && stale.length > 0 && !staleDismissed && (
				<section className="sheet stale-banner">
					<span>
						{stale.length} runner{stale.length === 1 ? "" : "s"} offline for over 7 days - probably
						safe to remove:
					</span>
					<div className="stale-chips">
						{stale.map((r) => (
							<button
								key={r.id}
								type="button"
								className="btn"
								title={`last seen ${relTime(r.last_heartbeat_at)}`}
								onClick={() => {
									if (confirmDel === r.id) {
										remove.mutate(r.id);
										setConfirmDel(null);
									} else setConfirmDel(r.id);
								}}
							>
								<Trash2 size={12} /> {confirmDel === r.id ? "confirm?" : r.name}
							</button>
						))}
					</div>
					<Button size="sm" variant="ghost" onClick={() => setStaleDismissed(true)}>
						Dismiss
					</Button>
				</section>
			)}

			<div className="filters fleet-filters">
				<div className="seg" role="tablist" aria-label="Filter runners">
					{(
						[
							["all", `All (${allRunners.length})`],
							["online", `Online (${allRunners.filter((r) => r.status === "online").length})`],
							["busy", `Busy (${allRunners.filter((r) => (r.active_jobs ?? 0) > 0).length})`],
							["issues", `Issues (${allRunners.filter(hasIssue).length})`],
						] as [FleetFilter, string][]
					).map(([key, label]) => (
						<button
							key={key}
							type="button"
							role="tab"
							aria-selected={filter === key}
							className={filter === key ? "on" : ""}
							onClick={() => setFilter(key)}
						>
							{label}
						</button>
					))}
				</div>
				<select
					aria-label="Sort runners"
					value={sort}
					onChange={(e) => setSort(e.target.value as FleetSort)}
				>
					<option value="name">Sort: Name</option>
					<option value="active">Sort: Active jobs</option>
					<option value="cpu">Sort: CPU load</option>
					<option value="disk">Sort: Disk usage</option>
					<option value="seen">Sort: Last seen</option>
				</select>
				<input
					className="find"
					placeholder="Filter name, label, host..."
					aria-label="Filter runners by name, label, or host"
					type="search"
					value={search}
					onChange={(e) => setSearch(e.target.value)}
				/>
				{(siteFilter || labelFilter) && (
					<button
						type="button"
						className="btn"
						onClick={() => {
							setSiteFilter(null);
							setLabelFilter(null);
						}}
					>
						Clear filters
					</button>
				)}
			</div>

			{topLabels.length > 0 && (
				<div className="label-strip" aria-label="Filter by label">
					{topLabels.map(([label, count]) => (
						<button
							key={label}
							type="button"
							className={labelFilter === label ? "lbl-chip on" : "lbl-chip"}
							onClick={() => setLabelFilter((cur) => (cur === label ? null : label))}
						>
							{label}
							<small>{count}</small>
						</button>
					))}
				</div>
			)}

			{isLoading ? (
				<Spinner />
			) : allRunners.length === 0 ? (
				<section className="sheet">
					<EmptyState
						icon={<Cpu size={19} />}
						title="No runners"
						hint="Start `just runner` (or the kern-runner binary) on any host with Docker to register one."
						action={
							<Button
								size="sm"
								variant="primary"
								onClick={() => setEnrolling(true)}
								disabled={!canAdmin}
								title={!canAdmin ? ADMIN_ONLY_TITLE : "Enroll a runner"}
							>
								<Plus size={12} /> Enroll runner
							</Button>
						}
					/>
				</section>
			) : (
				<div className="fleet-racks">
					{canAdmin && sel.size > 0 && (
						<div className="sheet bulk-bar">
							<span className="text-xs font-semibold">{sel.size} selected</span>
							<div className="acts">
								<Button
									size="sm"
									variant="ghost"
									disabled={bulk.isPending}
									onClick={() => bulk.mutate({ ids: [...sel], op: "drain" })}
								>
									Drain
								</Button>
								<Button
									size="sm"
									variant="ghost"
									disabled={bulk.isPending}
									onClick={() => bulk.mutate({ ids: [...sel], op: "undrain" })}
								>
									Undrain
								</Button>
								<Button
									size="sm"
									variant="ghost"
									disabled={bulk.isPending}
									title="Enable runner self-update for selected runners"
									onClick={() => bulk.mutate({ ids: [...sel], op: "update-on" })}
								>
									Self-update on
								</Button>
								<Button
									size="sm"
									variant="ghost"
									disabled={bulk.isPending}
									title="Disable runner self-update for selected runners"
									onClick={() => bulk.mutate({ ids: [...sel], op: "update-off" })}
								>
									Self-update off
								</Button>
								<Button
									size="sm"
									variant="danger"
									disabled={bulk.isPending}
									onClick={() => setBulkDeleteOpen(true)}
								>
									Delete
								</Button>
								<Button size="sm" variant="ghost" onClick={() => setSel(new Set())}>
									Clear
								</Button>
							</div>
						</div>
					)}

					{visible.length === 0 && (
						<section className="sheet">
							<p className="fan-empty-inline">No runners match this filter.</p>
						</section>
					)}

					{visible.map((r) => {
						const busy = (r.active_jobs ?? 0) > 0;
						const slots = Math.max(1, r.concurrency || 1, r.active_jobs ?? 0);
						const jobList = r.active_job_list ?? [];
						const cpu = r.cpu_percent != null ? Math.round(r.cpu_percent) : null;
						const mem =
							r.mem_used_bytes != null && r.memory_bytes > 0
								? Math.round((r.mem_used_bytes / r.memory_bytes) * 100)
								: null;
						const disk =
							r.disk_free_bytes != null && r.disk_bytes > 0
								? Math.max(0, Math.round(100 - (r.disk_free_bytes / r.disk_bytes) * 100))
								: null;
						const isDraining = r.draining || r.status === "draining";
						const statusClass =
							r.status === "offline"
								? "err"
								: isDraining || r.claims_paused || r.disk_alerted
									? "warn"
									: busy
										? "live"
										: "ok";
						const statusText = isDraining
							? drainingSummary(r, now)
							: r.claims_paused
								? `paused: ${r.claims_paused}`
								: busy
									? `${r.active_jobs} active`
									: r.status;
						const rowSkew = Boolean(
							r.version && fleet.versionSkew && latestVersion && r.version !== latestVersion,
						);
						const envCount = Object.keys(r.env ?? {}).length;
						const labels = r.labels ?? [];
						const missing = r.missing_tools ?? [];
						const hist = cpuHistory.current.get(r.id) ?? (cpu != null ? [cpu] : []);

						return (
							<article
								key={r.id}
								className={selectedId === r.id ? "rack-row selected" : "rack-row"}
							>
								<div className="rack-top">
									{canAdmin && (
										<input
											type="checkbox"
											aria-label={`Select ${r.name}`}
											checked={sel.has(r.id)}
											onChange={() => toggleSel(r.id)}
										/>
									)}
									<button
										type="button"
										className="rack-id"
										onClick={() => setSelectedId(selectedId === r.id ? null : r.id)}
									>
										{r.icon && <RunnerIcon icon={r.icon} className="rricon rrname" />}
										<div className="min-w-0">
											<div className="rack-title">
												<b>{r.name}</b>
												{r.executor && <span className="rpill">{r.executor}</span>}
												<span className={`rpill ${statusClass}`}>{statusText}</span>
											</div>
											<small>
												{r.cpus} cores - {r.arch}
												{r.hostname ? ` - ${r.hostname}` : ""}
												{r.geo_city ? ` - ${r.geo_city}` : ""}
												{` - ${r.version || "dev"}`}
												{(r.egress_24h_bytes ?? 0) > 0 &&
													` - 24h egress ${bytes(r.egress_24h_bytes)}`}
												{` - seen ${relTime(r.last_heartbeat_at)}`}
											</small>
										</div>
									</button>
									{canAdmin && (
										<div className="rack-acts">
											<button
												type="button"
												className="btn"
												disabled={drain.isPending}
												aria-pressed={r.draining || r.status === "draining"}
												onClick={() => drain.mutate({ id: r.id, draining: !r.draining })}
											>
												{r.draining ? <Play size={12} /> : <Pause size={12} />}
												{r.draining ? "Undrain" : "Drain"}
											</button>
											<div className="fleet-menu-wrap">
												<button
													type="button"
													className="icon-btn"
													aria-label={`More actions for ${r.name}`}
													aria-expanded={menuOpen === r.id}
													onClick={() => setMenuOpen((cur) => (cur === r.id ? null : r.id))}
												>
													<MoreHorizontal size={17} />
												</button>
												{menuOpen === r.id && (
													<div className="fleet-menu" role="menu">
														<button
															type="button"
															role="menuitem"
															onClick={() => {
																setIconEdit((g) => (g === r.id ? null : r.id));
																setMenuOpen(null);
															}}
														>
															<ImageIcon size={14} /> Runner icon
														</button>
														<button
															type="button"
															role="menuitem"
															onClick={() => {
																setGeoEdit((g) => (g === r.id ? null : r.id));
																setMenuOpen(null);
															}}
														>
															<Pencil size={14} /> Location
														</button>
														<button
															type="button"
															role="menuitem"
															onClick={() => {
																setEnvEdit((g) => (g === r.id ? null : r.id));
																setMenuOpen(null);
															}}
														>
															<Terminal size={14} /> Env overrides ({envCount})
														</button>
														<button
															type="button"
															role="menuitem"
															disabled={setUpdate.isPending}
															onClick={() => {
																setUpdate.mutate({ id: r.id, on: !r.auto_update });
																setMenuOpen(null);
															}}
														>
															<RefreshCw size={14} /> Auto-update: {r.auto_update ? "on" : "off"}
														</button>
														<button
															type="button"
															role="menuitem"
															disabled={setWake.isPending}
															onClick={() => {
																setWake.mutate({ id: r.id, on: !r.wake_on_demand });
																setMenuOpen(null);
															}}
														>
															<Zap size={14} /> Wake on demand: {r.wake_on_demand ? "on" : "off"}
														</button>
														<button
															type="button"
															role="menuitem"
															className="danger"
															disabled={remove.isPending}
															onClick={() => {
																if (confirmDel === r.id) {
																	remove.mutate(r.id);
																	setConfirmDel(null);
																	setMenuOpen(null);
																} else {
																	setConfirmDel(r.id);
																}
															}}
														>
															<Trash2 size={14} />{" "}
															{confirmDel === r.id ? "Confirm delete?" : "Delete runner"}
														</button>
													</div>
												)}
											</div>
										</div>
									)}{" "}
								</div>

								<div className="rack-body">
									<div className="slot-grid" aria-label={`Slots on ${r.name}`}>
										{Array.from({ length: Math.min(12, slots) }, (_, i) => {
											const job = jobList[i];
											if (job) {
												return (
													<Link
														key={job.id}
														to={`/runs/${job.run_id}?job=${encodeURIComponent(job.key)}`}
														className="slot-card busy"
													>
														<Swatch
															kind={inferJobKind(job.job_key, job.name)}
															tone="live"
															size={13}
														/>
														<span className="slot-card-txt">
															<b>{job.name}</b>
															<small>{job.project_slug}</small>
														</span>
														<time>{activeElapsed(job, now)}</time>
													</Link>
												);
											}
											if (i < (r.active_jobs ?? 0)) {
												return (
													<div key={`busy-${i}`} className="slot-card busy">
														<span className="slot-dot-live" aria-hidden="true" />
														<span className="slot-card-txt">
															<b>Running job</b>
															<small>slot {i + 1}</small>
														</span>
													</div>
												);
											}
											return (
												<div
													key={`open-${i}`}
													className={r.status === "offline" ? "slot-card off" : "slot-card open"}
												>
													<span>{r.status === "offline" ? "offline" : "ready"}</span>
												</div>
											);
										})}
									</div>

									<div className="rack-vitals">
										<div className="cpu-meter">
											<Meter label="cpu" pct={cpu} sub={cpu != null ? "" : "idle"} />
											<CpuSparkline values={hist} />
										</div>
										<Meter
											label="mem"
											pct={mem}
											sub={r.memory_bytes > 0 ? bytes(r.memory_bytes) : ""}
										/>
										<Meter
											label="disk"
											pct={disk}
											warnAt={70}
											errAt={85}
											sub={r.disk_free_bytes != null ? `${bytes(r.disk_free_bytes)} free` : ""}
										/>
									</div>
								</div>

								{(labels.length > 0 ||
									envCount > 0 ||
									missing.length > 0 ||
									rowSkew ||
									r.disk_alerted) && (
									<div className="rack-foot">
										{labels.map((l) => (
											<button
												key={l}
												type="button"
												className={labelFilter === l ? "lbl-chip on" : "lbl-chip"}
												onClick={() => setLabelFilter((cur) => (cur === l ? null : l))}
											>
												{l}
											</button>
										))}
										{envCount > 0 && (
											<span className="rpill ok">
												{envCount} env override{envCount === 1 ? "" : "s"}
											</span>
										)}
										{r.disk_alerted && (
											<span className="rpill err">
												<AlertTriangle size={11} /> low disk alert
											</span>
										)}
										{missing.length > 0 && (
											<span
												className="rpill warn"
												title={`Host toolset drift - missing on PATH: ${missing.join(", ")}`}
											>
												<AlertTriangle size={11} /> missing tools: {missing.join(", ")}
											</span>
										)}
										{rowSkew && (
											<span
												className="rpill warn"
												title={`Version skew: runner is ${r.version}; latest online runner is ${latestVersion}`}
											>
												version skew: {r.version}
											</span>
										)}
									</div>
								)}

								{canAdmin && geoEdit === r.id && (
									<GeoEditor runner={r} onDone={() => setGeoEdit(null)} />
								)}
								{canAdmin && envEdit === r.id && (
									<EnvEditor runner={r} onDone={() => setEnvEdit(null)} />
								)}
								{canAdmin && iconEdit === r.id && (
									<div className="rack-editor">
										<IconEditor runner={r} onDone={() => setIconEdit(null)} />
									</div>
								)}
							</article>
						);
					})}
				</div>
			)}
			{bulkDeleteOpen && canAdmin && (
				<Dialog title="Delete selected runners" onClose={() => setBulkDeleteOpen(false)}>
					<p className="mb-3 text-xs text-[var(--dim)]">
						Delete {sel.size} selected runner{sel.size === 1 ? "" : "s"}? Their registrations are
						removed and they stop claiming new work.
					</p>
					<div className="flex items-center gap-2">
						<Button
							variant="danger"
							size="sm"
							disabled={bulk.isPending}
							onClick={() => bulk.mutate({ ids: [...sel], op: "delete" })}
						>
							{bulk.isPending ? "Deleting..." : "Delete runners"}
						</Button>
						<Button variant="ghost" size="sm" onClick={() => setBulkDeleteOpen(false)}>
							Cancel
						</Button>
					</div>
				</Dialog>
			)}
		</div>
	);
}

function CpuSparkline({ values }: { values: number[] }) {
	if (values.length < 2) return null;
	const W = 72;
	const H = 18;
	const pts = values
		.map((v, i) => {
			const x = (i / Math.max(1, values.length - 1)) * W;
			const y = H - 2 - (Math.max(0, Math.min(100, v)) / 100) * (H - 4);
			return `${x.toFixed(1)},${y.toFixed(1)}`;
		})
		.join(" ");
	return (
		<svg className="cpu-spark" width={W} height={H} viewBox={`0 0 ${W} ${H}`} aria-hidden="true">
			<polyline points={pts} fill="none" stroke="currentColor" strokeWidth="1.5" />
		</svg>
	);
}

function EnrollCard({ onDone }: { onDone: () => void }) {
	const [minted, setMinted] = useState<{
		token: string;
		name: string;
		autoUpdate: boolean;
	} | null>(null);
	const [autoUpdate, setAutoUpdate] = useState(true);
	const [envDraft, setEnvDraft] = useState("");
	const mint = useMutation({
		mutationFn: async (body: {
			name: string;
			ttl_minutes: number;
			config?: { auto_update?: boolean; env?: Record<string, string> };
		}) => unwrap(await client.POST("/enroll-tokens", { body })),
		onSuccess: (res, body) =>
			setMinted({ token: res.token, name: body.name, autoUpdate: !!body.config?.auto_update }),
	});

	const parseEnv = (raw: string): Record<string, string> => {
		const env: Record<string, string> = {};
		for (const line of raw.split("\n")) {
			const t = line.trim();
			if (!t || t.startsWith("#")) continue;
			const eq = t.indexOf("=");
			if (eq > 0) env[t.slice(0, eq).trim()] = t.slice(eq + 1);
		}
		return env;
	};

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const env = parseEnv(envDraft);
		mint.mutate({
			name: String(fd.get("name")).trim() || "runner",
			ttl_minutes: parseInt(String(fd.get("ttl")), 10) || 60,
			config: {
				auto_update: autoUpdate,
				...(Object.keys(env).length > 0 ? { env } : {}),
			},
		});
	};

	const joinCmd = minted
		? `kern-runner join --control ${window.location.origin} --name ${minted.name} --token ${minted.token}`
		: "";
	const envFlags = envDraft
		.trim()
		.split("\n")
		.filter((l) => l.trim() && !l.trim().startsWith("#"))
		.map((l) => {
			const eq = l.indexOf("=");
			return eq > 0 ? `-e ${l.slice(0, eq).trim()}=${l.slice(eq + 1)}` : "";
		})
		.filter(Boolean)
		.join(" ");
	const dockerCmd = minted
		? `docker run -d --name kern-runner --restart always -e KERN_CONTROL_URL=${window.location.origin} -e KERN_RUNNER_JOIN_TOKEN=${minted.token} ${minted.autoUpdate ? "-e KERN_RUNNER_UPDATE=1 " : ""}-e KERN_WORK_ROOT=/opt/kern/work -e HOME=/root -e DOCKER_CONFIG=/opt/kern/work/home/.docker ${envFlags} -v /var/run/docker.sock:/var/run/docker.sock -v /opt/kern/work:/opt/kern/work -v /opt/kern/work/_cache:/kern/cache ghcr.io/dvorinka/kern-runner`
		: "";

	return (
		<section className="sheet enroll-sheet" aria-label="Enroll runner">
			{minted ? (
				<div className="p-5">
					<div className="mb-2 text-xs font-semibold text-[var(--ink)]">
						Enroll token minted - run this on the runner host before it expires:
					</div>
					<div className="mb-2 text-xs text-[var(--faint)]">Binary install:</div>
					<div className="copyline mb-3">
						<code>{joinCmd}</code>
						<CopyButton text={joinCmd} />
					</div>
					<div className="mb-2 text-xs text-[var(--faint)]">
						One container - registers, claims, self-updates:
					</div>
					<div className="copyline mb-3">
						<code>{dockerCmd}</code>
						<CopyButton text={dockerCmd} />
					</div>
					<Button size="sm" variant="ghost" onClick={onDone}>
						Done
					</Button>
				</div>
			) : (
				<form onSubmit={submit} className="flex flex-wrap items-center gap-3 p-5">
					<Input name="name" placeholder="runner name" required className="w-48" />
					<Input
						name="ttl"
						type="number"
						min={1}
						max={1440}
						placeholder="ttl minutes (60)"
						className="w-40"
					/>
					<label className="flex items-center gap-1.5 text-xs text-[var(--dim)]">
						<input
							type="checkbox"
							checked={autoUpdate}
							onChange={(e) => setAutoUpdate(e.target.checked)}
						/>
						auto-update
					</label>
					<Button type="submit" variant="primary" size="sm" disabled={mint.isPending}>
						Mint token
					</Button>
					<Button type="button" variant="ghost" size="sm" onClick={onDone}>
						Cancel
					</Button>
					{mint.error && <span className="text-xs text-[var(--err)]">{mint.error.message}</span>}
					<div className="w-full">
						<label className="mb-1 block text-[11px] text-[var(--faint)]">
							initial env overrides (KEY=VALUE per line - withheld from egress-restricted fork jobs)
						</label>
						<textarea
							className="w-full rounded-lg border border-[var(--line)] bg-[var(--well)] px-3 py-2 font-mono text-xs"
							rows={3}
							placeholder={"# e.g.\nNODE_ENV=production"}
							value={envDraft}
							onChange={(e) => setEnvDraft(e.target.value)}
						/>
					</div>
				</form>
			)}
		</section>
	);
}

function EnvEditor({ runner, onDone }: { runner: Runner; onDone: () => void }) {
	const qc = useQueryClient();
	const [draft, setDraft] = useState(() =>
		Object.entries(runner.env ?? {})
			.map(([k, v]) => `${k}=${v}`)
			.join("\n"),
	);
	const save = useMutation({
		mutationFn: async (env: Record<string, string>) =>
			unwrap(
				await client.PATCH("/runners/{id}", {
					params: { path: { id: runner.id } },
					body: { env },
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runners"] });
			onDone();
		},
	});
	const [formErr, setFormErr] = useState("");
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const env: Record<string, string> = {};
		let n = 0;
		for (const line of draft.split("\n")) {
			n++;
			const t = line.trim();
			if (!t || t.startsWith("#")) continue;
			const eq = t.indexOf("=");
			if (eq <= 0) {
				setFormErr(`line ${n}: expected KEY=value`);
				return;
			}
			env[t.slice(0, eq).trim()] = t.slice(eq + 1);
		}
		setFormErr("");
		save.mutate(env);
	};
	return (
		<div className="rack-editor">
			<form onSubmit={submit}>
				<textarea
					className="w-full rounded-lg border border-[var(--line)] bg-[var(--well)] px-3 py-2 font-mono text-xs"
					rows={Math.min(8, Math.max(3, draft.split("\n").length + 1))}
					placeholder={"KEY=VALUE - one per line\n# comments and blank lines ignored"}
					value={draft}
					onChange={(e) => setDraft(e.target.value)}
				/>
				<div className="mt-2 flex items-center gap-2">
					<Button type="submit" variant="primary" size="sm" disabled={save.isPending}>
						Save env
					</Button>
					<Button type="button" variant="ghost" size="sm" onClick={onDone}>
						Cancel
					</Button>
					{formErr && <span className="text-xs text-[var(--err)]">{formErr}</span>}
					{save.error && <span className="text-xs text-[var(--err)]">{save.error.message}</span>}
				</div>
			</form>
		</div>
	);
}

function GeoEditor({ runner, onDone }: { runner: Runner; onDone: () => void }) {
	const qc = useQueryClient();
	const [lat, setLat] = useState(runner.geo_lat?.toString() ?? "");
	const [lng, setLng] = useState(runner.geo_lng?.toString() ?? "");
	const [city, setCity] = useState(runner.geo_city ?? "");
	const [country, setCountry] = useState(runner.geo_country ?? "");
	const revTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

	const geoLat = parseFloat(lat);
	const geoLng = parseFloat(lng);

	const onPick = (la: number, ln: number) => {
		setLat(la.toString());
		setLng(ln.toString());
		if (revTimer.current) clearTimeout(revTimer.current);
		revTimer.current = setTimeout(() => {
			void (async () => {
				try {
					const j = unwrap(
						await client.GET("/geo/reverse", { params: { query: { lat: la, lon: ln } } }),
					);
					const a = j.address ?? {};
					setCity(a.city ?? a.town ?? a.village ?? a.municipality ?? a.county ?? a.state ?? "");
					setCountry(a.country ?? "");
				} catch {
					// offline or rate-limited
				}
			})();
		}, 400);
	};

	const save = useMutation({
		mutationFn: async (body: {
			lat?: number;
			lng?: number;
			city?: string;
			country?: string;
			auto?: boolean;
		}) =>
			unwrap(
				await client.PATCH("/runners/{id}/geo", {
					params: { path: { id: runner.id } },
					body,
				}),
			),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["runners"] });
			qc.invalidateQueries({ queryKey: ["fleetmap"] });
			onDone();
		},
	});

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		if (Number.isNaN(geoLat) || Number.isNaN(geoLng)) return;
		save.mutate({ lat: geoLat, lng: geoLng, city: city.trim(), country: country.trim() });
	};

	return (
		<div className="rack-editor geopanel">
			<Suspense fallback={<div className="mapstage-empty">Loading map...</div>}>
				<GeoPicker
					lat={Number.isNaN(geoLat) ? null : geoLat}
					lng={Number.isNaN(geoLng) ? null : geoLng}
					onPick={onPick}
				/>
			</Suspense>
			<form onSubmit={submit} className="mt-2 flex flex-wrap items-center gap-2">
				<Input
					name="lat"
					placeholder="lat"
					value={lat}
					onChange={(e) => setLat(e.target.value)}
					className="w-24"
					required
				/>
				<Input
					name="lng"
					placeholder="lng"
					value={lng}
					onChange={(e) => setLng(e.target.value)}
					className="w-24"
					required
				/>
				<Input
					name="city"
					placeholder="city"
					value={city}
					onChange={(e) => setCity(e.target.value)}
					className="w-32"
				/>
				<Input
					name="country"
					placeholder="country"
					value={country}
					onChange={(e) => setCountry(e.target.value)}
					className="w-28"
				/>
				<Button type="submit" variant="primary" size="sm" disabled={save.isPending}>
					Save
				</Button>
				<Button
					type="button"
					size="sm"
					title="re-resolve from the runner's egress IP"
					disabled={save.isPending}
					onClick={() => save.mutate({ auto: true })}
				>
					<LocateFixed size={13} /> Auto
				</Button>
				<Button type="button" size="sm" variant="ghost" onClick={onDone}>
					Cancel
				</Button>
				{save.error && <span className="text-xs text-[var(--err)]">{save.error.message}</span>}
				<span className="text-[10px] text-[var(--faint)]">
					{runner.geo_source === "auto" && runner.geo_ip
						? `auto via ${runner.geo_ip}`
						: "click the map or type coordinates - city/country fill in automatically"}
				</span>
			</form>
		</div>
	);
}

const ICON_PRESETS = [
	"linux",
	"win",
	"mac",
	"docker",
	"cloud",
	"gpu",
	"arm",
	"bare",
	"edge",
	"ci",
	"lab",
	"eu",
	"us",
];

const RECENT_KEY = "kern.runner-icons";

function recentIcons(): string[] {
	try {
		const v = JSON.parse(localStorage.getItem(RECENT_KEY) ?? "[]");
		return Array.isArray(v) ? v.filter((x) => typeof x === "string").slice(0, 8) : [];
	} catch {
		return [];
	}
}

function pushRecentIcon(icon: string) {
	if (!icon || ICON_PRESETS.includes(icon)) return;
	const next = [icon, ...recentIcons().filter((x) => x !== icon)].slice(0, 8);
	try {
		localStorage.setItem(RECENT_KEY, JSON.stringify(next));
	} catch {
		// storage unavailable
	}
}

function iconInputError(v: string): string | null {
	if (v.includes("://") && !/^https?:\/\//i.test(v)) return "image URLs must be http(s)";
	if (v.length > 500) return "max 500 chars";
	return null;
}

function IconEditor({ runner, onDone }: { runner: Runner; onDone: () => void }) {
	const qc = useQueryClient();
	const [draft, setDraft] = useState(runner.icon);
	const [inputErr, setInputErr] = useState<string | null>(null);
	const recents = recentIcons().filter((x) => !ICON_PRESETS.includes(x));
	const save = useMutation({
		mutationFn: async (icon: string) =>
			unwrap(
				await client.PATCH("/runners/{id}", {
					params: { path: { id: runner.id } },
					body: { icon },
				}),
			),
		onSuccess: (_res, icon) => {
			pushRecentIcon(icon);
			qc.invalidateQueries({ queryKey: ["runners"] });
			onDone();
		},
	});
	const apply = (icon: string) => {
		const err = iconInputError(icon);
		setInputErr(err);
		if (!err) save.mutate(icon);
	};
	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		apply(draft.trim());
	};
	return (
		<div>
			<div className="flex flex-wrap items-center gap-1.5">
				<span className="text-[11px] text-[var(--faint)]">tags</span>
				{[...recents, ...ICON_PRESETS].map((g, i) => (
					<button
						key={`${g}-${i}`}
						type="button"
						className={cn("lbl-chip", draft === g && "on")}
						onClick={() => setDraft(g)}
					>
						{g}
					</button>
				))}
			</div>
			<form onSubmit={submit} className="mt-2 flex flex-wrap items-center gap-2">
				<span className="text-[11px] text-[var(--faint)]">preview</span>
				<RunnerIcon icon={draft} className="rricon rrname" />
				<b className="text-xs">{runner.name}</b>
				<Input
					name="icon"
					placeholder="short badge or https:// image URL"
					value={draft}
					onChange={(e) => {
						setDraft(e.target.value);
						setInputErr(iconInputError(e.target.value.trim()));
					}}
					className="w-64"
				/>
				<Button type="submit" variant="primary" size="sm" disabled={save.isPending || !!inputErr}>
					Save
				</Button>
				<Button
					type="button"
					size="sm"
					variant="ghost"
					disabled={save.isPending || !runner.icon}
					onClick={() => save.mutate("")}
				>
					Clear
				</Button>
				<Button type="button" size="sm" variant="ghost" onClick={onDone}>
					Cancel
				</Button>
				{(inputErr || save.error) && (
					<span className="text-xs text-[var(--err)]">{inputErr ?? save.error?.message}</span>
				)}
			</form>
		</div>
	);
}

function Meter({
	label,
	pct,
	sub,
	warnAt = 70,
	errAt = 85,
}: {
	label: string;
	pct: number | null;
	sub: string;
	warnAt?: number;
	errAt?: number;
}) {
	const barColor =
		pct == null
			? "transparent"
			: pct >= errAt
				? "var(--fail)"
				: pct >= warnAt
					? "var(--hold)"
					: "var(--ink)";
	return (
		<span
			className="flex items-center gap-2 text-[11px] leading-4 text-[var(--dim)]"
			role="meter"
			aria-label={`${label} usage`}
			aria-valuenow={pct != null ? Math.round(pct) : undefined}
			aria-valuemin={0}
			aria-valuemax={100}
		>
			<span
				className="w-7 text-[10px] uppercase tracking-wider text-[var(--faint)]"
				aria-hidden="true"
			>
				{label}
			</span>
			<span className="h-1.5 w-20 overflow-hidden rounded-full bg-[var(--line)]" aria-hidden="true">
				{pct != null && (
					<span
						className="meter-fill block h-1.5 rounded-full transition-[width] duration-200"
						style={{
							width: `${Math.min(100, Math.max(3, pct))}%`,
							background: barColor,
						}}
					/>
				)}
			</span>
			<span className="min-w-[68px] truncate font-mono text-[10.5px]" aria-hidden="true">
				{pct != null ? `${Math.round(pct)}%` : "-"}
				{sub ? <span className="text-[var(--faint)]"> {sub}</span> : ""}
			</span>
		</span>
	);
}
