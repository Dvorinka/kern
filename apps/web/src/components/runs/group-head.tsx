import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { ProjectTile } from "../fan/marks";

/** Heads a run of rows that belong to one project, or to the organization. */
export function GroupHead({
	slug,
	label,
	children,
}: {
	slug?: string;
	label?: ReactNode;
	children?: ReactNode;
}) {
	return (
		<div className="group-head">
			{slug && <ProjectTile slug={slug} size={24} />}
			<h2>{slug ? <Link to={`/projects/${slug}`}>{slug}</Link> : label}</h2>
			{slug && label}
			{children && <span className="r">{children}</span>}
		</div>
	);
}
