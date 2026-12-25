import { useLayoutEffect, useRef, useState, type CSSProperties, type RefObject } from "react";
import {
	inferJobKind,
	jobElapsedSeconds,
	jobFanState,
	projectHue,
	runFanState,
	fmtSecs,
	type FanKind,
	type FanState,
} from "../../lib/fan-adapter";
import type { Job, Run } from "../../lib/types";
import { ProjectIcon } from "../ui";

export const KINDS: { kind: FanKind; label: string }[] = [
	{ kind: "check", label: "Check" },
	{ kind: "test", label: "Test" },
	{ kind: "build", label: "Build" },
	{ kind: "ship", label: "Ship" },
];

type Tone = "ink" | "stage" | "stage-live" | "stage-fail" | "live" | "fail";
const TONES: Record<Tone, [fg: string, bg: string]> = {
	ink: ["var(--ink)", "var(--sheet)"],
	stage: ["var(--stage-text)", "var(--stage)"],
	"stage-live": ["var(--stage-live-soft)", "var(--stage-live-wash)"],
	"stage-fail": ["var(--stage-fail)", "var(--stage-fail-wash)"],
	live: ["var(--live)", "var(--live-wash)"],
	fail: ["var(--fail)", "var(--fail-wash)"],
};

export function TextureDefs() {
	return (
		<svg width="0" height="0" className="defs" aria-hidden="true">
			<defs>
				{(Object.keys(TONES) as Tone[]).map((t) => {
					const [fg, bg] = TONES[t];
					return [
						<pattern
							key={`${t}t`}
							id={`${t}-test`}
							width="6"
							height="6"
							patternUnits="userSpaceOnUse"
						>
							<rect width="6" height="6" style={{ fill: bg }} />
							<circle cx="3" cy="3" r="1.55" style={{ fill: fg }} />
						</pattern>,
						<pattern
							key={`${t}b`}
							id={`${t}-build`}
							width="6"
							height="6"
							patternUnits="userSpaceOnUse"
							patternTransform="rotate(45)"
						>
							<rect width="6" height="6" style={{ fill: bg }} />
							<rect width="2.5" height="6" style={{ fill: fg }} />
						</pattern>,
						<pattern
							key={`${t}s`}
							id={`${t}-ship`}
							width="6"
							height="5"
							patternUnits="userSpaceOnUse"
						>
							<rect width="6" height="5" style={{ fill: bg }} />
							<rect width="6" height="2" style={{ fill: fg }} />
						</pattern>,
					];
				})}
			</defs>
		</svg>
	);
}

export const texture = (kind: FanKind, tone: Tone) =>
	kind === "check" ? TONES[tone][0] : `url(#${tone}-${kind})`;

export function Swatch({
	kind,
	tone = "ink",
	size = 14,
}: {
	kind: FanKind;
	tone?: Tone;
	size?: number;
}) {
	return (
		<svg width={size} height={size} className="swatch" aria-hidden="true">
			<circle
				cx={size / 2}
				cy={size / 2}
				r={size / 2 - 1.1}
				style={{ fill: texture(kind, tone), stroke: TONES[tone][0] }}
				strokeWidth="1.6"
			/>
		</svg>
	);
}

export function KindLegend({ tone = "ink" }: { tone?: Tone }) {
	return (
		<ul className="legend" aria-label="What the fills mean">
			{KINDS.map((k) => (
				<li key={k.kind}>
					<Swatch kind={k.kind} tone={tone} />
					{k.label}
				</li>
			))}
		</ul>
	);
}

export function Mark({ size = 20 }: { size?: number }) {
	return (
		<svg width={size} height={size} viewBox="28 28 194 200" aria-hidden="true">
			<g fill="none" stroke="currentColor" strokeWidth="16" strokeLinecap="round">
				<path d="M66 86 L92 108" />
				<path d="M134 116 C 158 106 170 92 178 70 M136 128 H174 M134 140 C 158 150 170 164 178 186" />
			</g>
			<g fill="currentColor">
				<circle cx="52" cy="72" r="21" />
				<circle cx="112" cy="128" r="26" />
				<circle cx="194" cy="52" r="21" />
				<circle cx="198" cy="128" r="21" />
				<circle cx="194" cy="204" r="21" />
			</g>
		</svg>
	);
}

