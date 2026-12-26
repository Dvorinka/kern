import { useEffect, useState, type FormEvent, type KeyboardEvent } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Eye, EyeOff, Moon, Sun } from "lucide-react";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { Door } from "../components/fan/door";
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
		<Door
			corner={
				<button
					type="button"
					className="icon-btn"
					onClick={toggleTheme}
					aria-label={`Switch to ${theme === "ink" ? "paper" : "ink"} theme`}
					title={theme === "ink" ? "Use the light theme" : "Use the dark theme"}
				>
					{theme === "ink" ? <Sun size={19} /> : <Moon size={19} />}
				</button>
			}
		>
			<form className="door-form" onSubmit={submit}>
				<header>
					<h1>Sign in</h1>
					<p>KERN on {window.location.host}</p>
				</header>
				{meta?.oidc_enabled && (
					<>
						<a
							className="btn solid"
							href={`/api/v1/auth/oidc/login?next=${encodeURIComponent(nextPath)}`}
						>
							Sign in with SSO
						</a>
						<p className="door-or">or use a local account</p>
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
				<div className="field door-pw">
					<label htmlFor="pw">Password</label>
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
						className="icon-btn"
						onClick={() => setShowPw((v) => !v)}
						aria-label={showPw ? "Hide password" : "Show password"}
						aria-pressed={showPw}
					>
						{showPw ? <EyeOff size={18} /> : <Eye size={18} />}
					</button>
				</div>
				{capsLock && (
					<p className="warn-text" id="signin-caps" role="status">
						Caps Lock is on.
					</p>
				)}
				{err && (
					<p className="form-err" id="signin-err" role="alert">
						{err}
					</p>
				)}
				<button
					className={`btn${meta?.oidc_enabled ? "" : " solid"}`}
					type="submit"
					disabled={busy}
				>
					{busy ? "Signing in" : "Sign in"}
				</button>
			</form>
			<footer className="fan-signin-foot">
				<SourceLink version={meta?.version} />
			</footer>
		</Door>
	);
}
