import { useState, type FormEvent } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { PatternMark, TextureDefs } from "../components/fan/marks";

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
	const { data: meta } = useQuery({
		queryKey: ["meta"],
		queryFn: async () => unwrap(await client.GET("/meta")),
		retry: 0,
		staleTime: Number.POSITIVE_INFINITY,
	});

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

	return (
		<div className="fan-signin">
			<TextureDefs />
			<section className="fan-signin-stage" aria-hidden="true">
				<PatternMark />
			</section>
			<form className="fan-signin-form" onSubmit={submit}>
				<div className="fan-signin-head">
					<h1>KERN</h1>
					<p>Your workflows, on your machines.</p>
				</div>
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
					/>
				</label>
				<label className="field" htmlFor="pw">
					Password
					<input
						id="pw"
						type="password"
						required
						autoComplete="current-password"
						value={password}
						onChange={(e) => setPassword(e.target.value)}
					/>
				</label>
				{err && <p className="form-err">{err}</p>}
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
