import { useCallback, useLayoutEffect, useRef, useState } from "react";

export type Tone = "live" | "failed" | "approval";

/** One stroke of the drawing, in the pixels of its container. */
export interface Stroke {
	key: string;
	d: string;
	tone?: Tone;
	/** How much of the path to draw, 0 to 1. Broken work stops short of its target. */
	part?: number;
	/** Work is moving along this wire. */
	moving?: boolean;
	dimmed?: boolean;
}

/** Centre and half width of an element, relative to the container. */
export type Point = [x: number, y: number, r: number];

/**
 * Measures the container and redraws its wires whenever the layout moves:
 * a row opening, a font arriving, the window changing.
 */
export function useWires<T extends HTMLElement>(
	draw: (at: (el: Element) => Point, box: T) => Stroke[],
): [(el: T | null) => void, Stroke[]] {
	const [box, setBox] = useState<T | null>(null);
	const latest = useRef(draw);
	latest.current = draw;
	const [strokes, setStrokes] = useState<Stroke[]>([]);
	const measure = useCallback(() => {
		if (!box) return;
		const o = box.getBoundingClientRect();
		const at = (el: Element): Point => {
			const r = el.getBoundingClientRect();
			return [r.left - o.left + r.width / 2, r.top - o.top + r.height / 2, r.width / 2];
		};
		const next = latest.current(at, box);
		setStrokes((prev) => (JSON.stringify(prev) === JSON.stringify(next) ? prev : next));
	}, [box]);
	useLayoutEffect(measure);
	useLayoutEffect(() => {
		if (!box) return;
		const ro = new ResizeObserver(measure);
		const watch = () => {
			ro.disconnect();
			ro.observe(box);
			for (const el of box.querySelectorAll("[data-wire]")) ro.observe(el);
		};
		watch();
		const mo = new MutationObserver(watch);
		mo.observe(box, { childList: true, subtree: true });
		void document.fonts?.ready.then(measure);
		return () => {
			ro.disconnect();
			mo.disconnect();
		};
	}, [box, measure]);
	return [setBox, strokes];
}

/** Grey wires first, coloured ones over them, then the work moving along. */
export function Wires({ strokes }: { strokes: Stroke[] }) {
	const cls = (s: Stroke, base: string) => `${base}${s.dimmed ? " dimmed" : ""}`;
	return (
		<svg className="wires" aria-hidden="true">
			{strokes.map((s) => (
				<path key={s.key} className={cls(s, "wire")} d={s.d} />
			))}
			{strokes.map(
				(s) =>
					s.tone && (
						<path
							key={s.key}
							className={cls(s, `wire ${s.tone}`)}
							d={s.d}
							pathLength={1000}
							strokeDasharray={s.part ? `${s.part * 1000} 2000` : undefined}
						/>
					),
			)}
			{strokes.map((s) => s.moving && <path key={s.key} className={cls(s, "bead")} d={s.d} />)}
		</svg>
	);
}

/** Where wire `i` of `n` meets a hub, spread over its side as in the mark. */
export function hubPort(hub: Point, i: number, n: number, side: -1 | 1, spread: number) {
	const t = (n > 1 ? i / (n - 1) - 0.5 : 0) * spread;
	const r = hub[2] - 8;
	return { x: hub[0] + side * Math.cos(t) * r, y: hub[1] + Math.sin(t) * r, lean: Math.sin(t) };
}
