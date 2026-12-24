import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent } from "react";
import { useNavigate } from "react-router-dom";
import { Minus, Plus, RotateCcw } from "lucide-react";
import type { FleetMapPin, FleetMapResponse } from "../lib/types";
import { WORLD_DOTS } from "../lib/world-dots";
import { WORLD_BORDERS_PATH, WORLD_GRATICULE_PATH, WORLD_LAND_PATH } from "../lib/world-land";
import { jobTint } from "./fingerprint";

// Dot-matrix world, rasterized from Natural Earth 110m land — the mockup's
// map verbatim. Equirectangular, cropped above 83°N and below 58°S.
const MW = 1200;
const MH = 470;
const LAT_T = 83;
const LAT_B = -58;
const VB = { x: 0, y: 0, w: MW, h: MH };
const ASPECT = MH / MW;
const MIN_W = 12;
const MAX_W = 1600;

// land/graticule paths live in a 1000×500 equirectangular canvas; our view
// crops lat 83..-58 of the same projection → affine map onto 1200×470.
const LAND_TF = "matrix(1.2 0 0 1.2 0 -23.3333333)";

const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v));

const LON = (l: number) => ((l + 180) / 360) * MW;
const LAT = (l: number) => ((LAT_T - l) / (LAT_T - LAT_B)) * MH;

// one <circle> per "1" cell — the same dot grid the mockup renders
const DOTS: { x: number; y: number }[] = [];
{
	const cols = WORLD_DOTS[0]!.length;
	const rows = WORLD_DOTS.length;
	const sp = MW / cols;
	const rp = MH / rows;
	WORLD_DOTS.forEach((row, ri) => {
		for (let c = 0; c < row.length; c++) {
			if (row[c] === "1") DOTS.push({ x: (c + 0.5) * sp, y: (ri + 0.5) * rp });
		}
	});
}

interface View {
	x: number;
	y: number;
	w: number;
	h: number;
}

// keep the viewBox honest: zoomed in it can sit anywhere inside the world,
// zoomed out the world stays centred rather than drifting into void.
const clampView = (v: View): View =>
	v.w >= MW
		? { ...v, x: (MW - v.w) / 2, y: (MH - v.h) / 2 }
		: { ...v, x: clamp(v.x, 0, MW - v.w), y: clamp(v.y, 0, MH - v.h) };

export interface Site {
	key: string;
	x: number;
	y: number;
	runners: FleetMapPin[];
	jobs: { runner_id: string; key: string; name: string }[];
	/** live = a job is running here, idle = reachable, off = every runner down */
	st: "live" | "idle" | "off";
	city: string;
	code: string;
}

// short site code like the mockup's hel/osl/fra — first three of the city
const siteCode = (city: string, fallback: string) =>
	(city.trim() || fallback).replace(/\s.*/, "").slice(0, 3).toLowerCase();

// runners sharing one egress resolve to one point — group them into a site.
// Exported so the overview can draw the same sites as chips under the map.
export function fleetSites(runners: FleetMapPin[]): Site[] {
	const cells = new Map<string, FleetMapPin[]>();
	for (const r of runners) {
		if (r.lat == null || r.lng == null) continue;
		const k = `${r.lat.toFixed(1)}|${r.lng.toFixed(1)}`;
		(cells.get(k) ?? cells.set(k, []).get(k)!).push(r);
	}
	return [...cells.entries()].map(([key, rs]) => {
		const lat = rs.reduce((a, r) => a + r.lat!, 0) / rs.length;
		const lng = rs.reduce((a, r) => a + r.lng!, 0) / rs.length;
		const jobs = rs.flatMap((r) => r.jobs);
		const st: Site["st"] = jobs.length
			? "live"
			: rs.some((r) => r.status === "online" || r.status === "draining")
				? "idle"
				: "off";
		return {
			key,
			x: LON(lng),
			y: LAT(lat),
			runners: rs,
			jobs,
			st,
			city: rs.find((r) => r.city)?.city ?? rs[0]!.name,
			code: siteCode(rs.find((r) => r.city)?.city ?? rs[0]!.name, rs[0]!.name),
		};
	});
}