export function PatternMark() {
	return (
		<svg viewBox="20 24 206 208" aria-hidden="true" className="grow">
			<g fill="none" stroke="#fff" strokeWidth="16" strokeLinecap="round">
				<path pathLength="1" d="M66 86 L92 108" />
				<path pathLength="1" d="M134 116 C 158 106 170 92 178 70" />
				<path pathLength="1" d="M136 128 H174" />
				<path pathLength="1" d="M134 140 C 158 150 170 164 178 186" />
			</g>
			<circle cx="52" cy="72" r="21" fill="#fff" />
			<circle cx="112" cy="128" r="26" fill="#fff" />
			<g stroke="#fff" strokeWidth="3">
				<circle cx="194" cy="52" r="20" fill="#fff" />
				<circle cx="198" cy="128" r="20" fill="url(#stage-test)" />
				<circle cx="194" cy="204" r="20" fill="url(#stage-build)" />
			</g>
			<g fill="none" strokeLinecap="round" strokeLinejoin="round">
				<path d="M188 129L195 136L207 119" stroke="var(--stage)" strokeWidth="13" />
				<path d="M188 129L195 136L207 119" stroke="#fff" strokeWidth="6" />
			</g>
		</svg>
	);
}

const HERO_OUTPUTS: { kind: FanKind; cx: number; cy: number; cord: string; fill: string }[] = [
	{
		kind: "check",
		cx: 194,
		cy: 52,
		cord: "M134 116 C 158 106 170 92 178 70",
		fill: "var(--stage-text)",
	},
	{ kind: "test", cx: 198, cy: 128, cord: "M136 128 H174", fill: "url(#stage-test)" },
	{
		kind: "build",
		cx: 194,
		cy: 204,
		cord: "M134 140 C 158 150 170 164 178 186",
		fill: "url(#stage-build)",
	},
];

/**
 * Animated hero version of the fan mark for the unauthenticated sign-in
 * stage. Cords draw themselves in, then carry a flowing dash; output nodes
 * pulse gently. Hovering or focusing a node (or its legend entry) highlights
 * that cord and node while the rest dim back. Clicking pins the highlight
 * until clicked again. All motion is CSS-driven and collapses under
 * prefers-reduced-motion / data-reduce-motion.
 */
export function HeroFanMark({
	activeKind,
	onHoverKind,
	onToggleKind,
}: {
	activeKind: FanKind | null;
	onHoverKind: (kind: FanKind | null) => void;
	onToggleKind: (kind: FanKind) => void;
}) {
	return (
		<svg
			viewBox="20 24 206 208"
			className="hero-fan"
			role="img"
			aria-label="KERN fan mark: a hub fanning out to check, test, and build nodes"
		>
			<path className="hero-cord hero-cord-hub" pathLength="1" d="M66 86 L92 108" />
			{HERO_OUTPUTS.map((o, i) => {
				const on = activeKind === o.kind;
				const dim = activeKind !== null && !on;
				return (
					<g
						key={o.kind}
						className={`hero-branch${on ? " on" : ""}${dim ? " dim" : ""}`}
						style={{ "--i": i } as CSSProperties}
					>
						<path className="hero-cord" pathLength="1" d={o.cord} />
						<path className="hero-flow" pathLength="1" d={o.cord} />
					</g>
				);
			})}
			<circle className="hero-hub" cx="52" cy="72" r="21" />
			<circle className="hero-hub" cx="112" cy="128" r="26" />
			{HERO_OUTPUTS.map((o, i) => {
				const on = activeKind === o.kind;
				const dim = activeKind !== null && !on;
				return (
					<g
						key={o.kind}
						className={`hero-out${on ? " on" : ""}${dim ? " dim" : ""}`}
						style={{ "--i": i } as CSSProperties}
						tabIndex={0}
						role="button"
						aria-label={`${o.kind} jobs`}
						aria-pressed={on}
						onMouseEnter={() => onHoverKind(o.kind)}
						onMouseLeave={() => onHoverKind(null)}
						onFocus={() => onHoverKind(o.kind)}
						onBlur={() => onHoverKind(null)}
						onClick={() => onToggleKind(o.kind)}
						onKeyDown={(e) => {
							if (e.key === "Enter" || e.key === " ") {
								e.preventDefault();
								onToggleKind(o.kind);
							}
						}}
					>
						<circle className="hero-halo" cx={o.cx} cy={o.cy} r="27" />
						<circle className="hero-ring" cx={o.cx} cy={o.cy} r="20" />
						<circle className="hero-disc" cx={o.cx} cy={o.cy} r="20" style={{ fill: o.fill }} />
						<title>{`${o.kind} jobs`}</title>
					</g>
				);
			})}
			<g className="hero-check" fill="none" strokeLinecap="round" strokeLinejoin="round">
				<path d="M188 129L195 136L207 119" stroke="var(--stage)" strokeWidth="13" />
				<path d="M188 129L195 136L207 119" stroke="var(--stage-text)" strokeWidth="6" />
			</g>
		</svg>
	);
}

