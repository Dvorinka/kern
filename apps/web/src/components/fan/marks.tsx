import { useLayoutEffect, useRef, useState, type RefObject } from "react";
import { runFanState, type FanKind, type FanState } from "../../lib/fan-adapter";
import type { Job, Run } from "../../lib/types";
import { monogram, projectStyle } from "../../lib/project-color";
import { RunStrip } from "../runs/run-strip";
import { ProjectIcon } from "../ui";

export const KINDS: { kind: FanKind; label: string }[] = [
	{ kind: "check", label: "Check" },
	{ kind: "test", label: "Test" },
	{ kind: "build", label: "Build" },
	{ kind: "ship", label: "Ship" },
];

export function KindLegend() {
	return (
		<ul className="legend" aria-label="What the shades mean">
			{KINDS.map((k) => (
				<li key={k.kind}>
					<i className={`strip ${k.kind}`} aria-hidden="true" />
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
					style={{ width: size, height: size, borderRadius: Math.round(size * 0.2) }}
				>
					{img}
				</span>
			);
		}
	}
	const letters = monogram(slug);
	return (
		<span
			className="tile ptile"
			style={{
				...projectStyle(slug),
				width: size,
				height: size,
				borderRadius: Math.round(size * 0.2),
				fontSize: Math.round(size * (size < 22 ? 0.6 : 0.4)),
			}}
			aria-hidden="true"
		>
			{size < 22 ? letters[0] : letters}
		</span>
	);
}

/** A run at row height. */
export function RunGlyph({
	run,
	jobs,
	height = 16,
	width = 180,
}: {
	run: Run;
	jobs?: Job[];
	height?: number;
	width?: number;
}) {
	return (
		<span className="ribbon" style={{ height, width }}>
			<RunStrip run={run} jobs={jobs} />
		</span>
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
