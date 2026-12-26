import { useEffect, useMemo, useRef, useState, type PointerEvent, type ReactNode } from "react";
import { Minus, Plus, RotateCcw } from "lucide-react";
import type { FleetMapResponse } from "../lib/types";
import { WORLD_BORDERS_PATH, WORLD_LAND_PATH } from "../lib/world-land";
import { LAT, LAT_B, LAT_T, LON, MH, MW, fleetSites, type Site } from "./fleet-sites";

// The land path was drawn on a 1000x500 world; ours is cropped to 1200x470.
const LAND_TF = "matrix(1.2 0 0 1.2 0 -23.3333333)";
const MIN_W = 24;

const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v));

/** Centre and width of the visible part of the world. */
interface View {
	cx: number;
	cy: number;
	w: number;
}

/** Pan and zoom. Everything but the land is drawn in screen pixels through `at`. */
function useMapView(home: View) {
	const [svg, setSvg] = useState<SVGSVGElement | null>(null);
	const [size, setSize] = useState({ w: 1200, h: 440 });
	const [moved, setMoved] = useState<View | null>(null);
	const drag = useRef<{ x: number; y: number; from: View; far: boolean } | null>(null);
	useEffect(() => {
		if (!svg) return;
		const ro = new ResizeObserver(() => setSize({ w: svg.clientWidth, h: svg.clientHeight }));
		ro.observe(svg);
		return () => ro.disconnect();
	}, [svg]);

	const fit = (v: View): View => {
		const w = clamp(v.w, MIN_W, Math.min(MW, (MH * size.w) / size.h));
		const h = (w * size.h) / size.w;
		return { w, cx: clamp(v.cx, w / 2, MW - w / 2), cy: clamp(v.cy, h / 2, MH - h / 2) };
	};
	const view = fit(moved ?? home);
	const k = size.w / view.w;
	const left = view.cx * k - size.w / 2;
	const top = view.cy * k - size.h / 2;
	const zoom = (f: number) => setMoved({ ...view, w: view.w * f });

	// A plain wheel scrolls the page. With Ctrl, or a pinch, it zooms the map.
	const latest = useRef(zoom);
	latest.current = zoom;
	useEffect(() => {
		if (!svg) return;
		const onWheel = (e: WheelEvent) => {
			if (!e.ctrlKey && !e.metaKey) return;
			e.preventDefault();
			latest.current(e.deltaY > 0 ? 1.18 : 1 / 1.18);
		};
		svg.addEventListener("wheel", onWheel, { passive: false });
		return () => svg.removeEventListener("wheel", onWheel);
	}, [svg]);

	return {
		size,
		at: (x: number, y: number): [number, number] => [x * k - left, y * k - top],
		land: `translate(${-left} ${-top}) scale(${k})`,
		toWorld: (clientX: number, clientY: number): [number, number] => {
			const r = svg?.getBoundingClientRect();
			return r ? [(clientX - r.left + left) / k, (clientY - r.top + top) / k] : [0, 0];
		},
		/** True when the click that just arrived was the end of a drag. */
		dragged: () => drag.current?.far ?? false,
		svgProps: {
			ref: setSvg,
			onPointerDown: (e: PointerEvent) => {
				drag.current = { x: e.clientX, y: e.clientY, from: view, far: false };
			},
			onPointerMove: (e: PointerEvent) => {
				const d = drag.current;
				if (!d || e.buttons === 0) return;
				const dx = e.clientX - d.x;
				const dy = e.clientY - d.y;
				if (Math.abs(dx) + Math.abs(dy) > 4) d.far = true;
				if (d.far) setMoved({ ...d.from, cx: d.from.cx - dx / k, cy: d.from.cy - dy / k });
			},
		},
		controls: (
			<div className="map-zoom">
				<button type="button" onClick={() => zoom(1.4)} aria-label="Zoom out" title="Zoom out">
					<Minus size={16} aria-hidden="true" />
				</button>
				<button type="button" onClick={() => zoom(1 / 1.4)} aria-label="Zoom in" title="Zoom in">
					<Plus size={16} aria-hidden="true" />
				</button>
				{moved && (
					<button
						type="button"
						onClick={() => setMoved(null)}
						aria-label="Reset view"
						title="Reset view"
					>
						<RotateCcw size={15} aria-hidden="true" />
					</button>
				)}
			</div>
		),
	};
}

