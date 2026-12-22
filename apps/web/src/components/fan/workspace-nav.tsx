import { NavLink } from "react-router-dom";

const WORKSPACE_LINKS = [
	{ to: "/settings", label: "Settings" },
	{ to: "/usage", label: "Usage" },
	{ to: "/secrets", label: "Secrets" },
	{ to: "/environments", label: "Environments" },
	{ to: "/artifacts", label: "Artifacts" },
	{ to: "/cache", label: "Cache" },
	{ to: "/deliveries", label: "Webhooks" },
];

export function WorkspaceNav() {
	return (
		<nav className="workspace-nav" aria-label="Workspace">
			{WORKSPACE_LINKS.map((item) => (
				<NavLink
					key={item.to}
					to={item.to}
					className={({ isActive }) => (isActive ? "on" : "")}
				>
					{item.label}
				</NavLink>
			))}
		</nav>
	);
}
