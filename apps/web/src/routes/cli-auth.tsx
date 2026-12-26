import { useMutation, useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link, Navigate, useSearchParams } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import { useAuth } from "../lib/auth";
import { Door } from "../components/fan/door";
import { StateNode } from "../components/fan/marks";
import { Button, Input, Spinner } from "../components/ui";

function formatCode(raw: string): string {
	const clean = raw
		.toUpperCase()
		.replace(/[^A-Z0-9]/g, "")
		.slice(0, 8);
	return clean.length > 4 ? `${clean.slice(0, 4)}-${clean.slice(4)}` : clean;
}

export function CliAuthPage() {
	const { user, loading } = useAuth();
	const [params, setParams] = useSearchParams();
	const urlCode = formatCode(params.get("code") ?? "");
	const [codeInput, setCodeInput] = useState(urlCode);
	const activeCode = urlCode.length === 9 ? urlCode : "";

	const { data, isLoading, error } = useQuery({
		queryKey: ["cli-auth-lookup", activeCode],
		queryFn: async () =>
			unwrap(await client.GET("/auth/cli/lookup", { params: { query: { code: activeCode } } })),
		enabled: Boolean(user && activeCode),
		retry: false,
	});

	const [customName, setCustomName] = useState<string | null>(null);
	const [customDays, setCustomDays] = useState<number | null>(null);
	const [result, setResult] = useState<"approved" | "denied" | null>(null);

	const decide = useMutation({
		mutationFn: async (approve: boolean) =>
			unwrap(
				await client.POST("/auth/cli/approve", {
					body: {
						user_code: activeCode,
						approve,
						...(approve
							? {
									name: (customName ?? data?.name ?? "kern-cli").trim(),
									days: customDays ?? data?.days ?? 90,
								}
							: {}),
					},
				}),
			),
		onSuccess: (res) => {
			setResult(res.status === "approved" ? "approved" : "denied");
		},
	});

	if (loading) {
		return (
			<Door>
				<Spinner />
			</Door>
		);
	}

	if (!user) {
		const next = `/auth/cli${activeCode ? `?code=${encodeURIComponent(activeCode)}` : ""}`;
		return <Navigate to={`/login?next=${encodeURIComponent(next)}`} replace />;
	}

	const submitCode = (e: FormEvent) => {
		e.preventDefault();
		const formatted = formatCode(codeInput);
		if (formatted.length === 9) {
			setParams({ code: formatted });
		}
	};

	const effectiveName = customName ?? data?.name ?? "kern-cli";
	const effectiveDays = customDays ?? data?.days ?? 90;

	return (
		<Door>
			<div className="door-form">
				{result ? (
					<>
						<StateNode state={result === "approved" ? "done" : "cancelled"} size={48} decorative />
						<header>
							<h1>{result === "approved" ? "Terminal connected" : "Request denied"}</h1>
							<p>
								{result === "approved"
									? "The kern CLI has its token. You can close this tab."
									: "No token was made. If you did not start this, there is nothing else to do."}
							</p>
						</header>
						<Link to="/" className="btn">
							Open the console
						</Link>
					</>
				) : (
					<>
						<header>
							<h1>Connect a terminal</h1>
							<p>Signed in as {user.email}</p>
						</header>
						{!activeCode ? (
							<form onSubmit={submitCode} className="door-form">
								<label className="field">
									Code shown by kern auth login
									<Input
										value={codeInput}
										onChange={(e) => setCodeInput(formatCode(e.target.value))}
										placeholder="XXXX-XXXX"
										className="door-code"
										autoFocus
										autoComplete="off"
										maxLength={9}
									/>
								</label>
								<Button
									type="submit"
									variant="primary"
									disabled={formatCode(codeInput).length !== 9}
								>
									Continue
								</Button>
							</form>
						) : isLoading ? (
							<Spinner />
						) : error || !data ? (
							<>
								<p className="form-err" role="alert">
									Code {activeCode} was not found or has expired.
								</p>
								<Button
									onClick={() => {
										setCodeInput("");
										setParams({});
									}}
								>
									Enter another code
								</Button>
							</>
						) : data.status !== "pending" ? (
							<p>This code has already been {data.status}.</p>
						) : (
							<>
								<div>
									<p>
										Only continue if {data.hostname ? <b>{data.hostname}</b> : "your terminal"}{" "}
										shows this code.
									</p>
									<code className="door-code">{data.user_code}</code>
								</div>
								<label className="field">
									Name of the token
									<Input
										value={effectiveName}
										onChange={(e) => setCustomName(e.target.value)}
										placeholder="kern-cli"
									/>
								</label>
								<label className="field">
									Works for
									<select
										value={String(effectiveDays)}
										onChange={(e) => setCustomDays(parseInt(e.target.value, 10) || 0)}
									>
										<option value="30">30 days</option>
										<option value="90">90 days</option>
										<option value="365">1 year</option>
										<option value="0">Until revoked in Settings</option>
									</select>
								</label>
								{decide.error && (
									<p className="form-err" role="alert">
										{decide.error.message}
									</p>
								)}
								<div className="acts">
									<Button
										variant="primary"
										disabled={decide.isPending}
										onClick={() => decide.mutate(true)}
									>
										{decide.isPending ? "Connecting" : "Connect terminal"}
									</Button>
									<Button disabled={decide.isPending} onClick={() => decide.mutate(false)}>
										Deny
									</Button>
								</div>
							</>
						)}
					</>
				)}
			</div>
		</Door>
	);
}
