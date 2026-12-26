import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useRef, useState, type FormEvent } from "react";
import { client, unwrap } from "../../lib/client";
import type { Runner } from "../../lib/types";
import { Dialog } from "../fan/dialog";
import { Setting, Switch } from "../fan/setting";
import { Button, Input, RunnerIcon } from "../ui";

const GeoPicker = lazy(() => import("../fleetmap").then((m) => ({ default: m.GeoPicker })));

const TABS = [
	["general", "General"],
	["badge", "Badge"],
	["location", "Location"],
	["env", "Variables"],
] as const;

/** Everything an admin can change about one machine. */
export function EditMachine({
	runner,
	geoEnabled = false,
	geocodeEnabled = false,
	onDone,
}: {
	runner: Runner;
	geoEnabled?: boolean;
	geocodeEnabled?: boolean;
	onDone: () => void;
}) {
	const qc = useQueryClient();
	const [tab, setTab] = useState<(typeof TABS)[number][0]>("general");
	const [confirming, setConfirming] = useState(false);
	const refresh = () => qc.invalidateQueries({ queryKey: ["runners"] });
	const setUpdate = useMutation({
		mutationFn: async (on: boolean) =>
			unwrap(
				await client.POST("/runners/{id}/auto-update", {
					params: { path: { id: runner.id } },
					body: { enabled: on },
				}),
			),
		onSuccess: refresh,
	});
	const setWake = useMutation({
		mutationFn: async (on: boolean) =>
			unwrap(
				await client.PATCH("/runners/{id}", {
					params: { path: { id: runner.id } },
					body: { wake_on_demand: on },
				}),
			),
		onSuccess: refresh,
	});
	const remove = useMutation({
		mutationFn: async () =>
			unwrap(await client.DELETE("/runners/{id}", { params: { path: { id: runner.id } } })),
		onSuccess: () => {
			void refresh();
			onDone();
		},
	});
	const failed = setUpdate.error ?? setWake.error ?? remove.error;
	return (
		<Dialog title={`Edit ${runner.name}`} onClose={onDone}>
			<div className="chips tabs in-panel" role="tablist" aria-label="What to edit">
				{TABS.map(([id, label]) => (
					<button
						key={id}
						type="button"
						role="tab"
						className="chip"
						aria-selected={tab === id}
						onClick={() => setTab(id)}
					>
						{label}
					</button>
				))}
			</div>
			{tab === "general" && (
				<>
					<Setting label="Update itself" hint="Installs a new KERN version when no job is running">
						<Switch
							label="Update itself"
							on={runner.auto_update}
							disabled={setUpdate.isPending}
							onChange={(on) => setUpdate.mutate(on)}
						/>
					</Setting>
					<Setting label="Wake on demand" hint="Starts this machine when a job waits for it">
						<Switch
							label="Wake on demand"
							on={runner.wake_on_demand}
							disabled={setWake.isPending}
							onChange={(on) => setWake.mutate(on)}
						/>
					</Setting>
					<Setting label="Remove machine" hint="It stops taking jobs. Past runs keep their logs">
						<Button
							variant="danger"
							disabled={remove.isPending}
							onClick={() => (confirming ? remove.mutate() : setConfirming(true))}
						>
							{remove.isPending
								? "Removing..."
								: confirming
									? `Really remove ${runner.name}`
									: "Remove machine"}
						</Button>
					</Setting>
					{failed && (
						<p className="form-err" role="alert">
							{failed.message}
						</p>
					)}
				</>
			)}
			{tab === "badge" && <IconEditor runner={runner} onDone={onDone} />}
			{tab === "location" && (
				<GeoEditor
					runner={runner}
					geoEnabled={geoEnabled}
					geocodeEnabled={geocodeEnabled}
					onDone={onDone}
				/>
			)}
			{tab === "env" && <EnvEditor runner={runner} onDone={onDone} />}
		</Dialog>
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
				setFormErr(`Line ${n}: expected KEY=value`);
				return;
			}
			env[t.slice(0, eq).trim()] = t.slice(eq + 1);
		}
		setFormErr("");
		save.mutate(env);
	};
	return (
		<form onSubmit={submit} className="fan-form">
			<label className="field">
				Variables for every job on this machine, one per line
				<textarea
					rows={Math.min(8, Math.max(4, draft.split("\n").length + 1))}
					placeholder="KEY=value"
					value={draft}
					onChange={(e) => setDraft(e.target.value)}
				/>
			</label>
			{(formErr || save.error) && (
				<p className="form-err" role="alert">
					{formErr || save.error?.message}
				</p>
			)}
			<div className="acts">
				<Button type="submit" variant="primary" disabled={save.isPending}>
					Save variables
				</Button>
			</div>
		</form>
	);
}

