import { useEffect, useState, type FormEvent, type KeyboardEvent } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Eye, EyeOff, Moon, Sun } from "lucide-react";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { Mark } from "../components/fan/marks";
import { SourceLink } from "../components/source-link";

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
			<section className="fan-signin-stage" aria-hidden="true">
				<Mark size={820} />
				<p>Open source CI/CD on your own machines.</p>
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
						{theme === "ink" ? <Sun size={16} /> : <Moon size={16} />}
					</button>
				</div>
				<div className="fan-signin-head">
					<h1>Sign in</h1>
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
							{showPw ? <EyeOff size={16} /> : <Eye size={16} />}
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
					<SourceLink version={meta?.version} />
				</div>
			</form>
		</div>
	);
}
