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

const RAIL_PROJECTS = 7;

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
	useEffect(() => setMenuOpen(false), [pathname]);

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
			if (e.key === "Escape") setMenuOpen(false);
			if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
				e.preventDefault();
				setDialog((d) => (d?.kind === "find" ? null : { kind: "find" }));
			}
		};
		window.addEventListener("keydown", onKey);
		return () => window.removeEventListener("keydown", onKey);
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

	const railProjects = useMemo(() => {
		assignColors(projectData?.projects ?? []);
		const sums = projectData?.summaries ?? {};
		const last = (slug: string) => Date.parse(sums[slug]?.recent_runs[0]?.created_at ?? "") || 0;
		return [...(projectData?.projects ?? [])]
			.sort((a, b) => last(b.slug) - last(a.slug))
			.slice(0, RAIL_PROJECTS)
			.map((p) => {
				const sum = sums[p.slug];
				const broken = sum?.main_run?.conclusion === "failure";
				return {
					...p,
					icon: sum?.icon_path,
					flag: broken ? "broken" : sum?.active_runs ? "live" : "",
				};
			});
	}, [projectData]);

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

	const navClass = ({ isActive }: { isActive: boolean }) => (isActive ? "on" : "");
	const primary = (item: (typeof PRIMARY_NAV)[number] | (typeof WORKSPACE_NAV)[number]) => (
		<NavLink key={item.to} to={item.to} end={item.to === "/"} className={navClass}>
			<item.icon size={17} strokeWidth={1.9} aria-hidden="true" />
			<span>{item.label}</span>
			{item.to === "/" && needsCount > 0 && (
				<em className="count hold" aria-label={`${needsCount} items need attention`}>
					{needsCount}
				</em>
			)}
			{item.to === "/runs" && runningCount > 0 && (
				<em className="count live" aria-label={`${runningCount} jobs running`}>
					{runningCount}
				</em>
			)}
			{item.to === "/runners" && offlineCount > 0 && (
				<em className="count hold" aria-label={`${offlineCount} runners need attention`}>
					{offlineCount}
				</em>
			)}
			{item.to === "/settings" && update?.available && (
				<em className="count" title={`${update.latest} is available`}>
					Update
				</em>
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
				<div className="rail-top">
					<Link to="/" className="fan-brand" aria-label="KERN overview">
						<span className="fan-brand-mark">
							<Mark size={20} />
						</span>
						<b>KERN</b>
					</Link>
					<NotificationsBell />
					<button
						type="button"
						className="icon-btn rail-menu"
						aria-label={menuOpen ? "Close menu" : "Open menu"}
						aria-expanded={menuOpen}
						onClick={() => setMenuOpen((v) => !v)}
					>
						{menuOpen ? <X size={18} /> : <Menu size={18} />}
					</button>
				</div>
				<div className="rail-body">
					{orgs.length > 1 && (
						<select
							className="rail-org"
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
					{switchOrg.isError && (
						<p className="form-err" role="alert">
							Could not switch organization: {switchOrg.error?.message}
						</p>
					)}
					<button
						type="button"
						className="rail-search"
						aria-label="Search or jump to"
						onClick={() => setDialog({ kind: "find" })}
					>
						<Search size={15} aria-hidden="true" />
						<span>Search</span>
						<kbd>Ctrl K</kbd>
					</button>
					<nav className="rail-nav" aria-label="Main">
						{PRIMARY_NAV.map(primary)}
						{railProjects.length > 0 && (
							<ul className="rail-projects">
								{railProjects.map((p) => (
									<li key={p.id}>
										<NavLink to={`/projects/${p.slug}`} className={navClass}>
											<ProjectTile
												slug={p.slug}
												size={18}
												iconPath={p.icon}
												repoFullName={p.repo_full_name}
												defaultBranch={p.default_branch}
												localPath={p.local_path}
											/>
											<span>{p.name}</span>
											{p.flag && (
												<i
													className={p.flag}
													title={p.flag === "live" ? "Running now" : "Failing on main"}
												/>
											)}
										</NavLink>
									</li>
								))}
							</ul>
						)}
					</nav>
					<nav className="rail-nav" aria-label="Workspace">
						{WORKSPACE_NAV.map(primary)}
					</nav>
					<div className="rail-foot">
						<div className="rail-user">
							<span title={user.email}>{user.name || user.email}</span>
							<button
								type="button"
								className="icon-btn"
								onClick={() => chooseTheme(dark ? "paper" : "ink")}
								aria-label={dark ? "Use light theme" : "Use dark theme"}
								title={dark ? "Light theme" : "Dark theme"}
							>
								{dark ? <Sun size={16} /> : <Moon size={16} />}
							</button>
							<button
								type="button"
								className="icon-btn"
								title="Sign out"
								aria-label="Sign out"
								onClick={async () => {
									await logout();
									nav("/login");
								}}
							>
								<LogOut size={16} />
							</button>
						</div>
						<SourceLink version={update?.current} />
					</div>
				</div>
			</aside>
			<main className="fan-main" id="fan-main">
				<div className="fan-container">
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
	{ to: "/", label: "Overview", sub: "Recent runs by project, and what needs you" },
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