function GeoEditor({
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
		<form onSubmit={submit} className="fan-form">
			<Suspense fallback={<div className="map pick" />}>
				<GeoPicker
					lat={Number.isNaN(geoLat) ? null : geoLat}
					lng={Number.isNaN(geoLng) ? null : geoLng}
					onPick={onPick}
				/>
			</Suspense>
			<div className="form-grid two">
				<label className="field">
					City
					<Input name="city" value={city} onChange={(e) => setCity(e.target.value)} />
				</label>
				<label className="field">
					Country
					<Input name="country" value={country} onChange={(e) => setCountry(e.target.value)} />
				</label>
				<label className="field">
					Latitude
					<Input name="lat" value={lat} onChange={(e) => setLat(e.target.value)} required />
				</label>
				<label className="field">
					Longitude
					<Input name="lng" value={lng} onChange={(e) => setLng(e.target.value)} required />
				</label>
			</div>
			{save.error && (
				<p className="form-err" role="alert">
					{save.error.message}
				</p>
			)}
			<div className="acts">
				<Button type="submit" variant="primary" disabled={save.isPending}>
					Save location
				</Button>
				{geoEnabled && (
					<Button
						type="button"
						title="Look it up from the address this machine connects from"
						disabled={save.isPending}
						onClick={() => save.mutate({ auto: true })}
					>
						Find it automatically
					</Button>
				)}
			</div>
			<p className="muted-note">
				{runner.geo_source === "auto" && runner.geo_ip
					? `Set automatically from ${runner.geo_ip}.`
					: geocodeEnabled
						? "Pick a point on the map or type coordinates. City and country fill in automatically."
						: geoEnabled
							? "Pick a point on the map or type coordinates. Reverse geocoding is off."
							: "Location off. Pick a point on the map or type coordinates."}
			</p>
		</form>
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
	if (v.includes("://") && !/^https?:\/\//i.test(v))
		return "The address must start with http:// or https://";
	if (v.length > 500) return "Keep it under 500 characters";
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
		<form onSubmit={submit} className="fan-form">
			<label className="field">
				A short word, or the address of an image
				<Input
					name="icon"
					placeholder="gpu"
					value={draft}
					onChange={(e) => {
						setDraft(e.target.value);
						setInputErr(iconInputError(e.target.value.trim()));
					}}
				/>
			</label>
			<div className="chips in-panel">
				{[...recents, ...ICON_PRESETS].map((g) => (
					<button
						key={g}
						type="button"
						className="chip"
						aria-pressed={draft === g}
						onClick={() => setDraft(g)}
					>
						{g}
					</button>
				))}
			</div>
			{(inputErr || save.error) && (
				<p className="form-err" role="alert">
					{inputErr ?? save.error?.message}
				</p>
			)}
			<div className="acts">
				<Button type="submit" variant="primary" disabled={save.isPending || !!inputErr}>
					Save badge
				</Button>
				{runner.icon && (
					<Button type="button" disabled={save.isPending} onClick={() => save.mutate("")}>
						Remove badge
					</Button>
				)}
				<span className="badge-now">
					<RunnerIcon icon={draft} />
					{runner.name}
				</span>
			</div>
		</form>
	);
}
