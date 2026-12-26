import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import { ChevronUp, LogOut, Moon, Pause, Play, Search, Sun } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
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

const PAGES = [
	{ to: "/", label: "Overview", group: 0, first: true },
	{ to: "/runs", label: "Runs", group: 0, first: true },
	{ to: "/projects", label: "Projects", group: 0, first: true },
	{ to: "/runners", label: "Fleet", group: 0, first: true },
	{ to: "/environments", label: "Environments", group: 1, first: false },
	{ to: "/artifacts", label: "Artifacts", group: 1, first: false },
	{ to: "/cache", label: "Cache", group: 1, first: false },
	{ to: "/usage", label: "Usage", group: 1, first: false },
	{ to: "/secrets", label: "Secrets", group: 2, first: false },
	{ to: "/deliveries", label: "Webhooks", group: 2, first: false },
	{ to: "/settings", label: "Settings", group: 2, first: false },
	{ to: "/connect", label: "Connect", group: 2, first: false },
] as const;

export function Layout() {
	const { user, prefs, loading, logout } = useAuth();
	const qc = useQueryClient();
	const nav = useNavigate();
	const [dialog, setDialog] = useState<
		{ kind: "find" } | { kind: "menu" } | { kind: "run"; project?: string } | null
	>(null);
	const [paused, setPaused] = useState(false);
	const { pathname } = useLocation();
	const accountRef = useRef<HTMLDetailsElement>(null);
	useEffect(() => {
		accountRef.current?.removeAttribute("open");
	}, [pathname]);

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
			if (e.key === "Escape") {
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

	if (loading || !user) {
		return (
			<div className="fan-loading" role="status" aria-label="Loading KERN">
				<span className="fan-loading-mark">
					<Mark size={64} />
				</span>
				<span className="fan-loading-word">KERN</span>
				<span className="fan-loading-hint">Loading your console...</span>
			</div>
		);
	}

	// A dot, never a number: the dock must not change width while you use it.
	const alerts: Record<string, string | false | undefined> = {
		"/": needsCount > 0 && `${needsCount} to resolve`,
		"/runs": runningCount > 0 && `${runningCount} jobs running`,
		"/runners": offlineCount > 0 && `${offlineCount} machines need attention`,
		"/settings": update?.available && `${update.latest} is available`,
	};
	const link = (item: (typeof PAGES)[number]) => (
		<NavLink
			key={item.to}
			to={item.to}
			end={item.to === "/"}
			className={({ isActive }) =>
				cn(
					!item.first && "dock-later",
					!item.first && item.to === "/environments" && "dock-gap",
					isActive && "on",
				)
			}
			onClick={() => setDialog(null)}
		>
			{item.label}
			{alerts[item.to] && (
				<i
					className={item.to === "/runs" ? "live" : undefined}
					role="img"
					aria-label={alerts[item.to] || undefined}
					title={alerts[item.to] || undefined}
				/>
			)}
		</NavLink>
	);
	const current = [...PAGES]
		.reverse()
		.find((p) => (p.to === "/" ? pathname === "/" : pathname.startsWith(p.to)));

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
			{switchOrg.isError && (
				<p className="shell-err" role="alert">
					Could not switch organization: {switchOrg.error?.message}
				</p>
			)}
			<main className="fan-main" id="fan-main">
				<Outlet context={shell} />
			</main>
			<div className="dock">
				<Link to="/" className="dock-brand" aria-label="KERN overview">
					<Mark size={30} />
					<b>KERN</b>
				</Link>
				<nav aria-label="Main">
					{PAGES.map(link)}
					<button
						type="button"
						className={cn("dock-more", current && !current.first && "on")}
						aria-haspopup="dialog"
						onClick={() => setDialog({ kind: "menu" })}
					>
						<span className="dock-more-wide">More</span>
						<span className="dock-more-small">{current?.label ?? "Pages"}</span>
						<ChevronUp size={16} strokeWidth={2.6} aria-hidden="true" />
					</button>
				</nav>
				<button
					type="button"
					className="dock-icon"
					aria-label="Search or jump to"
					title="Search (Ctrl K)"
					onClick={() => setDialog({ kind: "find" })}
				>
					<Search size={20} strokeWidth={2.4} aria-hidden="true" />
				</button>
				<NotificationsBell />
				<button
					type="button"
					className="dock-run"
					onClick={() => setDialog({ kind: "run" })}
					aria-label="Run a workflow"
				>
					Run workflow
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
						{orgs.length > 1 && (
							<label className="account-org">
								Organization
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
						<button type="button" onClick={() => chooseTheme(dark ? "paper" : "ink")}>
							{dark ? <Sun size={18} /> : <Moon size={18} />}
							{dark ? "Use light theme" : "Use dark theme"}
						</button>
						<button type="button" aria-pressed={paused} onClick={() => setPaused((v) => !v)}>
							{paused ? <Play size={18} /> : <Pause size={18} />}
							{paused ? "Resume updates" : "Pause updates"}
						</button>
						<button
							type="button"
							onClick={async () => {
								await logout();
								nav("/login");
							}}
						>
							<LogOut size={18} /> Sign out
						</button>
						<SourceLink version={update?.current} />
					</div>
				</details>
			</div>
			{dialog?.kind === "menu" && (
				<Dialog title="Pages" onClose={() => setDialog(null)} sheet>
					<nav className="sheet-pages" aria-label="All pages">
						{[0, 1, 2].map((g) => (
							<div key={g}>{PAGES.filter((p) => p.group === g).map(link)}</div>
						))}
					</nav>
					<button type="button" className="dock-run" onClick={() => setDialog({ kind: "run" })}>
						Run a workflow
					</button>
				</Dialog>
			)}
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
	{ to: "/", label: "Overview", sub: "What needs you and what is running" },
	{ to: "/runs", label: "Runs", sub: "Every run, newest first" },
	{ to: "/projects", label: "Projects", sub: "Repositories and their workflows" },
	{ to: "/runners", label: "Fleet", sub: "Your machines, their load and where they are" },
	{ to: "/settings", label: "Settings", sub: "Your account, members, GitHub and tokens" },
	{ to: "/connect", label: "Connect", sub: "MCP clients, scoped agent tokens and snippets" },
	{ to: "/usage", label: "Usage", sub: "Machine time, cost and why runs fail" },
	{ to: "/secrets", label: "Secrets", sub: "Encrypted secrets and project variables" },
	{ to: "/environments", label: "Environments", sub: "Protection rules and deployment approvals" },
	{ to: "/artifacts", label: "Artifacts", sub: "Build outputs retained by KERN" },
	{ to: "/cache", label: "Cache", sub: "Shared actions cache entries" },
	{ to: "/deliveries", label: "Webhooks", sub: "What GitHub sent and how it was handled" },
	{ to: "/auth/cli", label: "Authorize CLI", sub: "Let the command line sign in as you" },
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
					sub: `${r.status}${r.active_jobs ? `, ${r.active_jobs} running` : ""}`,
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
					sub: `${r.project_slug}, ${r.workflow_name} #${r.run_number}`,
					state: runFanState(r),
				});
			}
		}
		return out.slice(0, 20);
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
		<Dialog title="Search" onClose={onClose} sheet>
			<input
				className="finder-input"
				autoFocus
				value={q}
				placeholder="Page, project, machine, commit title or #number"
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
								<ProjectTile slug={i.tile} size={28} />
							) : i.state ? (
								<StateNode state={i.state} size={28} decorative />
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
