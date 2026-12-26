import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { client, unwrap } from "../../lib/client";
import { relTime } from "../../lib/format";
import type { Invite, InviteCreateResponse } from "../../lib/types";
import { CopyLine, Dialog } from "../fan/dialog";
import { Button, EmptyState, Input, Spinner } from "../ui";

type InviteProfile = "viewer" | "contributor" | "maintainer";

// InvitesCard creates single-use, GitHub-verified contributor links and
// lists their lifecycle. Admin role plus admin token scope is enforced by the
// caller; the mutation still relies on the server's scope checks.
export function InvitesCard({ slug }: { slug: string }) {
	const qc = useQueryClient();
	const [created, setCreated] = useState<InviteCreateResponse | null>(null);
	const [revokeTarget, setRevokeTarget] = useState<Invite | null>(null);

	const { data, isLoading, error } = useQuery({
		queryKey: ["invites", slug],
		queryFn: async () =>
			unwrap(
				await client.GET("/projects/{project}/invites", {
					params: { path: { project: slug } },
				}),
			),
	});
	const create = useMutation({
		mutationFn: async (body: {
			profile: InviteProfile;
			pull_request: number;
			github_login: string;
			token_ttl: string;
			invite_ttl: string;
			max_concurrent_jobs: number;
		}) =>
			unwrap(
				await client.POST("/projects/{project}/invites", {
					params: { path: { project: slug } },
					body,
				}),
			),
		onSuccess: (res) => {
			setCreated(res);
			qc.invalidateQueries({ queryKey: ["invites", slug] });
		},
	});
	const revoke = useMutation({
		mutationFn: async (id: string) =>
			unwrap(
				await client.DELETE("/projects/{project}/invites/{id}", {
					params: { path: { project: slug, id } },
				}),
			),
		onSuccess: () => {
			setRevokeTarget(null);
			qc.invalidateQueries({ queryKey: ["invites", slug] });
		},
	});

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		create.mutate({
			profile: (String(fd.get("profile") ?? "contributor") || "contributor") as InviteProfile,
			pull_request: Math.max(0, Number(fd.get("pull_request") ?? 0) || 0),
			github_login: String(fd.get("github_login") ?? "")
				.trim()
				.replace(/^@/, ""),
			invite_ttl: String(fd.get("invite_ttl") ?? "168h"),
			token_ttl: String(fd.get("token_ttl") ?? "72h"),
			max_concurrent_jobs: Math.min(
				8,
				Math.max(1, Number(fd.get("max_concurrent_jobs") ?? 1) || 1),
			),
		});
	};

	const invites = data?.invites ?? [];
	const tone: Record<string, string> = { pending: "approval", claimed: "done" };
	return (
		<>
			<section className="panel pad">
				<h2 className="sec">Invite a contributor</h2>
				<p className="mute">
					One link, for one person, checked against their GitHub account. Leave the login empty and
					give a PR number to invite the author of that pull request.
				</p>
				<form onSubmit={submit} className="form-grid">
					<label className="field">
						GitHub login
						<Input name="github_login" placeholder="octocat" />
					</label>
					<label className="field">
						PR #
						<Input name="pull_request" type="number" min={0} placeholder="120" />
					</label>
					<label className="field">
						Profile
						<select name="profile" defaultValue="contributor" className="fsel">
							<option value="viewer">Viewer, read only</option>
							<option value="contributor">Contributor, one PR</option>
							<option value="maintainer">Maintainer, whole project</option>
						</select>
					</label>
					<label className="field">
						Link works for
						<select name="invite_ttl" defaultValue="168h" className="fsel">
							<option value="24h">24 hours</option>
							<option value="72h">3 days</option>
							<option value="168h">7 days</option>
							<option value="720h">30 days</option>
						</select>
					</label>
					<label className="field">
						Access lasts
						<select name="token_ttl" defaultValue="72h" className="fsel">
							<option value="1h">1 hour</option>
							<option value="24h">24 hours</option>
							<option value="72h">3 days</option>
							<option value="168h">7 days</option>
							<option value="720h">30 days</option>
						</select>
					</label>
					<label className="field">
						Jobs at once
						<Input name="max_concurrent_jobs" type="number" min={1} max={8} defaultValue={1} />
					</label>
					<Button type="submit" variant="primary" disabled={create.isPending}>
						{create.isPending ? "Creating..." : "Create invite"}
					</Button>
				</form>
				{create.error && (
					<p className="form-err" role="alert">
						{create.error.message}
					</p>
				)}
				{created && (
					<div className="made" data-testid="invite-created">
						<b>Invite created for @{created.invite.github_login}</b>
						<p className="mute">Copy this link now. The secret in it is not shown again.</p>
						<CopyLine text={created.url} label="Copy link" />
						<CopyLine text={created.accept_command} label="Copy command" />
						{!created.device_flow && (
							<p className="warn-text">
								GitHub device flow is not configured on this instance. The link cannot be claimed
								until KERN_GITHUB_CLIENT_ID is set.
							</p>
						)}
					</div>
				)}
			</section>
			{isLoading ? (
				<Spinner />
			) : error ? (
				<p className="form-err">{error.message}</p>
			) : invites.length === 0 ? (
				<EmptyState
					title="No invites yet"
					hint="An invite gives a contributor access to this project without adding them to the organization."
				/>
			) : (
				<ul className="rows">
					{invites.map((inv) => (
						<li key={inv.id} data-testid={`invite-row-${inv.id}`}>
							<span className={`nd s ${tone[inv.state] ?? "off"}`} aria-hidden="true" />
							<div>
								<b>@{inv.github_login}</b>
								<small>
									{inv.profile},{" "}
									{inv.pull_request > 0 ? `PR #${inv.pull_request}` : "whole project"}
								</small>
							</div>
							<span>{inv.state}</span>
							<span>
								{Date.parse(inv.expires_at) > Date.now() ? "Expires" : "Expired"}{" "}
								{relTime(inv.expires_at)}
							</span>
							<Button
								size="sm"
								disabled={revoke.isPending || inv.state === "revoked"}
								title={inv.state === "revoked" ? "Invite already revoked" : undefined}
								onClick={() => setRevokeTarget(inv)}
							>
								Revoke
							</Button>
						</li>
					))}
				</ul>
			)}
			{revokeTarget && (
				<Dialog title="Revoke this invite?" onClose={() => setRevokeTarget(null)}>
					<p>
						{revokeTarget.state === "claimed"
							? `@${revokeTarget.github_login} loses access right away: the API token from this invite is deleted.`
							: `@${revokeTarget.github_login} can no longer use the link.`}
					</p>
					{revoke.error && (
						<p className="form-err" role="alert">
							{revoke.error.message}
						</p>
					)}
					<div className="acts dialog-acts">
						<Button
							variant="danger"
							disabled={revoke.isPending}
							onClick={() => revoke.mutate(revokeTarget.id)}
						>
							{revoke.isPending ? "Revoking..." : "Revoke invite"}
						</Button>
						<Button onClick={() => setRevokeTarget(null)}>Keep it</Button>
					</div>
				</Dialog>
			)}
		</>
	);
}