export const STATE_WORD: Record<FanState, string> = {
	live: "Running",
	queued: "Waiting",
	approval: "Needs approval",
	done: "Passed",
	failed: "Failed",
	cancelled: "Cancelled",
};

export function StateNode({
	state,
	size = 18,
	decorative = false,
}: {
	state: FanState;
	size?: number;
	decorative?: boolean;
}) {
	return (
		<svg
			width={size}
			height={size}
			viewBox="0 0 20 20"
			className={`node ${state}`}
			role={decorative ? undefined : "img"}
			aria-hidden={decorative || undefined}
		>
			{!decorative && <title>{STATE_WORD[state]}</title>}
			{state === "live" && <circle className="halo" cx="10" cy="10" r="9" />}
			<circle className="disc" cx="10" cy="10" r={state === "live" ? 6 : 8} />
			{state === "done" && <path d="M6.4 10.3l2.5 2.6 4.8-5.6" />}
			{state === "failed" && <path d="M7 7l6 6M13 7l-6 6" />}
			{state === "approval" && <path d="M8 6.6v6.8M12 6.6v6.8" />}
			{state === "cancelled" && <path d="M6.5 10h7" />}
		</svg>
	);
}

export function ProjectTile({
	slug,
	size = 32,
	iconPath,
	repoFullName,
	defaultBranch,
	localPath,
}: {
	slug: string;
	size?: number;
	iconPath?: string | null;
	repoFullName?: string | null;
	defaultBranch?: string | null;
	localPath?: string | null;
}) {
	if (iconPath) {
		const img = ProjectIcon({
			slug,
			repoFullName,
			defaultBranch,
			iconPath,
			localPath,
			className: "tile-img",
		});
		if (img) {
			return (
				<span
					className="tile tile-wrap"
					style={{ width: size, height: size, borderRadius: Math.round(size * 0.28) }}
				>
					{img}
				</span>
			);
		}
	}
	return (
		<span
			className={`tile h${projectHue(slug)}`}
			style={{
				width: size,
				height: size,
				borderRadius: Math.round(size * 0.28),
				fontSize: Math.round(size * 0.44),
			}}
			aria-hidden="true"
		>
			{(slug[0] ?? "?").toUpperCase()}
		</span>
	);
}

function buildDepthMap(jobs: Job[]): Map<string, number> {
	const byKey = new Map<string, Job>();
	for (const j of jobs) {
		if (!byKey.has(j.job_key)) byKey.set(j.job_key, j);
		byKey.set(j.key, j);
	}
	const memo = new Map<string, number>();
	const visiting = new Set<string>();
	const depth = (j: Job): number => {
		const cached = memo.get(j.id);
		if (cached != null) return cached;
		if (visiting.has(j.id)) return 0;
		visiting.add(j.id);
		let d = 0;
		for (const need of j.needs ?? []) {
			const dep = byKey.get(need);
			if (dep) d = Math.max(d, 1 + depth(dep));
		}
		visiting.delete(j.id);
		memo.set(j.id, d);
		return d;
	};
	for (const j of jobs) depth(j);
	return memo;
}

function jobDepPositions(
	job: Job,
	pos: Map<string, readonly [number, number]>,
	byKey: Map<string, Job>,
	fallback: readonly [number, number],
): (readonly [number, number])[] {
	const out: (readonly [number, number])[] = [];
	for (const n of job.needs ?? []) {
		const dep = byKey.get(n);
		const p = dep ? pos.get(dep.id) : undefined;
		if (p) out.push(p);
	}
	return out.length ? out : [fallback];
}

