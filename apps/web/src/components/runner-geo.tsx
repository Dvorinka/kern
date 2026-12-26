import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useRef, useState, type FormEvent } from "react";
import { LocateFixed } from "lucide-react";
import { client, unwrap } from "../lib/client";
import type { Runner } from "../lib/types";
import { Button, Input } from "./ui";

// GeoPicker pulls in ~164KB of world-land SVG path data. Lazy-load it so the
// runners route chunk stays small and the editor only loads when opened.
const GeoPicker = lazy(() => import("./fleetmap").then((m) => ({ default: m.GeoPicker })));

export function GeoEditor({
	runner,
	geoEnabled,
	geocodeEnabled,
	onDone,
}: {
	runner: Runner;
	geoEnabled: boolean;
	geocodeEnabled: boolean;
	onDone: () => void;
}) {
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
		if (!geocodeEnabled) return;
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
				{geoEnabled && (
					<Button
						type="button"
						size="sm"
						title="re-resolve from the runner's egress IP"
						disabled={save.isPending}
						onClick={() => save.mutate({ auto: true })}
					>
						<LocateFixed size={13} /> Auto
					</Button>
				)}
				<Button type="button" size="sm" variant="ghost" onClick={onDone}>
					Cancel
				</Button>
				{save.error && <span className="text-xs text-[var(--err)]">{save.error.message}</span>}
				<span className="text-[10px] text-[var(--faint)]">
					{runner.geo_source === "auto" && runner.geo_ip
						? `auto via ${runner.geo_ip}`
						: geocodeEnabled
							? "click the map or type coordinates - city/country fill in automatically"
							: geoEnabled
								? "click the map or type coordinates - reverse geocoding is off"
								: "location off - click the map or type coordinates"}
				</span>
			</form>
		</div>
	);
}
