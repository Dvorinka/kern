import type { FleetMapPin } from "../lib/types";

// Lightweight site grouping for fleet maps. Kept separate from fleetmap.tsx
// so that importing fleetSites does not pull in the ~164KB world-land SVG
// path data used only by the FleetMap/GeoPicker render components.

const MW = 1200;
const MH = 470;
const LAT_T = 83;
const LAT_B = -58;

export const LON = (l: number) => ((l + 180) / 360) * MW;
export const LAT = (l: number) => ((LAT_T - l) / (LAT_T - LAT_B)) * MH;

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
export const siteCode = (city: string, fallback: string) =>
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
