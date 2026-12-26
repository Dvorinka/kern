import type { CSSProperties, ReactNode } from "react";
import { bytes as fmtBytes } from "../../lib/format";
import { IconNode } from "./marks";

/** A page of things that hang off something: secrets off a project, files off a run. */
export function Tree({ cols, children }: { cols?: string; children: ReactNode }) {
	return (
		// SAFETY: custom properties are valid style keys; CSSProperties just omits them.
		<div className="tree" style={cols ? ({ "--cols": cols } as CSSProperties) : undefined}>
			{children}
		</div>
	);
}

export function Branch({
	title,
	node,
	icon,
	note,
	action,
	children,
}: {
	title: ReactNode;
	/** The disc the leaves hang off. */
	node?: ReactNode;
	icon?: ReactNode;
	note?: ReactNode;
	action?: ReactNode;
	children: ReactNode;
}) {
	return (
		<section className="branch">
			<header>
				{node ?? <IconNode>{icon}</IconNode>}
				<h2>{title}</h2>
				{note && <small>{note}</small>}
				{action && <div className="acts">{action}</div>}
			</header>
			<ul>{children}</ul>
		</section>
	);
}

export function Leaf({
	tone,
	children,
	more,
}: {
	tone?: "failed" | "live" | "approval";
	children: ReactNode;
	/** Opens under the row, inside the same shape. */
	more?: ReactNode;
}) {
	return (
		<li className={`leaf${tone ? ` ${tone}` : ""}${more ? " open" : ""}`}>
			<div className="leaf-row">{children}</div>
			{more && <div className="leaf-more">{more}</div>}
		</li>
	);
}

/** How heavy a file is next to the heaviest one on the page. */
export function Weight({ bytes, of, label }: { bytes: number; of: number; label?: string }) {
	const pct = Math.round((bytes / of) * 100);
	return (
		<span className="weight">
			<span
				className="meter"
				role={label ? "meter" : undefined}
				aria-label={label}
				aria-hidden={label ? undefined : true}
				aria-valuenow={label ? pct : undefined}
				aria-valuemin={label ? 0 : undefined}
				aria-valuemax={label ? 100 : undefined}
			>
				<i style={{ width: `${Math.max(8, pct)}%` }} />
			</span>
			{fmtBytes(bytes)}
		</span>
	);
}