function Land({ transform }: { transform: string }) {
	return (
		<g transform={transform}>
			<path className="map-land" d={WORLD_LAND_PATH} transform={LAND_TF} />
			<path className="map-borders" d={WORLD_BORDERS_PATH} transform={LAND_TF} />
		</g>
	);
}

type Box = [x1: number, y1: number, x2: number, y2: number];
const hits = (a: Box, b: Box) => a[0] < b[2] && a[2] > b[0] && a[1] < b[3] && a[3] > b[1];

export function FleetMap({
	data,
	activeSiteKey,
	onSelectSite,
}: {
	data: FleetMapResponse;
	activeSiteKey?: string | null;
	onSelectSite: (site: Site) => void;
}) {
	const sites = useMemo(() => fleetSites(data.runners), [data.runners]);
	const control = data.control;
	const hub = control ? { x: LON(control.lng), y: LAT(control.lat) } : null;
	const unlocated = data.runners.length - sites.reduce((a, s) => a + s.runners.length, 0);

	const home = useMemo<View>(() => {
		const xs = [...sites.map((s) => s.x), ...(hub ? [hub.x] : [])];
		const ys = [...sites.map((s) => s.y), ...(hub ? [hub.y] : [])];
		if (xs.length === 0) return { cx: MW / 2, cy: MH / 2, w: MW };
		const [x1, x2, y1, y2] = [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
		return {
			cx: (x1 + x2) / 2,
			cy: (y1 + y2) / 2,
			w: Math.max(260, (x2 - x1) * 1.5, (y2 - y1) * 5),
		};
	}, [sites, hub?.x, hub?.y]);
	const map = useMapView(home);

	const pins = sites.map((s) => ({ s, p: map.at(s.x, s.y) }));
	const at = hub && map.at(hub.x, hub.y);
	const onHub = (p: [number, number]) => at != null && Math.hypot(p[0] - at[0], p[1] - at[1]) < 34;

	// Each label takes the first side where it touches nothing already drawn.
	const placed: Box[] = pins.map(({ p }) => [p[0] - 18, p[1] - 18, p[0] + 18, p[1] + 18]);
	if (at) placed.push([at[0] - 24, at[1] - 24, at[0] + 24, at[1] + 24]);
	const place = ([x, y]: [number, number], text: string, r: number) => {
		const w = text.length * 8.6 + 6;
		const right: [number, number, "start" | "end" | "middle", Box] = [
			x + r + 8,
			y + 5,
			"start",
			[x + r + 8, y - 12, x + r + 8 + w, y + 12],
		];
		const left: [number, number, "start" | "end" | "middle", Box] = [
			x - r - 8,
			y + 5,
			"end",
			[x - r - 8 - w, y - 12, x - r - 8, y + 12],
		];
		const options: [number, number, "start" | "end" | "middle", Box][] = [
			...(x > map.size.w * 0.62 ? [left, right] : [right, left]),
			[x, y - r - 10, "middle", [x - w / 2, y - r - 28, x + w / 2, y - r - 6]],
			[x, y + r + 20, "middle", [x - w / 2, y + r + 4, x + w / 2, y + r + 26]],
		];
		const fits = (b: Box) =>
			b[0] > 4 && b[2] < map.size.w - 4 && placed.every((other) => !hits(b, other));
		const rank = (o: (typeof options)[number]) => {
			const b = o[3];
			const collisions = placed.filter((other) => hits(b, other)).length;
			const overflow = Math.max(0, 4 - b[0]) + Math.max(0, b[2] - (map.size.w - 4));
			return collisions * 10000 + overflow;
		};
		const best =
			options.find((o) => fits(o[3])) ?? [...options].sort((a, b) => rank(a) - rank(b))[0]!;
		placed.push(best[3]);
		return { x: best[0], y: best[1], textAnchor: best[2] };
	};

	const wire = (p: [number, number]) => {
		const mid = (p[0] + at![0]) / 2;
		return `M${at![0]} ${at![1]}C${mid} ${at![1]} ${mid} ${p[1]} ${p[0]} ${p[1]}`;
	};
	return (
		<div className="map">
			<svg {...map.svgProps} role="group" aria-label="Where the machines are">
				<Land transform={map.land} />
				<g className="wires-in">
					{at &&
						pins
							.filter(({ s, p }) => s.st !== "off" && !onHub(p))
							.map(({ s, p }) => (
								<g key={s.key}>
									<path className={`wire ${s.st === "live" ? "live" : ""}`} d={wire(p)} />
									{s.st === "live" && <path className="bead" d={wire(p)} />}
								</g>
							))}
				</g>
				{at && (
					<g>
						<title>KERN server{control!.city ? `, ${control!.city}` : ""}</title>
						<circle className="map-hub" cx={at[0]} cy={at[1]} r={20} />
						{!pins.some(({ p }) => onHub(p)) && (
							<text className="map-label" {...place(at, "KERN server", 20)}>
								KERN server
							</text>
						)}
					</g>
				)}
				{pins.map(({ s, p }) => {
					const n = s.runners.length;
					const short = map.size.w < 480;
					const text = n > 1 ? (short ? `${s.city} (${n})` : `${s.city}, ${n} machines`) : s.city;
					const aria = n > 1 ? `${s.city}, ${n} machines` : s.city;
					return (
						<g
							key={s.key}
							className={`map-site ${s.st}`}
							tabIndex={0}
							role="button"
							aria-pressed={activeSiteKey === s.key}
							aria-label={`${aria}, ${s.jobs.length > 0 ? `${s.jobs.length} running` : s.st === "off" ? "offline" : "free"}`}
							onClick={() => !map.dragged() && onSelectSite(s)}
							onKeyDown={(e) => {
								if (e.key !== "Enter" && e.key !== " ") return;
								e.preventDefault();
								onSelectSite(s);
							}}
						>
							<title>{s.runners.map((r) => r.name).join(", ")}</title>
							<circle className="map-ring" cx={p[0]} cy={p[1]} r={22} />
							<circle className="map-node" cx={p[0]} cy={p[1]} r={s.st === "off" ? 10 : 13} />
							<text className="map-label" {...place(p, text, onHub(p) ? 22 : 14)}>
								{text}
							</text>
						</g>
					);
				})}
			</svg>
			{map.controls}
			{unlocated > 0 && (
				<p className="map-note">
					{data.geo_enabled
						? `${unlocated} ${unlocated === 1 ? "machine has" : "machines have"} no location yet. It resolves on the next heartbeat, or set one under Edit.`
						: `Location off - ${unlocated} ${unlocated === 1 ? "machine is" : "machines are"} unplaced. Set KERN_GEOIP_URL or KERN_GEOIP_MMDB, or place them under Edit.`}
				</p>
			)}
		</div>
	);
}

/** Click the world to say where a machine is. */
export function GeoPicker({
	lat,
	lng,
	onPick,
	children,
}: {
	lat: number | null;
	lng: number | null;
	onPick: (lat: number, lng: number) => void;
	children?: ReactNode;
}) {
	const pin = lat != null && lng != null ? { x: LON(lng), y: LAT(lat) } : null;
	const [home] = useState<View>(() =>
		pin ? { cx: pin.x, cy: pin.y, w: 420 } : { cx: MW / 2, cy: MH / 2, w: MW },
	);
	const map = useMapView(home);
	const at = pin && map.at(pin.x, pin.y);
	return (
		<div className="map pick">
			<svg
				{...map.svgProps}
				role="application"
				aria-label="Click to set the location. Drag to move the map."
				onClick={(e) => {
					if (map.dragged()) return;
					const [x, y] = map.toWorld(e.clientX, e.clientY);
					onPick(
						Number((LAT_T - (y / MH) * (LAT_T - LAT_B)).toFixed(5)),
						Number(((x / MW) * 360 - 180).toFixed(5)),
					);
				}}
			>
				<Land transform={map.land} />
				{at && <circle className="map-pin" cx={at[0]} cy={at[1]} r={13} />}
			</svg>
			{map.controls}
			{children}
		</div>
	);
}
