import { useEffect, useState, type FormEvent, type KeyboardEvent } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { HeroFanMark, KINDS, Mark, TextureDefs } from "../components/fan/marks";
import type { FanKind } from "../lib/fan-adapter";

const FEATURES: { title: string; body: string }[] = [
	{
		title: "Your workflows, unchanged",
		body: "Standard .github/workflows YAML: needs DAGs, matrices, concurrency, approvals.",
	},
	{
		title: "Your machines",
		body: "Runners enroll with a one-time token and poll outbound-only. Any Docker host becomes capacity.",
	},
	{
		title: "One binary + Postgres",
		body: "No message queue, no Kubernetes. The API also serves this dashboard.",
	},
];

function useTheme(): [string, () => void] {
	const [theme, setTheme] = useState(() => document.documentElement.dataset.theme ?? "paper");
	const toggle = () => {
		const next = theme === "ink" ? "paper" : "ink";
		document.documentElement.dataset.theme = next;
		try {
			localStorage.setItem("kern-theme", next);
		} catch {
			// private mode: theme still applies for the session
		}
		setTheme(next);
	};
	return [theme, toggle];
}

export function LoginPage() {
	const { login } = useAuth();
	const nav = useNavigate();
	const [params] = useSearchParams();
	const rawNext = params.get("next") ?? "";
	const nextPath = rawNext.startsWith("/") && !rawNext.startsWith("//") ? rawNext : "/";
	const [email, setEmail] = useState("");
	const [password, setPassword] = useState("");
	const [err, setErr] = useState("");
	const [busy, setBusy] = useState(false);
	const [showPw, setShowPw] = useState(false);
	const [capsLock, setCapsLock] = useState(false);
	const [hoverKind, setHoverKind] = useState<FanKind | null>(null);
	const [pinnedKind, setPinnedKind] = useState<FanKind | null>(null);
	const activeKind = hoverKind ?? pinnedKind;
	const [theme, toggleTheme] = useTheme();
	const { data: meta } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
		retry: 0,
		staleTime: Number.POSITIVE_INFINITY,
	});

	useEffect(() => {
		document.title = "Sign in - KERN";
		return () => {
			document.title = "KERN";
		};
	}, []);

	const submit = async (e: FormEvent) => {
		e.preventDefault();
		setBusy(true);
		setErr("");
		try {
			await login(email, password);
			nav(nextPath, { replace: true });
		} catch {
			setErr("Invalid email or password.");
		} finally {
			setBusy(false);
		}
	};

	const capsCheck = (e: KeyboardEvent) => {
		setCapsLock(e.getModifierState("CapsLock"));
	};

	return (
		<div className="fan-signin">
			<TextureDefs />
			<section className="fan-signin-stage" aria-label="About KERN">
				<div className="fan-signin-hero">
					<HeroFanMark
						activeKind={activeKind}
						onHoverKind={setHoverKind}
						onToggleKind={(kind) => setPinnedKind((prev) => (prev === kind ? null : kind))}
					/>
					<ul className="legend hero-legend" aria-label="What the fills mean">
						{KINDS.map((k) => (
							<li key={k.kind}>
								<button
									type="button"
									className={`hero-legend-btn${activeKind === k.kind ? " on" : ""}`}
									aria-pressed={activeKind === k.kind}
									onMouseEnter={() => setHoverKind(k.kind)}
									onMouseLeave={() => setHoverKind(null)}
									onFocus={() => setHoverKind(k.kind)}
									onBlur={() => setHoverKind(null)}
									onClick={() => setPinnedKind((prev) => (prev === k.kind ? null : k.kind))}
								>
									<span className={`hero-swatch hero-swatch-${k.kind}`} aria-hidden="true" />
									{k.label}
								</button>
							</li>
						))}
					</ul>
				</div>
				<div className="fan-signin-features">
					{FEATURES.map((f) => (
						<div key={f.title} className="fan-signin-feature">
							<b>{f.title}</b>
							<p>{f.body}</p>
						</div>
					))}
				</div>
				<div className="fan-signin-meta" aria-live="polite">
					<span className="fan-signin-badge">Self-hosted control plane</span>
					{meta?.version && <code className="fan-signin-badge mono">{meta.version}</code>}
					{meta?.env && <code className="fan-signin-badge mono">{meta.env}</code>}
				</div>
			</section>
			<form className="fan-signin-form" onSubmit={submit} noValidate={false}>
				<div className="fan-signin-brandrow">
					<span className="fan-signin-brand">
						<span className="fan-brand-mark">
							<Mark size={17} />
						</span>
						<b>KERN</b>
					</span>
					<button
						type="button"
						className="icon-btn fan-signin-theme"
						onClick={toggleTheme}
						aria-label={`Switch to ${theme === "ink" ? "paper" : "ink"} theme`}
						title={`Switch to ${theme === "ink" ? "paper" : "ink"} theme`}
					>
						{theme === "ink" ? (
							<svg
								width="15"
								height="15"
								viewBox="0 0 24 24"
								fill="none"
								stroke="currentColor"
								strokeWidth="2"
								strokeLinecap="round"
								aria-hidden="true"
							>
								<circle cx="12" cy="12" r="4" />
								<path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41" />
							</svg>
						) : (
							<svg
								width="15"
								height="15"
								viewBox="0 0 24 24"
								fill="none"
								stroke="currentColor"
								strokeWidth="2"
								strokeLinecap="round"
								strokeLinejoin="round"
								aria-hidden="true"
							>
								<path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z" />
							</svg>
						)}
					</button>
				</div>
				<div className="fan-signin-head">
					<h1>Sign in</h1>
					<p>Your workflows, on your machines.</p>
				</div>
				{meta?.oidc_enabled && (
					<>
						<a
							className="btn solid fan-signin-submit fan-signin-sso"
							href={`/api/v1/auth/oidc/login?next=${encodeURIComponent(nextPath)}`}
						>
							Sign in with SSO
						</a>
						<div className="fan-signin-divider" role="separator">
							<span>or use a local account</span>
						</div>
					</>
				)}
				<label className="field" htmlFor="em">
					Email
					<input
						id="em"
						type="email"
						required
						autoFocus
						autoComplete="email"
						value={email}
						onChange={(e) => setEmail(e.target.value)}
						aria-invalid={err ? true : undefined}
						aria-describedby={err ? "signin-err" : undefined}
					/>
				</label>
				<label className="field" htmlFor="pw">
					Password
					<span className="fan-signin-pwwrap">
						<input
							id="pw"
							type={showPw ? "text" : "password"}
							required
							autoComplete="current-password"
							value={password}
							onChange={(e) => setPassword(e.target.value)}
							onKeyDown={capsCheck}
							onKeyUp={capsCheck}
							aria-invalid={err ? true : undefined}
							aria-describedby={err ? "signin-err" : capsLock ? "signin-caps" : undefined}
						/>
						<button
							type="button"
							className="fan-signin-pwtoggle"
							onClick={() => setShowPw((v) => !v)}
							aria-label={showPw ? "Hide password" : "Show password"}
							aria-pressed={showPw}
						>
							{showPw ? (
								<svg
									width="15"
									height="15"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									strokeWidth="2"
									strokeLinecap="round"
									strokeLinejoin="round"
									aria-hidden="true"
								>
									<path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19" />
									<path d="M14.12 14.12a3 3 0 1 1-4.24-4.24" />
									<path d="M1 1l22 22" />
								</svg>
							) : (
								<svg
									width="15"
									height="15"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									strokeWidth="2"
									strokeLinecap="round"
									strokeLinejoin="round"
									aria-hidden="true"
								>
									<path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
									<circle cx="12" cy="12" r="3" />
								</svg>
							)}
						</button>
					</span>
				</label>
				{capsLock && (
					<p className="fan-signin-caps" id="signin-caps" role="status">
						Caps Lock is on.
					</p>
				)}
				{err && (
					<p className="form-err" id="signin-err" role="alert">
						{err}
					</p>
				)}
				<button className="btn solid fan-signin-submit" type="submit" disabled={busy}>
					{busy ? "Signing in..." : "Sign in"}
				</button>
				<div className="fan-signin-foot">
					<span>Self-hosted control plane</span>
					{meta?.version && <code>{meta.version}</code>}
				</div>
			</form>
		</div>
	);
}
