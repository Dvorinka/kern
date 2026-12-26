import { useMutation } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { client, unwrap } from "../../lib/client";
import { CopyLine } from "../fan/dialog";
import { Button, Input } from "../ui";

export function EnrollMachine({ onDone }: { onDone: () => void }) {
	const [minted, setMinted] = useState<{
		token: string;
		name: string;
		autoUpdate: boolean;
	} | null>(null);
	const [autoUpdate, setAutoUpdate] = useState(true);
	const [envDraft, setEnvDraft] = useState("");
	const mint = useMutation({
		mutationFn: async (body: {
			name: string;
			ttl_minutes: number;
			config?: { auto_update?: boolean; env?: Record<string, string> };
		}) => unwrap(await client.POST("/enroll-tokens", { body })),
		onSuccess: (res, body) =>
			setMinted({ token: res.token, name: body.name, autoUpdate: !!body.config?.auto_update }),
	});

	const parseEnv = (raw: string): Record<string, string> => {
		const env: Record<string, string> = {};
		for (const line of raw.split("\n")) {
			const t = line.trim();
			if (!t || t.startsWith("#")) continue;
			const eq = t.indexOf("=");
			if (eq > 0) env[t.slice(0, eq).trim()] = t.slice(eq + 1);
		}
		return env;
	};

	const submit = (e: FormEvent<HTMLFormElement>) => {
		e.preventDefault();
		const fd = new FormData(e.currentTarget);
		const env = parseEnv(envDraft);
		mint.mutate({
			name: String(fd.get("name")).trim() || "machine",
			ttl_minutes: parseInt(String(fd.get("ttl")), 10) || 60,
			config: {
				auto_update: autoUpdate,
				...(Object.keys(env).length > 0 ? { env } : {}),
			},
		});
	};

	const joinCmd = minted
		? `kern-runner join --control ${window.location.origin} --name ${minted.name} --token ${minted.token}`
		: "";
	const envFlags = envDraft
		.trim()
		.split("\n")
		.filter((l) => l.trim() && !l.trim().startsWith("#"))
		.map((l) => {
			const eq = l.indexOf("=");
			return eq > 0 ? `-e ${l.slice(0, eq).trim()}=${l.slice(eq + 1)}` : "";
		})
		.filter(Boolean)
		.join(" ");
	const dockerCmd = minted
		? `docker run -d --name kern-runner --restart always -e KERN_CONTROL_URL=${window.location.origin} -e KERN_RUNNER_JOIN_TOKEN=${minted.token} ${minted.autoUpdate ? "-e KERN_RUNNER_UPDATE=1 " : ""}-e KERN_WORK_ROOT=/opt/kern/work -e HOME=/root -e DOCKER_CONFIG=/opt/kern/work/home/.docker ${envFlags} -v /var/run/docker.sock:/var/run/docker.sock -v /opt/kern/work:/opt/kern/work -v /opt/kern/work/_cache:/kern/cache ghcr.io/dvorinka/kern-runner`
		: "";

	if (minted)
		return (
			<div className="fan-form">
				<p>
					Run one of these on {minted.name}. It appears here as soon as it connects. The token in
					the command works once.
				</p>
				<div>
					<b>With Docker</b>
					<CopyLine text={dockerCmd} />
				</div>
				<div>
					<b>With the kern-runner program</b>
					<CopyLine text={joinCmd} />
				</div>
				<div className="acts">
					<Button variant="primary" onClick={onDone}>
						Done
					</Button>
				</div>
			</div>
		);
	return (
		<form onSubmit={submit} className="form-grid two">
			<label className="field">
				Name
				<Input name="name" placeholder="linux-01" required />
			</label>
			<label className="field">
				Command works for, in minutes
				<Input name="ttl" type="number" min={1} max={1440} defaultValue={60} />
			</label>
			<label className="field wide">
				Variables for every job, one per line
				<textarea
					rows={3}
					placeholder="NODE_ENV=production"
					value={envDraft}
					onChange={(e) => setEnvDraft(e.target.value)}
				/>
			</label>
			<label className="check wide">
				<input
					type="checkbox"
					checked={autoUpdate}
					onChange={(e) => setAutoUpdate(e.target.checked)}
				/>
				Update itself when a new version is out
			</label>
			{mint.error && (
				<p className="form-err wide" role="alert">
					{mint.error.message}
				</p>
			)}
			<Button type="submit" variant="primary" disabled={mint.isPending}>
				{mint.isPending ? "Creating..." : "Create command"}
			</Button>
		</form>
	);
}
