import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";
import type { ButtonHTMLAttributes, InputHTMLAttributes, ReactNode } from "react";

export function cn(...inputs: ClassValue[]) {
	return twMerge(clsx(inputs));
}

export function Button({
	className,
	variant = "default",
	size = "default",
	...props
}: ButtonHTMLAttributes<HTMLButtonElement> & {
	variant?: "default" | "primary" | "danger" | "ghost";
	size?: "default" | "sm";
}) {
	return (
		<button
			className={cn(
				"btn",
				size === "sm" && "sm",
				variant === "primary" && "solid",
				variant === "danger" && "danger",
				variant === "ghost" && "lnk-btn",
				className,
			)}
			{...props}
		/>
	);
}

export function Input({ className, ...props }: InputHTMLAttributes<HTMLInputElement>) {
	return <input className={cn("fld w-full", className)} {...props} />;
}

export function EmptyState({
	title,
	hint,
	action,
}: {
	title: string;
	hint?: string;
	action?: ReactNode;
}) {
	return (
		<div className="empty">
			<b>{title}</b>
			{hint && <p>{hint}</p>}
			{action && <div className="empty-act">{action}</div>}
		</div>
	);
}

// Loading reads as the page it will become: three wires.
export function Spinner() {
	return (
		<div className="skel" role="status" aria-label="Loading">
			{[88, 64, 74].map((w, i) => (
				<i key={i} style={{ width: `${w}%`, animationDelay: `${i * 0.15}s` }} />
			))}
		</div>
	);
}

// One label and value inside <dl className="defs">.
export function KV({
	k,
	v,
	mono,
	className,
}: {
	k: string;
	v: ReactNode;
	mono?: boolean;
	className?: string;
}) {
	return (
		<div className={className}>
			<dt>{k}</dt>
			<dd>{mono ? <code>{v}</code> : v}</dd>
		</div>
	);
}

// RunnerIcon: the operator-set runner glyph. An http(s) URL, protocol-
// relative URL or root-relative path renders as an image; anything else
// (emoji, short label) renders as a text glyph.
export function RunnerIcon({
	icon,
	className = "rricon",
}: {
	icon?: string | null;
	className?: string;
}) {
	if (!icon) return null;
	if (/^(https?:)?\/\//.test(icon) || icon.startsWith("/")) {
		return <img className={cn(className, "rrimg")} src={icon} alt="" />;
	}
	return <span className={className}>{icon}</span>;
}

// ProjectIcon: the project-chosen image from the repo, falling back to the
// pattern tile. GitHub repos load via raw.githubusercontent.com; local
// checkouts via the /icon endpoint.
export function ProjectIcon({
	slug,
	repoFullName,
	defaultBranch,
	iconPath,
	localPath,
	className = "phm",
}: {
	slug: string;
	repoFullName?: string | null;
	defaultBranch?: string | null;
	iconPath?: string | null;
	localPath?: string | null;
	className?: string;
}) {
	if (iconPath) {
		const src = repoFullName
			? `https://raw.githubusercontent.com/${repoFullName}/${defaultBranch || "main"}/${iconPath}`
			: localPath
				? `/api/v1/projects/${encodeURIComponent(slug)}/icon`
				: null;
		if (src) return <img className={`${className} pimg`} src={src} alt="" />;
	}
	return null;
}