export function RunGlyph({ run, jobs, height = 32 }: { run: Run; jobs?: Job[]; height?: number }) {
	const list = (jobs && jobs.length > 0 ? jobs : []).slice(0, 12);
	if (list.length === 0) {
		const s = runFanState(run);
		return (
			<svg
				className="glyph"
				height={height}
				width={height * 1.15}
				viewBox="0 0 42 40"
				role="img"
				aria-label={`${run.workflow_name}: ${STATE_WORD[s]}`}
			>
				<path className={s === "queued" ? "c off" : "c"} d="M9 20H30" />
				<circle className="hub" cx="9" cy="20" r="6" />
				<circle className={`j ${s}`} cx="30" cy="20" r="4.5" />
			</svg>
		);
	}
	const depths = buildDepthMap(list);
	const byKey = new Map<string, Job>();
	for (const j of list) {
		if (!byKey.has(j.job_key)) byKey.set(j.job_key, j);
		byKey.set(j.key, j);
	}
	const cols = Math.max(0, ...list.map((j) => depths.get(j.id) ?? 0)) + 1;
	const H = 40;
	const gap = cols > 4 ? 18 : 23;
	const pos = new Map<string, readonly [number, number]>();
	for (const j of list) {
		const d = depths.get(j.id) ?? 0;
		const col = list.filter((x) => (depths.get(x.id) ?? 0) === d);
		const row = col.indexOf(j);
		const step = Math.min(12, 30 / Math.max(1, col.length - 1));
		pos.set(j.id, [28 + d * gap, H / 2 + (row - (col.length - 1) / 2) * step]);
	}
	const W = Math.max(44, 28 + (cols - 1) * gap + 9);
	const cord = (x1: number, y1: number, x2: number, y2: number) =>
		`M${x1} ${y1}C${x1 + 10} ${y1} ${x2 - 11} ${y2} ${x2} ${y2}`;
	const idle = (j: Job) => {
		const st = jobFanState(j);
		return (
			st === "blocked" ||
			st === "queued" ||
			st === "skipped" ||
			st === "cancelled" ||
			st === "approval"
		);
	};
	return (
		<svg
			className="glyph"
			height={height}
			width={(W * height) / H}
			viewBox={`0 0 ${W} ${H}`}
			role="img"
			aria-label={`${run.workflow_name}: ${list.map((j) => `${j.name} ${jobFanState(j)}`).join(", ")}`}
		>
			{[...list]
				.sort((a, b) => Number(idle(b)) - Number(idle(a)))
				.map((j) => {
					const [x, y] = pos.get(j.id)!;
					return jobDepPositions(j, pos, byKey, [9, H / 2]).map(([fx, fy], i) => (
						<path key={`${j.id}-${i}`} className={idle(j) ? "c off" : "c"} d={cord(fx, fy, x, y)} />
					));
				})}
			<circle className="hub" cx="9" cy={H / 2} r="6" />
			{list.map((j) => {
				const [x, y] = pos.get(j.id)!;
				return (
					<circle key={j.id} className={`j ${jobFanState(j)}`} cx={x} cy={y} r="4.2">
						<title>{`${j.name}: ${jobFanState(j)}`}</title>
					</circle>
				);
			})}
		</svg>
	);
}

