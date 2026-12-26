import type { ReactNode } from "react";
import { type FanState } from "../../lib/fan-adapter";
import { monogram } from "../../lib/project-color";
import { ProjectIcon } from "../ui";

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

const GLYPH: Record<FanState, ReactNode> = {
	live: <path d="M9 6l7 6-7 6" />,
	queued: null,
	approval: <path d="M9 6v12M15 6v12" />,
	done: <path d="M5 13l4.5 4.5L19 7" />,
	failed: <path d="M6 6l12 12M18 6L6 18" />,
	cancelled: <path d="M6 12h12" />,
};

/** The disc that ends every wire: its colour and sign say how the work went. */
export function StateNode({
	state,
	size = 36,
	decorative = false,
}: {
	state: FanState;
	size?: number;
	decorative?: boolean;
}) {
	return (
		<span
			className={`nd ${state}${size < 25 ? " s" : ""}`}
			style={{ width: size, height: size }}
			role={decorative ? undefined : "img"}
			aria-hidden={decorative || undefined}
			aria-label={decorative ? undefined : STATE_WORD[state]}
			title={decorative ? undefined : STATE_WORD[state]}
		>
			<svg viewBox="0 0 24 24" aria-hidden="true">
				{GLYPH[state]}
			</svg>
		</span>
	);
}

/** A disc with any icon in it, for groups that have no state. */
export function IconNode({ children, size = 40 }: { children: ReactNode; size?: number }) {
	return (
		<span className="nd ink" style={{ width: size, height: size }} aria-hidden="true">
			{children}
		</span>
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
				<span className="tile tile-wrap" style={{ width: size, height: size }}>
					{img}
				</span>
			);
		}
	}
	const letters = monogram(slug);
	return (
		<span
			className="tile"
			style={{
				width: size,
				height: size,
				fontSize: Math.round(size * (size < 22 ? 0.6 : 0.4)),
			}}
			aria-hidden="true"
		>
			{size < 22 ? letters[0] : letters}
		</span>
	);
}
