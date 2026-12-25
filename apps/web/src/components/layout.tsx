import { Link, NavLink, Outlet, useNavigate } from "react-router-dom";
import {
	Activity,
	Building2,
	FolderGit2,
	House,
	LogOut,
	Moon,
	Search,
	Server,
	Settings2,
	Sun,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { runFanState } from "../lib/fan-adapter";
import { NotificationsBell } from "./notifications";
import { Mark, ProjectTile, StateNode, TextureDefs } from "./fan/marks";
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
	{ to: "/runs", label: "Runs", icon: Activity, end: false },
	{ to: "/projects", label: "Projects", icon: FolderGit2, end: false },
	{ to: "/runners", label: "Fleet", icon: Server, end: false },
	{ to: "/settings", label: "Settings", icon: Settings2, end: false },
] as const;

export function FanMark({ size = 20 }: { size?: number }) {
	return <Mark size={size} />;
}

export function Layout() {
	const { user, prefs, loading, logout } = useAuth();
	const qc = useQueryClient();
	const nav = useNavigate();
	const [dialog, setDialog] = useState<{ kind: "find" } | { kind: "run"; project?: string } | null>(
		null,
	);
	const [paused, setPaused] = useState(false);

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

	const links = PRIMARY_NAV.map(({ to, label, icon: Icon, end }) => {
		const activeClass = ({ isActive }: { isActive: boolean }) => (isActive ? "on" : "");
		return (
			<NavLink key={to} to={to} end={end} className={activeClass}>
				<Icon size={17} aria-hidden="true" />
				<span>{label}</span>
				{to === "/" && needsCount > 0 && (
					<em
						className="fan-badge"
						aria-label={`${needsCount} items need attention`}
						aria-live="polite"
					>
						{needsCount}
					</em>
				)}
				{to === "/runs" && runningCount > 0 && (
					<i className="fan-live-dot" title={`${runningCount} running`} aria-hidden="true" />
				)}
				{to === "/runners" && offlineCount > 0 && (
					<em
						className="fan-badge warn"
						aria-label={`${offlineCount} runners need attention`}
						aria-live="polite"
					>
						{offlineCount}
					</em>
				)}
				{to === "/settings" && update?.available && (
					<i className="fan-update-dot" title={`${update.latest} available`} aria-hidden="true" />
				)}
			</NavLink>
		);
	});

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
			<TextureDefs />
			<a href="#fan-main" className="fan-skip-link">
				Skip to content
			</a>
			<header className="fan-top">
				<Link to="/" className="fan-brand" aria-label="KERN overview">
					<span className="fan-brand-mark">
						<Mark size={20} />
					</span>
					<b>KERN</b>
				</Link>
				<nav className="fan-tabs" aria-label="Main">
					{links}
				</nav>
				<div className="fan-tools">
					{orgs.length > 1 && (
						<label className="fan-org-switch" title="Switch organization">
							<Building2 size={14} aria-hidden="true" />
							<select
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
						</label>
					)}
					{switchOrg.isError && (
						<span className="sr-only" role="alert">
							Could not switch organization: {switchOrg.error?.message}
						</span>
					)}
					<button
						type="button"
						className="fan-search-btn"
						aria-label="Search or jump to"
						onClick={() => setDialog({ kind: "find" })}
					>
						<Search size={15} aria-hidden="true" />
						<span>Search or jump to</span>
						<kbd>Ctrl K</kbd>
					</button>
					<NotificationsBell />
					<button
						type="button"
						className="icon-btn"
						onClick={() => chooseTheme(dark ? "paper" : "ink")}
						aria-label={dark ? "Use light theme" : "Use dark theme"}
						title={dark ? "Light theme" : "Dark theme"}
					>
						{dark ? <Sun size={17} /> : <Moon size={17} />}
					</button>
					<button
						type="button"
						className="icon-btn"
						title={`Sign out (${user.email})`}
						aria-label="Sign out"
						onClick={async () => {
							await logout();
							nav("/login");
						}}
					>
						<LogOut size={16} />
					</button>
				</div>
			</header>
			<main className="fan-main" id="fan-main">
				<div className="fan-container">
					<Outlet context={shell} />
				</div>
			</main>
			<nav className="fan-bottom" aria-label="Mobile navigation">
				{links}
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
	{ to: "/", label: "Overview", sub: "Live fleet topology and attention feed" },
	{ to: "/runs", label: "Runs", sub: "Dispatch strip and push-grouped history" },
	{ to: "/projects", label: "Projects", sub: "Repositories and workflow fan-out" },
	{ to: "/runners", label: "Fleet", sub: "Runners, slots, vitals, and world map" },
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