export function FleetMap({
	data,
	tone = "paper",
	activeSiteKey,
	onSelectSite,
}: {
	data: FleetMapResponse;
	tone?: "paper" | "stage";
	activeSiteKey?: string | null;
	onSelectSite?: (site: Site) => void;
}) {
	const nav = useNavigate();
	const svgRef = useRef<SVGSVGElement>(null);
	const wrapRef = useRef<HTMLDivElement>(null);
	const [view, setView] = useState<View>({ ...VB });
	const [hover, setHover] = useState<string | null>(null);
	const [tip, setTip] = useState<{ x: number; y: number } | null>(null);
	const drag = useRef<{ px: number; py: number; vx: number; vy: number; moved: boolean } | null>(
		null,
	);
	const suppressClick = useRef(false);

	const control = data.control;
	const sites = useMemo<Site[]>(() => fleetSites(data.runners), [data.runners]);
	const unlocated = data.runners.length - sites.reduce((a, s) => a + s.runners.length, 0);

	const hx = control ? LON(control.lng) : 0;
	const hy = control ? LAT(control.lat) : 0;

	// deep zoom swaps the dot raster for the real land path; markers shrink so
	// they stay honest at country scale instead of swallowing the viewport.
	const landA = clamp((820 - view.w) / 420, 0, 1);
	// The dot matrix is the map's identity — it never fully leaves. Below
	// land-fade range it flips to a paper knockout so it still reads as
	// texture over the solid land fill instead of disappearing.
	const dotsA = Math.max(clamp((view.w - 320) / 500, 0, 1), 0.5);
	const dotsInv = landA > 0.35;
	const dotR = clamp(view.w / 400, 0.4, 3);
	const mk = clamp(view.w / 700, 0.22, 1);
	const showLabels = view.w >= 140;

	const setV = (fn: (v: View) => View) => setView((v) => clampView(fn(v)));

	// client px → svg user units inside the current viewBox
	const toSvg = useCallback(
		(cx: number, cy: number): [number, number] => {
			const rect = svgRef.current?.getBoundingClientRect();
			if (!rect) return [0, 0];
			const v = view;
			return [
				v.x + ((cx - rect.left) / rect.width) * v.w,
				v.y + ((cy - rect.top) / rect.height) * v.h,
			];
		},
		[view],
	);

	// wheel zoom needs a non-passive listener — React's onWheel can't
	// preventDefault reliably.
	useEffect(() => {
		const el = svgRef.current;
		if (!el) return;
		const onWheel = (e: WheelEvent) => {
			e.preventDefault();
			const [mx, my] = toSvg(e.clientX, e.clientY);
			setV((v) => {
				const f = e.deltaY > 0 ? 1.18 : 1 / 1.18;
				const w = clamp(v.w * f, MIN_W, MAX_W);
				const h = w * ASPECT;
				const k = w / v.w;
				return { w, h, x: mx - (mx - v.x) * k, y: my - (my - v.y) * k };
			});
		};
		el.addEventListener("wheel", onWheel, { passive: false });
		return () => el.removeEventListener("wheel", onWheel);
	}, [toSvg]);

	const zoomBy = (f: number) =>
		setV((v) => {
			const cx = v.x + v.w / 2;
			const cy = v.y + v.h / 2;
			const w = clamp(v.w * f, MIN_W, MAX_W);
			const h = w * ASPECT;
			const k = w / v.w;
			return { w, h, x: cx - (cx - v.x) * k, y: cy - (cy - v.y) * k };
		});

	const hovered = hover ? sites.find((s) => s.key === hover) : null;

	// Position the control-plane label away from nearby site rings so short
	// codes never sit on top of a marker. Hide it if a site shares the exact hub cell.
	const hubSharedWithSite = useMemo(
		() => sites.some((s) => Math.abs(s.x - hx) < 12 * mk && Math.abs(s.y - hy) < 12 * mk),
		[sites, hx, hy, mk],
	);
	const controlLabel = useMemo(() => {
		const leftBlocked = sites.some(
			(s) => Math.abs(s.x - (hx - 24 * mk)) < 36 * mk && Math.abs(s.y - hy) < 22 * mk,
		);
		if (leftBlocked) {
			return { x: hx, y: hy + 24 * mk, an: "middle" as const };
		}
		return { x: hx - 16 * mk, y: hy + 6 * mk, an: "end" as const };
	}, [sites, hx, hy, mk]);

	// label side with collision avoidance: check candidate label boxes against
	// both other site pins and already-placed label boxes so close cities
	// (e.g. Prague + Frankfurt) never collide.
	const labelPositions = useMemo(() => {
		type Box = { x1: number; y1: number; x2: number; y2: number };
		const boxFor = (c: { x: number; y: number; an: "start" | "middle" | "end" }): Box => {
			const w = 48 * mk;
			const h = 20 * mk;
			const x1 = c.an === "start" ? c.x : c.an === "end" ? c.x - w : c.x - w / 2;
			return { x1, y1: c.y - h * 0.78, x2: x1 + w, y2: c.y + h * 0.22 };
		};
		const overlaps = (a: Box, b: Box) => a.x1 < b.x2 && a.x2 > b.x1 && a.y1 < b.y2 && a.y2 > b.y1;

		const map = new Map<string, { x: number; y: number; an: "start" | "middle" | "end" }>();
		const sorted = [...sites].sort((a, b) => a.x - b.x || a.y - b.y);
		const placed: Box[] = sites.map((s) => ({
			x1: s.x - 14 * mk,
			y1: s.y - 14 * mk,
			x2: s.x + 14 * mk,
			y2: s.y + 14 * mk,
		}));
		if (control && !hubSharedWithSite) placed.push(boxFor(controlLabel));
		for (const s of sorted) {
			const preferLeft =
				s.x > MW * 0.7 ||
				sites.some(
					(o) =>
						o.key !== s.key && o.x > s.x && o.x - s.x < 60 * mk && Math.abs(o.y - s.y) < 30 * mk,
				);
			const cands: { x: number; y: number; an: "start" | "middle" | "end" }[] = preferLeft
				? [
						{ x: s.x - 18 * mk, y: s.y + 5 * mk, an: "end" },
						{ x: s.x + 18 * mk, y: s.y + 5 * mk, an: "start" },
						{ x: s.x, y: s.y - 20 * mk, an: "middle" },
						{ x: s.x, y: s.y + 30 * mk, an: "middle" },
						{ x: s.x - 14 * mk, y: s.y - 20 * mk, an: "end" },
						{ x: s.x + 14 * mk, y: s.y + 30 * mk, an: "start" },
					]
				: [
						{ x: s.x + 18 * mk, y: s.y + 5 * mk, an: "start" },
						{ x: s.x - 18 * mk, y: s.y + 5 * mk, an: "end" },
						{ x: s.x, y: s.y - 20 * mk, an: "middle" },
						{ x: s.x, y: s.y + 30 * mk, an: "middle" },
						{ x: s.x + 14 * mk, y: s.y - 20 * mk, an: "start" },
						{ x: s.x - 14 * mk, y: s.y + 30 * mk, an: "end" },
					];
			const chosen =
				cands.find((c) => {
					const b = boxFor(c);
					return placed.every((p) => !overlaps(b, p));
				}) ?? cands[0]!;
			placed.push(boxFor(chosen));
			map.set(s.key, chosen);
		}
		return map;
	}, [sites, control, hubSharedWithSite, controlLabel, mk]);

	const labelFor = (s: Site) =>
		labelPositions.get(s.key) ?? { x: s.x + 16 * mk, y: s.y + 5 * mk, an: "start" as const };

	return (
		<div className={tone === "stage" ? "fleetmap fm-stage" : "fleetmap"} ref={wrapRef}>
			<svg
				ref={svgRef}
				viewBox={`${view.x} ${view.y} ${view.w} ${view.h}`}
				role="img"
				aria-label="Fleet world map — scroll to zoom, drag to pan, click a site"
				className={drag.current?.moved ? "fm-dragging" : ""}
				onPointerDown={(e) => {
					drag.current = { px: e.clientX, py: e.clientY, vx: view.x, vy: view.y, moved: false };
					(e.target as Element).setPointerCapture?.(e.pointerId);
				}}
				onPointerMove={(e) => {
					const d = drag.current;
					if (d) {
						const rect = svgRef.current?.getBoundingClientRect();
						if (rect) {
							const dx = ((e.clientX - d.px) / rect.width) * view.w;
							const dy = ((e.clientY - d.py) / rect.height) * view.h;
							if (Math.abs(e.clientX - d.px) + Math.abs(e.clientY - d.py) > 4) d.moved = true;
							setV((v) => ({ ...v, x: d.vx - dx, y: d.vy - dy }));
						}
						return;
					}
					const rect = wrapRef.current?.getBoundingClientRect();
					if (rect) {
						setTip({
							x: Math.min(86, Math.max(2, ((e.clientX - rect.left) / rect.width) * 100)),
							y: Math.min(88, Math.max(2, ((e.clientY - rect.top) / rect.height) * 100)),
						});
					}
				}}
				onPointerUp={() => {
					if (drag.current?.moved) {
						suppressClick.current = true;
						setHover(null);
					}
					drag.current = null;
				}}
				onPointerLeave={() => {
					drag.current = null;
					setHover(null);
					setTip(null);
				}}
			>
				{/* real land + graticule fade in under the dots once zoomed past
				    continent scale — this is what makes countries legible */}
				<g opacity={landA} className="fm-land">
					<path d={WORLD_GRATICULE_PATH} transform={LAND_TF} className="fm-grat" />
					<path d={WORLD_LAND_PATH} transform={LAND_TF} className="fm-landpath" />
					<path d={WORLD_BORDERS_PATH} transform={LAND_TF} className="fm-borders" />
				</g>
				{/* the land dot-matrix — persists at every zoom */}
				<g opacity={dotsA} className={dotsInv ? "fm-dots-inv" : ""}>
					{DOTS.map((d, i) => (
						<circle
							key={i}
							cx={d.x.toFixed(1)}
							cy={d.y.toFixed(1)}
							r={dotR.toFixed(2)}
							className="fm-dot"
						/>
					))}
				</g>
				{/* logo-fan arcs to the hub — one per live job, one dashed per quiet site */}
				{control &&
					sites.map((s) => {
						const n = Math.max(1, s.jobs.length);
						return Array.from({ length: n }, (_, i) => {
							// fan coincident job arcs apart, alternating sides
							const bow = i === 0 ? 0 : (i % 2 ? (i + 1) * 10 : -i * 10) * mk;
							const mx = (s.x + hx) / 2;
							const my = Math.min(s.y, hy) - Math.abs(hx - s.x) * 0.3 - 14 * mk + bow;
							const live = i < s.jobs.length;
							return (
								<path
									key={`${s.key}-${i}`}
									d={`M${s.x.toFixed(1)} ${s.y.toFixed(1)}Q${mx.toFixed(1)} ${my.toFixed(1)} ${hx.toFixed(1)} ${hy.toFixed(1)}`}
									className={live ? "fm-arc" : "fm-arc fm-arc-idle"}
									strokeOpacity={live ? 0.75 : 0.4}
									strokeWidth={2 * mk}
								/>
							);
						});
					})}
				{/* the hub — the rotated square, always at the control plane */}
				{control && (
					<g>
						<rect
							x={hx - 7 * mk}
							y={hy - 7 * mk}
							width={14 * mk}
							height={14 * mk}
							rx={4 * mk}
							className="fm-hub"
							transform={`rotate(45 ${hx} ${hy})`}
						/>
						{showLabels && !hubSharedWithSite && (
							<text
								x={controlLabel.x}
								y={controlLabel.y}
								textAnchor={controlLabel.an}
								className="fm-label"
								style={{ fontSize: 16 * mk }}
							>
								{siteCode(control.city, "hub")}
							</text>
						)}
					</g>
				)}
				{/* site markers */}
				{sites.map((s) => {
					const l = labelFor(s);
					const isHover = hover === s.key;
					const isActive = activeSiteKey === s.key;
					const markerBg = tone === "stage" ? "var(--stage)" : "var(--paper)";
					const idleStroke = tone === "stage" ? "var(--stage-text)" : "var(--ink)";
					const offStroke = tone === "stage" ? "var(--stage-dim)" : "var(--faint)";
					const selectSite = () => {
						if (onSelectSite) onSelectSite(s);
						else nav("/runners");
					};
					return (
						<g
							key={s.key}
							className={isHover || isActive ? "fm-site-hi" : ""}
							tabIndex={0}
							role="button"
							aria-pressed={onSelectSite ? isActive : undefined}
							aria-label={`${s.city}: ${s.runners.length} runner${s.runners.length === 1 ? "" : "s"}, ${s.st}`}
							onPointerEnter={(e) => {
								e.stopPropagation();
								setHover(s.key);
							}}
							onPointerLeave={() => setHover((h) => (h === s.key ? null : h))}
							onFocus={() => setHover(s.key)}
							onBlur={() => setHover((h) => (h === s.key ? null : h))}
							onKeyDown={(e) => {
								if (e.key === "Enter" || e.key === " ") {
									e.preventDefault();
									e.stopPropagation();
									selectSite();
								}
							}}
							onClick={(e) => {
								e.stopPropagation();
								if (suppressClick.current) {
									suppressClick.current = false;
									return;
								}
								selectSite();
							}}
							style={{ cursor: "pointer" }}
						>
							<rect
								x={s.x - 14 * mk}
								y={s.y - 14 * mk}
								width={28 * mk}
								height={28 * mk}
								className="fm-hit"
							/>
							{isActive && (
								<circle
									cx={s.x}
									cy={s.y}
									r={14 * mk}
									fill="none"
									stroke={tone === "stage" ? "var(--stage-live-soft)" : "var(--live)"}
									strokeWidth={2.5 * mk}
									strokeDasharray={`${4 * mk} ${3 * mk}`}
								/>
							)}
							{s.st === "live" && (
								<>
									<circle
										className="halosvg"
										cx={s.x}
										cy={s.y}
										r={8 * mk}
										fill={tone === "stage" ? "var(--stage-live-soft)" : "var(--live)"}
									/>
									<circle
										cx={s.x}
										cy={s.y}
										r={8 * mk}
										fill={markerBg}
										stroke={tone === "stage" ? "var(--stage-live-soft)" : "var(--live)"}
										strokeWidth={4 * mk}
									/>
								</>
							)}
							{s.st === "idle" && (
								<circle
									cx={s.x}
									cy={s.y}
									r={7 * mk}
									fill={markerBg}
									stroke={idleStroke}
									strokeWidth={3 * mk}
								/>
							)}
							{s.st === "off" && (
								<circle
									cx={s.x}
									cy={s.y}
									r={7 * mk}
									fill={markerBg}
									stroke={offStroke}
									strokeWidth={2 * mk}
									strokeDasharray={`${3 * mk} ${3 * mk}`}
								/>
							)}
							{s.runners.length > 1 && (
								<text
									x={s.x}
									y={s.y + 22 * mk}
									textAnchor="middle"
									className="fm-count"
									style={{ fontSize: 9 * mk }}
								>
									×{s.runners.length}
								</text>
							)}
							{showLabels && (
								<text
									x={l.x}
									y={l.y}
									textAnchor={l.an}
									className="fm-label"
									style={{ fontSize: 16 * mk }}
								>
									{s.code}
								</text>
							)}
						</g>
					);
				})}
			</svg>
			<div className="fm-zoom">
				<button onClick={() => zoomBy(1 / 1.4)} title="Zoom out" aria-label="Zoom out">
					<Minus size={12} />
				</button>
				<button onClick={() => zoomBy(1.4)} title="Zoom in" aria-label="Zoom in">
					<Plus size={12} />
				</button>
				<button onClick={() => setView({ ...VB })} title="Reset view" aria-label="Reset view">
					<RotateCcw size={12} />
				</button>
			</div>
			{hovered && tip && (
				<div className="fm-tip" style={{ left: `${tip.x}%`, top: `${tip.y}%` }}>
					<div className="fm-tip-name">{hovered.city}</div>
					<div className="fm-tip-sub">
						{hovered.runners.map((r) => r.name).join(", ")} ·{" "}
						{hovered.st === "live"
							? `${hovered.jobs.length} live job${hovered.jobs.length === 1 ? "" : "s"}`
							: hovered.st}
					</div>
					{hovered.jobs.length > 0 && (
						<div className="fm-tip-jobs">
							{hovered.jobs.slice(0, 4).map((j, i) => (
								<div key={i}>
									<i
										className="jc-swatch"
										style={{
											background: jobTint(j.key || j.name),
											borderColor: jobTint(j.key || j.name),
										}}
									/>
									{j.name}
								</div>
							))}
							{hovered.jobs.length > 4 && <div>+{hovered.jobs.length - 4} more</div>}
						</div>
					)}
					<div className="fm-tip-hint">
						{onSelectSite
							? activeSiteKey === hovered.key
								? "click to clear site filter"
								: "click to filter runners"
							: "click for runners"}
					</div>
				</div>
			)}
			{unlocated > 0 && (
				<span className="fm-note">
					{unlocated} runner{unlocated === 1 ? "" : "s"} without a location — resolves on next
					heartbeat or edit manually on the runners page
				</span>
			)}
		</div>
	);
}

