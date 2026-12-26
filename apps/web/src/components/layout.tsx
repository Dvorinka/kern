import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import {
	Archive,
	ChartNoAxesColumn,
	DatabaseZap,
	FolderGit2,
	House,
	KeyRound,
	ListChecks,
	LogOut,
	Menu,
	Moon,
	Pause,
	Play,
	Rocket,
	Search,
	Server,
	Settings2,
	Sun,
	Webhook,
	X,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { assignColors } from "../lib/project-color";
import { runFanState } from "../lib/fan-adapter";
import { NotificationsBell } from "./notifications";
import { Mark, ProjectTile, StateNode } from "./fan/marks";
import { SourceLink } from "./source-link";
import { Dialog } from "./fan/dialog";
import { RunWorkflowDialog } from "./fan/trigger-dialog";
import { cn } from "./ui";

export type ThemeChoice = "paper" | "ink" | "system";
export type DensityChoice = "comfortable" | "compact";
export type RefreshChoice = "fast" | "balanced" | "manual";

export interface ShellContext {
	openRun: (projectSlug?: string) => void;
	paused: boolean;
	togglePlayback: () => void;
	theme: ThemeChoice;
	chooseTheme: (theme: ThemeChoice) => void;
	reduceMotion: boolean;
	chooseMotion: (reduce: boolean) => void;
	density: DensityChoice;
	chooseDensity: (density: DensityChoice) => void;
	refreshMode: RefreshChoice;
	chooseRefreshMode: (mode: RefreshChoice) => void;
	pollMs: (baseMs: number) => number | false;
}

const PRIMARY_NAV = [
	{ to: "/", label: "Overview", icon: House, end: true },
	{ to: "/runs", label: "Runs", icon: ListChecks, end: false },
	{ to: "/runners", label: "Fleet", icon: Server, end: false },
	{ to: "/projects", label: "Projects", icon: FolderGit2, end: false },
] as const;

const WORKSPACE_NAV = [
	{ to: "/environments", label: "Environments", icon: Rocket },
	{ to: "/secrets", label: "Secrets", icon: KeyRound },
	{ to: "/artifacts", label: "Artifacts", icon: Archive },
	{ to: "/cache", label: "Cache", icon: DatabaseZap },
	{ to: "/deliveries", label: "Webhooks", icon: Webhook },
	{ to: "/usage", label: "Usage", icon: ChartNoAxesColumn },
	{ to: "/settings", label: "Settings", icon: Settings2 },
] as const;

export function Layout() {
	const { user, prefs, loading, logout } = useAuth();
	const qc = useQueryClient();
	const nav = useNavigate();
	const [dialog, setDialog] = useState<{ kind: "find" } | { kind: "run"; project?: string } | null>(
		null,
	);
	const [paused, setPaused] = useState(false);
	const [menuOpen, setMenuOpen] = useState(false);
	const { pathname } = useLocation();
	const accountRef = useRef<HTMLDetailsElement>(null);
	useEffect(() => {
		setMenuOpen(false);
		accountRef.current?.removeAttribute("open");
	}, [pathname]);
	// These two are workspaces that fill the window; other pages are documents.
	const full = pathname === "/" || /^\/(runs|runners|projects)\b/.test(pathname);

	const [theme, setTheme] = useState<ThemeChoice>(() => {
		const saved = localStorage.getItem("kern-theme");
		return saved === "paper" || saved === "ink" ? saved : "system";
	});
	const [systemDark, setSystemDark] = useState(
		() => matchMedia("(prefers-color-scheme: dark)").matches,
	);
	const [reduceMotion, setReduceMotion] = useState(
		() => localStorage.getItem("kern-fan-motion") === "reduce",
	);
	const [density, setDensity] = useState<DensityChoice>(() =>
		localStorage.getItem("kern-fan-density") === "compact" ? "compact" : "comfortable",
	);
	const [refreshMode, setRefreshMode] = useState<RefreshChoice>(() => {
		const saved = localStorage.getItem("kern-fan-refresh");
		return saved === "balanced" || saved === "manual" ? saved : "fast";
	});
	const dark = theme === "ink" || (theme === "system" && systemDark);

	useEffect(() => {
		const media = matchMedia("(prefers-color-scheme: dark)");
		const change = () => setSystemDark(media.matches);
		media.addEventListener("change", change);
		return () => media.removeEventListener("change", change);
	}, []);

	useEffect(() => {
		document.documentElement.dataset.theme = dark ? "ink" : "paper";
	}, [dark]);

	useEffect(() => {
		document.documentElement.toggleAttribute("data-reduce-motion", reduceMotion);
	}, [reduceMotion]);

	useEffect(() => {
		if (density === "compact") document.documentElement.dataset.density = "compact";
		else delete document.documentElement.dataset.density;
	}, [density]);

	const serverTheme = prefs?.theme;
	useEffect(() => {
		if (serverTheme !== "ink" && serverTheme !== "paper") return;
		localStorage.setItem("kern-theme", serverTheme);
		setTheme(serverTheme);
	}, [serverTheme]);

	const chooseTheme = (next: ThemeChoice) => {
		if (next === "system") localStorage.removeItem("kern-theme");
		else localStorage.setItem("kern-theme", next);
		setTheme(next);
		if (next === "ink" || next === "paper") {
			void client
				.PUT("/auth/me/prefs", { body: { prefs: { ...prefs, theme: next } } })
				.then(unwrap)
				.then(() => qc.invalidateQueries({ queryKey: ["me"] }))
				.catch(() => {});
		}
	};

	const chooseMotion = (reduce: boolean) => {
		if (reduce) localStorage.setItem("kern-fan-motion", "reduce");
		else localStorage.removeItem("kern-fan-motion");
		setReduceMotion(reduce);
	};

	const chooseDensity = (next: DensityChoice) => {
		if (next === "compact") localStorage.setItem("kern-fan-density", "compact");
		else localStorage.removeItem("kern-fan-density");
		setDensity(next);
	};

	const chooseRefreshMode = (next: RefreshChoice) => {
		if (next === "fast") localStorage.removeItem("kern-fan-refresh");
		else localStorage.setItem("kern-fan-refresh", next);
		setRefreshMode(next);
	};

	const pollMs = (baseMs: number): number | false => {
		if (paused || refreshMode === "manual") return false;
		if (refreshMode === "balanced") return Math.max(baseMs * 2, 10000);
		return baseMs;
	};

	const { data: runners } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
		refetchInterval: pollMs(10000),
	});
	const { data: overview } = useQuery({
		queryKey: ["overview"],
		queryFn: async () => unwrap(await client.GET("/overview")),
		refetchInterval: pollMs(15000),
	});
	const { data: notifications } = useQuery({
		queryKey: ["notifications"],
		queryFn: async () => unwrap(await client.GET("/notifications")),
		refetchInterval: pollMs(15000),
	});
	const { data: projectData } = useQuery({
		queryKey: ["projects", "summary"],
		queryFn: async () =>
			unwrap(await client.GET("/projects", { params: { query: { summary: "1" } } })),
		refetchInterval: pollMs(15000),
	});
	const { data: update } = useQuery({
		queryKey: ["update"],
		queryFn: async () => unwrap(await client.GET("/instance/update")),
		staleTime: 30 * 60_000,
		retry: 0,
	});
	const { data: orgsData } = useQuery({
		queryKey: ["orgs"],
		queryFn: async () => unwrap(await client.GET("/orgs")),
		staleTime: 60_000,
	});
	const switchOrg = useMutation({
		mutationFn: async (orgId: string) =>
			unwrap(await client.POST("/auth/switch-org", { body: { org_id: orgId } })),
		onSuccess: () => {
			nav("/");
			void qc.resetQueries();
		},
	});
	const orgs = orgsData?.orgs ?? [];

	useEffect(() => {
		if (!loading && !user) nav("/login", { replace: true });
	}, [loading, user, nav]);

	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			if (e.key === "Escape") {
				setMenuOpen(false);
				accountRef.current?.removeAttribute("open");
			}
			if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
				e.preventDefault();
				setDialog((d) => (d?.kind === "find" ? null : { kind: "find" }));
			}
		};
		const onDown = (e: PointerEvent) => {
			const menu = accountRef.current;
			if (menu?.open && !menu.contains(e.target as Node)) menu.open = false;
		};
		window.addEventListener("keydown", onKey);
		window.addEventListener("pointerdown", onDown);
		return () => {
			window.removeEventListener("keydown", onKey);
			window.removeEventListener("pointerdown", onDown);
		};
	}, []);

	const runningCount = overview?.overview.jobs_running ?? 0;
	const offlineCount = useMemo(() => {
		const rs = runners?.runners ?? [];
		return rs.filter((r) => r.status === "offline" || r.claims_paused).length;
	}, [runners]);
	const needsCount = useMemo(() => {
		const items = notifications?.notifications ?? [];
		return items.filter(
			(n) =>
				n.kind === "run_approval" ||
				n.kind === "remediation" ||
				n.kind === "runner_offline" ||
				n.kind === "webhook_failed",
		).length;
	}, [notifications]);

	useMemo(() => assignColors(projectData?.projects ?? []), [projectData]);

	if (loading || !user) {
		return (
			<div className="fan-loading" role="status" aria-label="Loading KERN">
				<span className="fan-loading-mark">
					<Mark size={36} />
				</span>
				<span className="fan-loading-word">KERN</span>
				<span className="fan-loading-hint">Loading your console...</span>
			</div>
		);
	}

	const primary = (item: (typeof PRIMARY_NAV)[number] | (typeof WORKSPACE_NAV)[number]) => (
		<NavLink
			key={item.to}
			to={item.to}
			end={item.to === "/"}
			className={({ isActive }) => (isActive ? "on" : "")}
		>
			<item.icon size={19} strokeWidth={1.8} aria-hidden="true" />
			<span>{item.label}</span>
			{item.to === "/" && needsCount > 0 && (
				<em className="count dot" aria-label={`${needsCount} items need attention`} />
			)}
			{item.to === "/runs" && runningCount > 0 && (
				<em className="count" aria-label={`${runningCount} jobs running`}>
					{runningCount}
				</em>
			)}
			{item.to === "/runners" && offlineCount > 0 && (
				<em className="count" aria-label={`${offlineCount} runners need attention`}>
					{offlineCount}
				</em>
			)}
			{item.to === "/settings" && update?.available && (
				<em className="count dot" title={`${update.latest} is available`} aria-label="Update" />
			)}
		</NavLink>
	);

	const shell: ShellContext = {
		openRun: (project) => setDialog({ kind: "run", project }),
		paused,
		togglePlayback: () => setPaused((v) => !v),
		theme,
		chooseTheme,
		reduceMotion,
		chooseMotion,
		density,
		chooseDensity,
		refreshMode,
		chooseRefreshMode,
		pollMs,
	};

	return (
		<div className="fan-shell">
			<a href="#fan-main" className="fan-skip-link">
				Skip to content
			</a>
			<aside className={menuOpen ? "rail open" : "rail"}>
				<Link to="/" className="fan-brand" aria-label="KERN overview">
					<Mark size={26} />
					<b>KERN</b>
				</Link>
				<div className="rail-body">
					<nav className="rail-nav" aria-label="Main">
						{PRIMARY_NAV.map(primary)}
					</nav>
					<nav className="rail-nav" aria-label="Workspace">
						{WORKSPACE_NAV.map(primary)}
					</nav>
				</div>
			</aside>
			<header className="topbar">
				<button
					type="button"
					className="icon-btn topbar-menu"
					aria-label={menuOpen ? "Close menu" : "Open menu"}
					aria-expanded={menuOpen}
					onClick={() => setMenuOpen((v) => !v)}
				>
					{menuOpen ? <X size={20} /> : <Menu size={20} />}
				</button>
				{orgs.length > 1 && (
					<select
						className="topbar-org"
						aria-label="Active organization"
						value={user.org_id}
						disabled={switchOrg.isPending}
						onChange={(e) => {
							const next = e.target.value;
							if (next && next !== user.org_id) switchOrg.mutate(next);
						}}
					>
						{orgs.map((o) => (
							<option key={o.id} value={o.id}>
								{o.name}
							</option>
						))}
					</select>
				)}
				<button
					type="button"
					className="topbar-search"
					aria-label="Search or jump to"
					onClick={() => setDialog({ kind: "find" })}
				>
					<Search size={16} aria-hidden="true" />
					<span>Search runs, projects and runners</span>
					<kbd>Ctrl K</kbd>
				</button>
				{switchOrg.isError && (
					<p className="form-err" role="alert">
						Could not switch organization: {switchOrg.error?.message}
					</p>
				)}
				<div className="topbar-end">
					<button
						type="button"
						className="icon-btn"
						aria-pressed={paused}
						aria-label={paused ? "Resume updates" : "Pause updates"}
						title={paused ? "Resume live updates" : "Pause live updates"}
						onClick={() => setPaused((v) => !v)}
					>
						{paused ? <Play size={17} /> : <Pause size={17} />}
					</button>
					<NotificationsBell />
					<button
						type="button"
						className="btn solid"
						onClick={() => setDialog({ kind: "run" })}
						aria-label="Run a workflow"
					>
						<Play size={14} aria-hidden="true" /> <span>Run a workflow</span>
					</button>
					<details className="account" ref={accountRef}>
						<summary aria-label="Account" title={user.email}>
							{(user.name || user.email).slice(0, 1).toUpperCase()}
						</summary>
						<div className="account-menu">
							<p>
								<b>{user.name || user.email}</b>
								{user.name && <small>{user.email}</small>}
							</p>
							<button type="button" onClick={() => chooseTheme(dark ? "paper" : "ink")}>
								{dark ? <Sun size={16} /> : <Moon size={16} />}
								{dark ? "Use light theme" : "Use dark theme"}
							</button>
							<button
								type="button"
								onClick={async () => {
									await logout();
									nav("/login");
								}}
							>
								<LogOut size={16} /> Sign out
							</button>
							<SourceLink version={update?.current} />
						</div>
					</details>
				</div>
			</header>
			<main className="fan-main" id="fan-main">
				<div className={full ? "fan-container full" : "fan-container"}>
					<Outlet context={shell} />
				</div>
			</main>
			<nav className="fan-bottom" aria-label="Mobile navigation">
				{PRIMARY_NAV.map(primary)}
			</nav>
			{dialog?.kind === "find" && <CommandK onClose={() => setDialog(null)} />}
			{dialog?.kind === "run" && (
				<RunWorkflowDialog
					defaultProject={dialog.project}
					onClose={() => setDialog(null)}
					onStarted={(run) => {
						setDialog(null);
						nav(`/runs/${run.id}`);
					}}
				/>
			)}
		</div>
	);
}