export function BigGlyph({
	jobs,
	tone = "paper",
	selectedJobId,
	onSelectJob,
}: {
	jobs: Job[];
	tone?: "paper" | "stage";
	selectedJobId?: string | null;
	onSelectJob?: (job: Job) => void;
}) {
	const [hoverJob, setHoverJob] = useState<Job | null>(null);
	const list = jobs.slice(0, 10);
	if (list.length === 0) {
		return <p className="bigglyph-empty">No jobs recorded yet.</p>;
	}
	const depths = buildDepthMap(list);
	const byKey = new Map<string, Job>();
	for (const j of list) {
		if (!byKey.has(j.job_key)) byKey.set(j.job_key, j);
		byKey.set(j.key, j);
	}
	const cols = Math.max(0, ...list.map((j) => depths.get(j.id) ?? 0)) + 1;
	const maxRows = Math.max(
		1,
		...Array.from(
			{ length: cols },
			(_, c) => list.filter((j) => (depths.get(j.id) ?? 0) === c).length,
		),
	);
	const H = Math.max(152, Math.min(220, 68 + maxRows * 46));
	const gap = cols <= 2 ? 128 : cols === 3 ? 112 : 96;
	const startX = 132;
	const pos = new Map<string, readonly [number, number]>();
	for (const j of list) {
		const d = depths.get(j.id) ?? 0;
		const col = list.filter((x) => (depths.get(x.id) ?? 0) === d);
		const row = col.indexOf(j);
		const step = Math.min(50, (H - 54) / Math.max(1, col.length - 1));
		pos.set(j.id, [startX + d * gap, H / 2 - 4 + (row - (col.length - 1) / 2) * step]);
	}
	const W = startX + (cols - 1) * gap + 58;
	const begun = (j: Job) => {
		const st = jobFanState(j);
		return st === "live" || st === "done" || st === "failed";
	};
	const texTone = (j: Job): Tone => {
		const st = jobFanState(j);
		if (tone === "stage") {
			return st === "live" ? "stage-live" : st === "failed" ? "stage-fail" : "stage";
		}
		return st === "live" ? "live" : st === "failed" ? "fail" : "ink";
	};
	const activeJob = hoverJob ?? (selectedJobId ? list.find((j) => j.id === selectedJobId) : null);

	return (
		<div className={tone === "stage" ? "bigglyph-wrap stage-tone" : "bigglyph-wrap"}>
			<svg className="bigglyph" viewBox={`0 0 ${W} ${H}`} style={{ maxWidth: W }}>
				{[...list]
					.sort((a, b) => Number(begun(a)) - Number(begun(b)))
					.flatMap((j) => {
						const [x, y] = pos.get(j.id)!;
						return jobDepPositions(j, pos, byKey, [34, H / 2 - 4]).map(([fx, fy], i) => (
							<path
								key={`${j.id}-${i}`}
								className={begun(j) ? "c" : "c off"}
								d={`M${fx} ${fy}C${fx + 48} ${fy} ${x - 52} ${y} ${x} ${y}`}
							/>
						));
					})}
				<circle className="hub" cx="34" cy={H / 2 - 4} r="20" />
				{list.map((j) => {
					const [x, y] = pos.get(j.id)!;
					const st = jobFanState(j);
					const kind = inferJobKind(j.job_key, j.name);
					const t = texTone(j);
					const isSel = selectedJobId === j.id || hoverJob?.id === j.id;
					const label = j.name.length > 13 ? `${j.name.slice(0, 12)}...` : j.name;
					return (
						<g
							key={j.id}
							className={onSelectJob ? "bg-node interactive" : "bg-node"}
							tabIndex={onSelectJob ? 0 : undefined}
							role={onSelectJob ? "button" : undefined}
							aria-label={`${j.name}: ${st}`}
							onMouseEnter={() => setHoverJob(j)}
							onMouseLeave={() => setHoverJob((cur) => (cur?.id === j.id ? null : cur))}
							onFocus={() => setHoverJob(j)}
							onBlur={() => setHoverJob((cur) => (cur?.id === j.id ? null : cur))}
							onClick={(e) => {
								if (!onSelectJob) return;
								e.stopPropagation();
								onSelectJob(j);
							}}
							onKeyDown={(e) => {
								if (!onSelectJob) return;
								if (e.key === "Enter" || e.key === " ") {
									e.preventDefault();
									e.stopPropagation();
									onSelectJob(j);
								}
							}}
						>
							{isSel && (
								<circle
									cx={x}
									cy={y}
									r="18"
									fill="none"
									stroke={tone === "stage" ? "var(--stage-live-soft)" : "var(--live)"}
									strokeWidth="2"
									opacity="0.7"
								/>
							)}
							<circle
								cx={x}
								cy={y}
								r="13"
								strokeWidth="2.8"
								style={
									begun(j)
										? { fill: texture(kind, t), stroke: TONES[t][0] }
										: {
												fill: tone === "stage" ? "var(--stage)" : "var(--sheet)",
												stroke:
													st === "approval"
														? tone === "stage"
															? "var(--stage-hold)"
															: "var(--hold)"
														: tone === "stage"
															? "var(--stage-rail)"
															: "var(--edge)",
											}
								}
							/>
							<text x={x} y={y + 27} textAnchor="middle">
								{label}
							</text>
							<title>
								{`${j.name} (${st}${j.started_at ? `, ${fmtSecs(jobElapsedSeconds(j))}` : ""})`}
							</title>
						</g>
					);
				})}
			</svg>
			{activeJob && (
				<div className="bigglyph-tip" aria-live="polite">
					<b>{activeJob.name}</b>
					<span>{jobFanState(activeJob)}</span>
					{activeJob.started_at && <span>{fmtSecs(jobElapsedSeconds(activeJob))}</span>}
					{activeJob.runner_name && <span>{activeJob.runner_name}</span>}
				</div>
			)}
		</div>
	);
}

export function StateLabel({ run, jobs }: { run: Run; jobs?: Job[] }) {
	const s = runFanState(run, jobs);
	return (
		<span className={`state ${s}`}>
			<StateNode state={s} decorative />
			{STATE_WORD[s]}
		</span>
	);
}

export function useWidth<T extends HTMLElement>(): [RefObject<T | null>, number] {
	const ref = useRef<T>(null);
	const [w, setW] = useState(0);
	useLayoutEffect(() => {
		const el = ref.current;
		if (!el) return;
		setW(el.clientWidth);
		const ro = new ResizeObserver(() => setW(el.clientWidth));
		ro.observe(el);
		return () => ro.disconnect();
	}, []);
	return [ref, w];
}