// GeoPicker is the same dot-matrix world as a targeting reticle: click (or
// tap) sets lat/lng in the exact projection the fleet map uses, so a picked
// point lands where the runner marker will draw. Wheel zooms, drag pans.
export function GeoPicker({
	lat,
	lng,
	onPick,
}: {
	lat: number | null;
	lng: number | null;
	onPick: (lat: number, lng: number) => void;
}) {
	const svgRef = useRef<SVGSVGElement>(null);
	const [view, setView] = useState<View>({ ...VB });
	const drag = useRef<{ px: number; py: number; vx: number; vy: number; moved: boolean } | null>(
		null,
	);
	const suppressClick = useRef(false);

	const px = lng != null ? LON(lng) : null;
	const py = lat != null ? LAT(lat) : null;

	const setV = (fn: (v: View) => View) => setView((v) => clampView(fn(v)));

	const toSvg = useCallback(
		(cx: number, cy: number): [number, number] => {
			const rect = svgRef.current?.getBoundingClientRect();
			if (!rect) return [0, 0];
			const v = view;
			return [
				v.x + ((cx - rect.left) / rect.width) * v.w,
				v.y + ((cy - rect.top) / rect.height) * v.h,
			];
		},
		[view],
	);

	useEffect(() => {
		const el = svgRef.current;
		if (!el) return;
		const onWheel = (e: WheelEvent) => {
			e.preventDefault();
			const [mx, my] = toSvg(e.clientX, e.clientY);
			setV((v) => {
				const f = e.deltaY > 0 ? 1.18 : 1 / 1.18;
				const w = clamp(v.w * f, MIN_W, MAX_W);
				const h = w * ASPECT;
				const k = w / v.w;
				return { w, h, x: mx - (mx - v.x) * k, y: my - (my - v.y) * k };
			});
		};
		el.addEventListener("wheel", onWheel, { passive: false });
		return () => el.removeEventListener("wheel", onWheel);
	}, [toSvg]);

	const zoomBy = (f: number) =>
		setV((v) => {
			const cx = v.x + v.w / 2;
			const cy = v.y + v.h / 2;
			const w = clamp(v.w * f, MIN_W, MAX_W);
			const h = w * ASPECT;
			const k = w / v.w;
			return { w, h, x: cx - (cx - v.x) * k, y: cy - (cy - v.y) * k };
		});

	const pick = (e: MouseEvent<SVGSVGElement>) => {
		const [mx, my] = toSvg(e.clientX, e.clientY);
		const lng2 = (mx / MW) * 360 - 180;
		const lat2 = LAT_T - (my / MH) * (LAT_T - LAT_B);
		onPick(Number(lat2.toFixed(5)), Number(lng2.toFixed(5)));
	};

	return (
		<div className="fleetmap geopick">
			<svg
				ref={svgRef}
				viewBox={`${view.x} ${view.y} ${view.w} ${view.h}`}
				role="application"
				aria-label="Location picker — click to drop a pin, scroll to zoom, drag to pan"
				className={drag.current?.moved ? "fm-dragging" : ""}
				onPointerDown={(e) => {
					drag.current = { px: e.clientX, py: e.clientY, vx: view.x, vy: view.y, moved: false };
					(e.target as Element).setPointerCapture?.(e.pointerId);
				}}
				onPointerMove={(e) => {
					const d = drag.current;
					if (!d) return;
					const rect = svgRef.current?.getBoundingClientRect();
					if (!rect) return;
					const dx = ((e.clientX - d.px) / rect.width) * view.w;
					const dy = ((e.clientY - d.py) / rect.height) * view.h;
					if (Math.abs(e.clientX - d.px) + Math.abs(e.clientY - d.py) > 4) d.moved = true;
					setV((v) => ({ ...v, x: d.vx - dx, y: d.vy - dy }));
				}}
				onPointerUp={() => {
					if (drag.current?.moved) suppressClick.current = true;
					drag.current = null;
				}}
				onPointerLeave={() => {
					drag.current = null;
				}}
				onClick={(e) => {
					if (suppressClick.current) {
						suppressClick.current = false;
						return;
					}
					pick(e);
				}}
			>
				<g opacity={clamp((view.w - 260) / 400, 0, 1)} className="fm-land">
					<path d={WORLD_GRATICULE_PATH} transform={LAND_TF} className="fm-grat" />
					<path d={WORLD_LAND_PATH} transform={LAND_TF} className="fm-landpath" />
					<path d={WORLD_BORDERS_PATH} transform={LAND_TF} className="fm-borders" />
				</g>
				<g opacity={clamp((560 - view.w) / 260, 0, 1)}>
					{DOTS.map((d, i) => (
						<circle key={i} cx={d.x.toFixed(1)} cy={d.y.toFixed(1)} r={0.9} className="fm-dot" />
					))}
				</g>
				{px != null && py != null && (
					<g pointerEvents="none">
						<circle
							cx={px}
							cy={py}
							r={10}
							fill="none"
							stroke="var(--live)"
							strokeWidth={2}
							className="geopick-ring"
						/>
						<circle cx={px} cy={py} r={4} fill="var(--live)" />
						<line
							x1={px - 16}
							y1={py}
							x2={px + 16}
							y2={py}
							stroke="var(--live)"
							strokeWidth={1.5}
						/>
						<line
							x1={px}
							y1={py - 16}
							x2={px}
							y2={py + 16}
							stroke="var(--live)"
							strokeWidth={1.5}
						/>
					</g>
				)}
			</svg>
			<div className="fm-zoom">
				<button onClick={() => zoomBy(1 / 1.4)} title="Zoom out" aria-label="Zoom out">
					<Minus size={12} />
				</button>
				<button onClick={() => zoomBy(1.4)} title="Zoom in" aria-label="Zoom in">
					<Plus size={12} />
				</button>
				<button onClick={() => setView({ ...VB })} title="Reset view" aria-label="Reset view">
					<RotateCcw size={12} />
				</button>
			</div>
			{lat != null && lng != null && (
				<span className="fm-note geopick-coords">
					{lat.toFixed(4)}, {lng.toFixed(4)}
				</span>
			)}
		</div>
	);
}