const ALL_PAGES = [
	{ to: "/", label: "Overview", sub: "Issues, live timeline and project health" },
	{ to: "/runs", label: "Runs", sub: "Every run, grouped by push" },
	{ to: "/projects", label: "Projects", sub: "Repositories and their workflows" },
	{ to: "/runners", label: "Fleet", sub: "Runners, slots and locations" },
	{ to: "/settings", label: "Settings", sub: "Instance policy, GitHub App, tokens, audit" },
	{ to: "/usage", label: "Usage", sub: "Runner minutes and failure breakdown" },
	{ to: "/secrets", label: "Secrets", sub: "Encrypted secrets and project variables" },
	{ to: "/environments", label: "Environments", sub: "Protection rules and deployment approvals" },
	{ to: "/artifacts", label: "Artifacts", sub: "Build outputs retained by KERN" },
	{ to: "/cache", label: "Cache", sub: "Shared actions cache entries" },
	{ to: "/deliveries", label: "Webhooks", sub: "Inbound GitHub deliveries" },
	{ to: "/auth/cli", label: "Authorize CLI", sub: "Approve a pending CLI session" },
];

function CommandK({ onClose }: { onClose: () => void }) {
	const nav = useNavigate();
	const [q, setQ] = useState("");
	const [sel, setSel] = useState(0);
	const listRef = useRef<HTMLUListElement>(null);
	const { data: projects } = useQuery({
		queryKey: ["projects"],
		queryFn: async () => unwrap(await client.GET("/projects")),
	});
	const { data: runs } = useQuery({
		queryKey: ["runs", "all"],
		queryFn: async () => unwrap(await client.GET("/runs", { params: { query: { limit: 50 } } })),
	});
	const { data: runners } = useQuery({
		queryKey: ["runners"],
		queryFn: async () => unwrap(await client.GET("/runners")),
	});

	const items = useMemo(() => {
		const terms = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
		const match = (hay: string) => {
			const low = hay.toLowerCase();
			return terms.every((t) => low.includes(t));
		};
		const out: {
			key: string;
			to: string;
			label: string;
			sub: string;
			tile?: string;
			state?: ReturnType<typeof runFanState>;
		}[] = [];
		for (const p of ALL_PAGES) {
			if (match(`${p.label} ${p.sub}`)) out.push({ key: `page:${p.to}`, ...p });
		}
		for (const r of runners?.runners ?? []) {
			if (match(`${r.name} ${r.hostname} ${r.geo_city} ${r.labels.join(" ")}`)) {
				out.push({
					key: `runner:${r.id}`,
					to: `/runners?runner=${r.id}`,
					label: r.name,
					sub: `Runner / ${r.status}${r.active_jobs ? ` / ${r.active_jobs} active` : ""}`,
				});
			}
		}
		for (const p of projects?.projects ?? []) {
			if (match(`${p.name} ${p.slug} ${p.repo_full_name}`)) {
				out.push({
					key: `proj:${p.id}`,
					to: `/projects/${p.slug}`,
					label: p.slug,
					sub: p.repo_full_name || p.name,
					tile: p.slug,
				});
			}
		}
		for (const r of runs?.runs ?? []) {
			if (
				match(`${r.workflow_name} #${r.run_number} ${r.project_slug} ${r.commit_message} ${r.sha}`)
			) {
				out.push({
					key: `run:${r.id}`,
					to: `/runs/${r.id}`,
					label: r.commit_message?.split("\n")[0] || `${r.workflow_name} #${r.run_number}`,
					sub: `${r.project_slug} / ${r.workflow_name} #${r.run_number}`,
					state: runFanState(r),
				});
			}
		}
		return out.slice(0, 12);
	}, [q, projects, runs, runners]);

	const active = Math.min(sel, Math.max(0, items.length - 1));
	useEffect(() => {
		listRef.current?.querySelector("button.on")?.scrollIntoView({ block: "nearest" });
	}, [active]);

	const go = (to: string) => {
		onClose();
		nav(to);
	};

	return (
		<Dialog title="Search" onClose={onClose} bare>
			<input
				className="finder-input"
				autoFocus
				value={q}
				placeholder="Page, project, runner, commit title or #number"
				aria-label="Search"
				onChange={(e) => {
					setQ(e.target.value);
					setSel(0);
				}}
				onKeyDown={(e) => {
					if (e.key === "ArrowDown") {
						e.preventDefault();
						if (items.length) setSel((active + 1) % items.length);
					} else if (e.key === "ArrowUp") {
						e.preventDefault();
						if (items.length) setSel((active - 1 + items.length) % items.length);
					} else if (e.key === "Enter" && items[active]) {
						go(items[active].to);
					}
				}}
			/>
			<ul className="found-list" ref={listRef}>
				{items.map((i, idx) => (
					<li key={i.key}>
						<button
							type="button"
							className={idx === active ? "on" : ""}
							onMouseEnter={() => setSel(idx)}
							onFocus={() => setSel(idx)}
							onClick={() => go(i.to)}
						>
							{i.tile ? (
								<ProjectTile slug={i.tile} size={24} />
							) : i.state ? (
								<StateNode state={i.state} size={18} decorative />
							) : (
								<i className="found-dot" aria-hidden="true" />
							)}
							<span className="found-text">
								<b>{i.label}</b>
								<small>{i.sub}</small>
							</span>
						</button>
					</li>
				))}
				{items.length === 0 && <li className="found-empty">Nothing matches that search.</li>}
			</ul>
		</Dialog>
	);
}

export function Row({
	children,
	onClick,
	className,
}: {
	children: ReactNode;
	onClick?: () => void;
	className?: string;
}) {
	return (
		<div
			onClick={onClick}
			className={cn(
				"flex items-center gap-3 border-b border-[var(--line)] px-6 py-2.5 last:border-0",
				onClick && "cursor-pointer hover:bg-[var(--well)]",
				className,
			)}
		>
			{children}
		</div>
	);
}
