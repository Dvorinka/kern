import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { fmtSecs, runElapsedSeconds, runFanState } from "../../lib/fan-adapter";
import { refName, relTime } from "../../lib/format";
import type { Run } from "../../lib/types";
import { STATE_WORD } from "../fan/marks";

/** Recent runs as bars: height is how long, colour is how it went. Oldest first. */
export function RunChart({
	runs,
	median,
	children,
}: {
	runs: Run[];
	median: number | null;
	children?: ReactNode;
}) {
	const bars = [...runs].reverse();
	const [at, setAt] = useState<string | null>(null);
	const secs = bars.map((r) => runElapsedSeconds(r));
	const top = Math.max(1, median ?? 0, ...secs) * 1.06;
	const shown = bars.find((r) => r.id === at) ?? bars.at(-1);
	if (!shown) return null;
	const state = runFanState(shown);
	return (
		<section className="runchart" aria-label="Recent runs" onPointerLeave={() => setAt(null)}>
			<header>
				{children}
				<p className="runchart-now">
					<b>{shown.commit_message?.split("\n")[0] || shown.workflow_name}</b>
					<span>
						{shown.workflow_name} #{shown.run_number} on {refName(shown.ref)}{" "}
						{STATE_WORD[state].toLowerCase()}
						{state === "done" || state === "failed" ? " in " : ", "}
						{fmtSecs(runElapsedSeconds(shown))}, {relTime(shown.created_at)}
					</span>
				</p>
			</header>
			<div className="runchart-bars">
				{median != null && median > 0 && (
					<div className="runchart-median" style={{ bottom: `${(median / top) * 100}%` }}>
						<span>Typical {fmtSecs(median)}</span>
					</div>
				)}
				{bars.map((r, i) => {
					const st = runFanState(r);
					return (
						<Link
							key={r.id}
							to={`/runs/${r.id}`}
							className={r.id === shown.id ? `${st} on` : st}
							onPointerEnter={() => setAt(r.id)}
							onFocus={() => setAt(r.id)}
							aria-label={`${r.workflow_name} #${r.run_number}, ${STATE_WORD[st]}, ${fmtSecs(secs[i]!)}`}
						>
							<i style={{ height: `${Math.max(3, (secs[i]! / top) * 100)}%` }} />
						</Link>
					);
				})}
			</div>
		</section>
	);
}
