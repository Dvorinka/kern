// Every project gets one of eight colours (index.css, --p1..--p8), derived from
// its slug so it stays put. The colour identifies the project and nothing else.
import type { CSSProperties } from "react";

const COLORS = 8;

function hashSlug(slug: string): number {
	let h = 2166136261;
	for (let i = 0; i < slug.length; i++) h = Math.imul(h ^ slug.charCodeAt(i), 16777619);
	h ^= h >>> 15;
	h = Math.imul(h, 2246822519);
	return (h ^ (h >>> 13)) >>> 0;
}

const assigned = new Map<string, number>();

// assignColors spreads an org's projects over the palette: oldest first, each
// takes its hashed colour or the next least used one. Without it eight
// projects would almost always share colours.
export function assignColors(projects: { slug: string; created_at: string }[]): void {
	assigned.clear();
	const used = Array.from({ length: COLORS }, () => 0);
	const ordered = [...projects].sort(
		(a, b) => a.created_at.localeCompare(b.created_at) || a.slug.localeCompare(b.slug),
	);
	for (const { slug } of ordered) {
		const least = Math.min(...used);
		let i = hashSlug(slug) % COLORS;
		while (used[i]! > least) i = (i + 1) % COLORS;
		used[i]!++;
		assigned.set(slug, i + 1);
	}
}

export const colorIndex = (slug: string): number =>
	assigned.get(slug) ?? (hashSlug(slug) % COLORS) + 1;

// SAFETY: custom properties are valid style keys; CSSProperties just omits them.
export const projectStyle = (slug: string): CSSProperties =>
	({ "--pc": `var(--p${colorIndex(slug)})` }) as CSSProperties;

// monogram: "payments-api" is PA, "docs" is DO.
export function monogram(slug: string): string {
	const words = slug.split(/[^\p{L}\p{N}]+/u).filter(Boolean);
	const letters = words.length > 1 ? words[0]![0]! + words[1]![0]! : (words[0] ?? "?").slice(0, 2);
	return letters.toUpperCase();
}
