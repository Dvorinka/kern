import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import { Link, useOutletContext, useSearchParams } from "react-router-dom";
import { Plus, X } from "lucide-react";
import { ADMIN_ONLY_TITLE } from "../lib/access";
import { useAuth } from "../lib/auth";
import { client, unwrap } from "../lib/client";
import { fmtSecs } from "../lib/fan-adapter";
import { bytes, relTime } from "../lib/format";
import { runBulkRunnerAction, type BulkRunnerOp } from "../lib/runner-actions";
import type { ActiveJobSummary, Runner } from "../lib/types";
import type { ShellContext } from "../components/layout";
import { Dialog } from "../components/fan/dialog";
import { StateNode } from "../components/fan/marks";
import { hubPort, useWires, Wires, type Stroke } from "../components/fan/wires";
import { EditMachine } from "../components/fleet/edit-machine";
import { EnrollMachine } from "../components/fleet/enroll";
import { fleetSites, type Site } from "../components/fleet-sites";
import { Button, EmptyState, RunnerIcon, Spinner } from "../components/ui";

// The map carries 160 KB of coastline, so it loads on its own.
const FleetMap = lazy(() =>
	import("../components/fleetmap").then((m) => ({ default: m.FleetMap })),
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

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;
const isDraining = (r: Runner) => r.draining || r.status === "draining";

/** One line that says what this machine is doing, and whether that is fine. */
function machineState(r: Runner, now: number): { tone: "" | "bad" | "warn"; text: string } {
	const jobs = r.active_jobs ?? 0;
	if (r.status === "offline")
		return { tone: "bad", text: `Offline, last seen ${relTime(r.last_heartbeat_at)}` };
	if (isDraining(r)) {
		const reason = r.drain_reason ? ` (${r.drain_reason})` : "";
		if (jobs === 0) return { tone: "warn", text: `Takes no jobs${reason}` };
		const oldest = [...(r.active_job_list ?? [])].sort((a, b) =>
			(a.started_at ?? a.queued_at).localeCompare(b.started_at ?? b.queued_at),
		)[0];
		return {
			tone: "warn",
			text: `Stops after ${plural(jobs, "job")}${oldest ? `, oldest ${activeElapsed(oldest, now)}` : ""}${reason}`,
		};
	}
	if (r.claims_paused) return { tone: "warn", text: `Paused: ${r.claims_paused}` };
	if (r.disk_alerted) return { tone: "warn", text: "Disk is almost full" };
	if (r.missing_tools?.length)
		return { tone: "warn", text: `Missing ${r.missing_tools.join(", ")}` };
	return {
		tone: "",
		text: [`${r.cpus} cores`, `${r.os} ${r.arch}`, r.geo_city].filter(Boolean).join(", "),
	};
}

const hasIssue = (r: Runner) =>
	r.status === "offline" ||
	isDraining(r) ||
	Boolean(r.claims_paused) ||
	Boolean(r.disk_alerted) ||
	(r.missing_tools?.length ?? 0) > 0;

function newestRunnerVersion(runners: Runner[]): string | null {
	const versions = [...new Set(runners.map((r) => r.version).filter(Boolean))];
	if (versions.length === 0) return null;
	versions.sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
	return versions[versions.length - 1] ?? null;
}

export function RunnersPage() {
	const { canAdmin } = useAuth();
	const qc = useQueryClient();
	const { paused, pollMs } = useOutletContext<ShellContext>();
	const [params, setParams] = useSearchParams();
	const selectedId = params.get("runner");
	const [editing, setEditing] = useState<string | null>(null);
	const [filter, setFilter] = useState<FleetFilter>("all");
	const [sort, setSort] = useState<FleetSort>("name");
	const [labelFilter, setLabelFilter] = useState<string | null>(null);
	const [siteFilter, setSiteFilter] = useState<string | null>(null);
	const search = params.get("q") ?? "";
	const setParam = (k: string, v: string | null) =>
		setParams(
			(prev) => {
				const n = new URLSearchParams(prev);
				if (v) n.set(k, v);
				else n.delete(k);
				return n;
			},
			{ replace: true },
		);
	const [staleDismissed, setStaleDismissed] = useState(false);
	const [picking, setPicking] = useState(false);
	const [sel, setSel] = useState<Set<string>>(new Set());
	const [bulkDeleteOpen, setBulkDeleteOpen] = useState(false);
	const [drainAllArmed, setDrainAllArmed] = useState(false);
	const [now, setNow] = useState(() => Date.now());

	const { data, isLoading, error } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(5000),
	});
	const { data: mapData } = useQuery({
		queryKey: ["fleetmap"],
		queryFn: async () => unwrap(await client.GET("/instance/map")),
		refetchInterval: pollMs(10_000),
	});

	const allRunners = useMemo(() => data?.runners ?? [], [data]);
	const latestVersion = useMemo(() => newestRunnerVersion(allRunners), [allRunners]);
	const onlineAccepting = useMemo(
		() => allRunners.filter((r) => r.status === "online" && !r.draining),
		[allRunners],
	);
	const remainingAccepting = useMemo(
		() => onlineAccepting.filter((r) => !sel.has(r.id)).length,
		[onlineAccepting, sel],
	);
	const selectedAccepting = useMemo(
		() => onlineAccepting.filter((r) => sel.has(r.id)).length,
		[onlineAccepting, sel],
	);
	const drainsWholePool = selectedAccepting > 0 && remainingAccepting === 0;

	useEffect(() => {
		if (paused) return;
		const hasActive = allRunners.some((r) => (r.active_jobs ?? 0) > 0);
		if (!hasActive) return;
		const t = setInterval(() => setNow(Date.now()), 1000);
		return () => clearInterval(t);
	}, [allRunners, paused]);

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
	const bulk = useMutation({
		mutationFn: async (v: { ids: string[]; op: BulkRunnerOp }) => {
			await Promise.all(v.ids.map((id) => runBulkRunnerAction(id, v.op)));
		},
		onSuccess: () => {
			setSel(new Set());
			setPicking(false);
			setBulkDeleteOpen(false);
			setDrainAllArmed(false);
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

	const fleet = useMemo(() => {
		let online = 0;
		let activeJobs = 0;
		let totalSlots = 0;
		const versions = new Set<string>();
		for (const r of allRunners) {
			if (r.version) versions.add(r.version);
			if (r.status === "online" || r.status === "draining") {
				online++;
				totalSlots += Math.max(1, r.concurrency || 1);
			}
			activeJobs += r.active_jobs ?? 0;
		}
		const freeSlots = Math.max(0, totalSlots - activeJobs);
		return {
			online,
			totalSlots,
			freeSlots,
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
		return [...counts.entries()].sort((a, b) => b[1] - a[1]);
	}, [allRunners]);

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

	const enrolling = params.has("enroll") && canAdmin;
	const edited = allRunners.find((r) => r.id === editing);
	const offline = allRunners.filter((r) => r.status === "offline").length;

	const selectSite = (site: Site) => {
		const on = siteFilter !== site.key;
		setSiteFilter(on ? site.key : null);
		if (on) setParam("runner", site.runners[0]?.id ?? null);
	};

	const [ref, strokes] = useWires<HTMLElement>((at, box) => {
		const hubEl = box.querySelector(".hub");
		if (!hubEl || !hubEl.clientWidth) return [];
		const hub = at(hubEl);
		return visible.flatMap((r, i): Stroke[] => {
			const el = box.querySelector(`[data-machine="${r.id}"]`);
			if (!el) return [];
			const [x, y] = at(el);
			if (r.status === "offline") return [{ key: r.id, d: `M${x - 44} ${y}H${x}` }];
			const p = hubPort(hub, i, visible.length, 1, 1.9);
			const turn = Math.min(130, (x - p.x) * 0.5);
			const live = (r.active_jobs ?? 0) > 0;
			return [
				{
					key: r.id,
					d: `M${p.x} ${p.y}C${p.x + turn * 0.7} ${p.y + p.lean * turn * 0.7} ${x - turn} ${y} ${x} ${y}`,
					tone: live ? "live" : undefined,
					moving: live,
				},
			];
		});
	});

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Fleet</h1>
					{fleet.totalSlots > 0 && (
						<p>
							{fleet.freeSlots > 0
								? `${plural(fleet.freeSlots, "slot")} free for new jobs.`
								: "Every slot is busy. New jobs wait."}
							{offline > 0 && ` ${plural(offline, "machine")} offline.`}
						</p>
					)}
				</div>
				<div className="pha">
					<Button
						variant="primary"
						onClick={() => setParam("enroll", "1")}
						disabled={!canAdmin}
						title={canAdmin ? undefined : ADMIN_ONLY_TITLE}
					>
						Add a machine
					</Button>
				</div>
			</header>
			{(error ?? drain.error) && (
				<p className="form-err" role="alert">
					{(error ?? drain.error)!.message}
				</p>
			)}
			{allRunners.length > 0 && (
				<div className="filters">
					<div className="chips" role="group" aria-label="State">
						{(
							[
								["all", "All", allRunners.length],
								["online", "Online", allRunners.filter((r) => r.status === "online").length],
								["busy", "Busy", allRunners.filter((r) => (r.active_jobs ?? 0) > 0).length],
								["issues", "With a problem", allRunners.filter(hasIssue).length],
							] as [FleetFilter, string, number][]
						).map(([key, label, n]) => (
							<button
								key={key}
								type="button"
								className="chip"
								aria-pressed={filter === key}
								onClick={() => setFilter(key)}
							>
								{label} <em>{n}</em>
							</button>
						))}
					</div>
					<input
						className="fld up"
						type="search"
						placeholder="Name, label or host"
						aria-label="Search machines"
						value={search}
						onChange={(e) => setParam("q", e.target.value)}
					/>
					<select
						className="fld up"
						aria-label="Sort machines"
						value={sort}
						onChange={(e) => setSort(e.target.value as FleetSort)}
					>
						<option value="name">By name</option>
						<option value="active">Busiest first</option>
						<option value="cpu">Highest CPU first</option>
						<option value="disk">Fullest disk first</option>
						<option value="seen">Last seen first</option>
					</select>
					{topLabels.length > 0 && (
						<select
							className="fld up"
							aria-label="Label"
							value={labelFilter ?? ""}
							onChange={(e) => setLabelFilter(e.target.value || null)}
						>
							<option value="">Every label</option>
							{topLabels.map(([l, n]) => (
								<option key={l} value={l}>
									{l} ({n})
								</option>
							))}
						</select>
					)}
					{siteFilter && (
						<button type="button" className="chip" onClick={() => setSiteFilter(null)}>
							{sites.find((s) => s.key === siteFilter)?.city}
							<X size={15} aria-hidden="true" />
						</button>
					)}
					{canAdmin && (
						<button
							type="button"
							className="chip pick-toggle"
							aria-pressed={picking}
							onClick={() => {
								setPicking((p) => !p);
								setSel(new Set());
							}}
						>
							Select several
						</button>
					)}
				</div>
			)}

			{canAdmin && stale.length > 0 && !staleDismissed && (
				<section className="note" aria-label="Machines that are gone">
					<p>
						<b>
							{stale.length === 1
								? `${stale[0]!.name} has`
								: `${plural(stale.length, "machine")} have`}{" "}
							been offline for over a week.
						</b>{" "}
						{stale.length > 1 && stale.map((r) => r.name).join(", ")}
					</p>
					<div className="acts">
						<Button
							disabled={bulk.isPending}
							onClick={() => {
								setSel(new Set(stale.map((r) => r.id)));
								setBulkDeleteOpen(true);
							}}
						>
							Remove {stale.length === 1 ? "it" : "them"}
						</Button>
						<Button onClick={() => setStaleDismissed(true)}>Keep</Button>
					</div>
				</section>
			)}
			{canAdmin && picking && (
				<section className="note" aria-label="Selected machines">
					<p>
						<b>{sel.size === 0 ? "Pick the machines to change" : `${sel.size} selected`}</b>
					</p>
					{drainsWholePool && (
						<p className="warn-text">
							{drainAllArmed
								? `This leaves 0 online runners accepting jobs. Click again to confirm.`
								: `Draining the selected machines leaves 0 online runners accepting jobs. New runs will queue until one is undrained.`}
						</p>
					)}
					<div className="acts">
						{(
							[
								["drain", "Stop taking jobs"],
								["undrain", "Take jobs"],
								["update-on", "Turn updates on"],
								["update-off", "Turn updates off"],
							] as [BulkRunnerOp, string][]
						).map(([op, label]) => (
							<Button
								key={op}
								disabled={bulk.isPending || sel.size === 0}
								onClick={() => {
									if (op === "drain" && drainsWholePool && !drainAllArmed) {
										setDrainAllArmed(true);
										return;
									}
									bulk.mutate({ ids: [...sel], op });
								}}
							>
								{op === "drain" && drainsWholePool && drainAllArmed
									? "Drain the whole pool anyway"
									: label}
							</Button>
						))}
						<Button
							variant="danger"
							disabled={bulk.isPending || sel.size === 0}
							onClick={() => setBulkDeleteOpen(true)}
						>
							Remove
						</Button>
					</div>
				</section>
			)}

			{isLoading ? (
				<Spinner />
			) : allRunners.length === 0 ? (
				!error && (
					<EmptyState
						title="Add your first machine"
						hint="Any Linux, macOS or Windows computer can run your jobs. You get one command to paste on it."
					/>
				)
			) : visible.length === 0 ? (
				<EmptyState
					title="No machine matches"
					action={
						<Button
							className="up"
							onClick={() => {
								setFilter("all");
								setLabelFilter(null);
								setSiteFilter(null);
								setParam("q", null);
							}}
						>
							Clear filters
						</Button>
					}
				/>
			) : (
				<section className="fl" ref={ref} aria-label="Machines">
					<Wires strokes={strokes} />
					<div className="hub">
						<b>
							{fleet.totalSlots - fleet.freeSlots}
							<span>/{fleet.totalSlots}</span>
						</b>
						<small>slots busy</small>
					</div>
					<div className="mc-list">
						{visible.map((r) => (
							<Machine
								key={r.id}
								runner={r}
								now={now}
								open={r.id === selectedId}
								onToggle={() => setParam("runner", r.id === selectedId ? null : r.id)}
								picked={picking ? sel.has(r.id) : undefined}
								onPick={() => toggleSel(r.id)}
								newest={fleet.versionSkew ? latestVersion : null}
								onLabel={setLabelFilter}
								actions={
									canAdmin && (
										<>
											<Button
												disabled={drain.isPending}
												onClick={() => drain.mutate({ id: r.id, draining: !isDraining(r) })}
											>
												{isDraining(r) ? "Take jobs again" : "Stop taking jobs"}
											</Button>
											<Button onClick={() => setEditing(r.id)} aria-label={`Edit ${r.name}`}>
												Edit
											</Button>
										</>
									)
								}
							/>
						))}
						{canAdmin && (
							<button type="button" className="mc-add" onClick={() => setParam("enroll", "1")}>
								<span className="nd off">
									<Plus aria-hidden="true" />
								</span>
								<span>
									<b>Add a machine</b>
									<small>One command on Linux, macOS or Windows</small>
								</span>
							</button>
						)}
					</div>
				</section>
			)}

			{allRunners.length > 0 && mapData && (
				<section aria-label="Map" className="fl-map">
					<h2 className="sec">Where they are</h2>
					{!mapData.geo_enabled &&
					!mapData.control &&
					!mapData.runners.some((r) => r.lat != null && r.lng != null) ? (
						<div className="map-off" data-testid="location-off">
							<b>Location off</b>
							<p>
								Automatic GeoIP is disabled. Machines stay unplaced until you set KERN_GEOIP_URL or
								KERN_GEOIP_MMDB, or place them under Edit.
							</p>
						</div>
					) : (
						<Suspense fallback={<div className="map" />}>
							<FleetMap data={mapData} activeSiteKey={siteFilter} onSelectSite={selectSite} />
						</Suspense>
					)}
				</section>
			)}

			{enrolling && (
				<Dialog title="Add a machine" onClose={() => setParam("enroll", null)}>
					<EnrollMachine onDone={() => setParam("enroll", null)} />
				</Dialog>
			)}
			{edited && canAdmin && (
				<EditMachine
					runner={edited}
					geoEnabled={Boolean(mapData?.geo_enabled)}
					geocodeEnabled={Boolean(mapData?.geocode_enabled)}
					onDone={() => setEditing(null)}
				/>
			)}
			{bulkDeleteOpen && canAdmin && (
				<Dialog
					title={`Remove ${plural(sel.size, "machine")}?`}
					onClose={() => setBulkDeleteOpen(false)}
				>
					<p>
						{allRunners
							.filter((r) => sel.has(r.id))
							.map((r) => r.name)
							.join(", ")}
						. They stop taking jobs and have to be added again to come back.
					</p>
					{bulk.error && (
						<p className="form-err" role="alert">
							{bulk.error.message}
						</p>
					)}
					<div className="acts dialog-acts">
						<Button
							variant="danger"
							disabled={bulk.isPending}
							onClick={() => bulk.mutate({ ids: [...sel], op: "delete" })}
						>
							{bulk.isPending ? "Removing..." : `Remove ${plural(sel.size, "machine")}`}
						</Button>
						<Button onClick={() => setBulkDeleteOpen(false)}>Keep them</Button>
					</div>
				</Dialog>
			)}
		</div>
	);
}

// A link to one machine (?runner=id) lands on it.
const scrollTo = (el: HTMLElement | null) => el?.scrollIntoView({ block: "nearest" });

function Machine({
	runner: r,
	now,
	open,
	onToggle,
	picked,
	onPick,
	newest,
	onLabel,
	actions,
}: {
	runner: Runner;
	now: number;
	open: boolean;
	onToggle: () => void;
	/** Undefined unless machines are being selected. */
	picked?: boolean;
	onPick: () => void;
	/** The newest version in the fleet, when machines differ. */
	newest: string | null;
	onLabel: (label: string) => void;
	actions: React.ReactNode;
}) {
	const busy = r.active_jobs ?? 0;
	const slots = Math.max(1, r.concurrency || 1, busy);
	const jobs = r.active_job_list ?? [];
	const state = machineState(r, now);
	const off = r.status === "offline";
	const cpu = !off && r.cpu_percent != null ? Math.round(r.cpu_percent) : null;
	const mem =
		!off && r.mem_used_bytes != null && r.memory_bytes > 0
			? Math.round((r.mem_used_bytes / r.memory_bytes) * 100)
			: null;
	const disk = runnerDiskPct(r);
	const env = Object.keys(r.env ?? {});
	const updateLine =
		r.update_state || r.update_target_version
			? `${r.update_state || "update"}${r.update_target_version ? ` -> ${r.update_target_version}` : ""}${r.update_error ? ` (${r.update_error})` : ""}`
			: "";
	const facts: [string, string][] = [
		["Host", r.hostname && r.hostname !== r.name ? r.hostname : ""],
		["Place", r.geo_city ?? ""],
		["Runs jobs in", r.executor === "host" ? "the host itself" : (r.executor ?? "")],
		["Free disk", r.disk_free_bytes != null ? bytes(r.disk_free_bytes) : ""],
		["Sent today", (r.egress_24h_bytes ?? 0) > 0 ? bytes(r.egress_24h_bytes) : ""],
		[
			"Version",
			`${r.version || "dev"}${newest && r.version && r.version !== newest ? `, behind ${newest}` : ""}`,
		],
		["Draining", r.draining ? r.drain_reason || "manual" : ""],
		["Self-update", updateLine],
		["Variables", env.join(", ")],
		["Last seen", off ? "" : relTime(r.last_heartbeat_at)],
	];
	return (
		<article
			className={open ? "mc open" : "mc"}
			data-wire
			aria-label={r.name}
			ref={open ? scrollTo : undefined}
		>
			<span className="mc-node" data-machine={r.id}>
				{picked === undefined ? (
					<StateNode
						state={off ? "queued" : state.tone ? "approval" : busy > 0 ? "live" : "done"}
						decorative
					/>
				) : (
					<input
						type="checkbox"
						aria-label={`Select ${r.name}`}
						checked={picked}
						onChange={onPick}
					/>
				)}
			</span>
			<button
				type="button"
				className="mc-head"
				aria-expanded={open}
				onClick={picked === undefined ? onToggle : onPick}
			>
				<span>
					<b>
						{r.name}
						{r.icon && <RunnerIcon icon={r.icon} />}
					</b>
					<small className={state.tone}>{state.text}</small>
				</span>
				<Meter label="CPU" pct={cpu} />
				<Meter label="Memory" pct={mem} />
				<span className="rings" role="img" aria-label={`${busy} of ${slots} slots busy`}>
					{!off &&
						Array.from({ length: Math.min(12, slots) }, (_, i) => (
							<i key={i} className={i < busy ? "on" : undefined} />
						))}
				</span>
			</button>
			{open && (
				<div className="mc-more">
					{jobs.length > 0 && (
						<ul className="slots">
							{jobs.map((j) => (
								<li key={j.id}>
									<Link
										className="slot busy"
										to={`/runs/${j.run_id}?job=${encodeURIComponent(j.key)}`}
									>
										<i style={{ width: "100%" }} />
										<span>
											{j.name}, {j.project_slug}
										</span>
										<em>{activeElapsed(j, now)}</em>
									</Link>
								</li>
							))}
						</ul>
					)}
					{(r.labels?.length ?? 0) > 0 && (
						<div className="mc-labels">
							<span>Takes jobs for</span>
							{r.labels!.map((l) => (
								<button key={l} type="button" className="tag" onClick={() => onLabel(l)}>
									{l}
								</button>
							))}
						</div>
					)}
					<div className="facts">
						{disk >= 0 && (
							<span className={disk >= 85 ? "warn-text" : undefined}>
								Disk<b>{disk}% full</b>
							</span>
						)}
						{facts.map(
							([k, v]) =>
								v && (
									<span key={k}>
										{k}
										<b>{v}</b>
									</span>
								),
						)}
					</div>
					{r.missing_tools && r.missing_tools.length > 0 && (
						<p className="warn-text">
							Install {r.missing_tools.join(", ")} on this machine. Jobs that need them will fail.
						</p>
					)}
					{actions && <div className="acts">{actions}</div>}
				</div>
			)}
		</article>
	);
}

function Meter({ label, pct }: { label: string; pct: number | null }) {
	if (pct == null) return <span />;
	return (
		<span
			className="mt"
			role="meter"
			aria-label={label}
			aria-valuenow={pct}
			aria-valuemin={0}
			aria-valuemax={100}
		>
			<span>
				{label} <em>{pct}%</em>
			</span>
			<span className={pct >= 85 ? "meter hi" : "meter"}>
				<i style={{ width: `${Math.min(100, Math.max(6, pct))}%` }} />
			</span>
		</span>
	);
}
