import { useQuery } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { client, unwrap } from "../lib/client";
import { seconds } from "../lib/format";
import type { UsageResponse } from "../lib/types";
import { EmptyState, Spinner } from "../components/ui";

const WINDOWS = [7, 30, 90];
/** More bands than this and the thin ones cannot be told apart. */
const BANDS = 7;

function hours(sec: number): string {
	if (sec > 0 && sec < 1) return "<1 s";
	if (sec < 60) return `${Math.round(sec)} s`;
	const m = sec / 60;
	if (m < 60) return `${m.toFixed(0)} min`;
	const h = m / 60;
	return `${h < 100 ? h.toFixed(1) : Math.round(h).toLocaleString("en-US")} h`;
}

function usd(n: number): string {
	return n < 1 ? `$${n.toFixed(3)}` : `$${n.toFixed(2)}`;
}

export function UsagePage() {
	const [params, setParams] = useSearchParams();
	const asked = Number(params.get("days"));
	const days = WINDOWS.includes(asked) ? asked : 30;
	const { data, isLoading, error } = useQuery({
		queryKey: ["usage", days],
		queryFn: async () => unwrap(await client.GET("/usage", { params: { query: { days } } })),
	});
	const u = data?.usage;
	const t = u?.totals;
	const failures = u?.failures ?? [];
	const most = Math.max(1, ...failures.map((f) => f.count));

	return (
		<div className="pg">
			<header className="ph">
				<div>
					<h1>Usage</h1>
					{t && t.jobs > 0 && (
						<p>
							On GitHub's runners the same work would cost{" "}
							<b
								title={`${t.billable_minutes} billed minutes at ${usd(data!.rate_usd_per_min)} each. GitHub rounds every job up to a whole minute.`}
							>
								{usd(data!.hosted_equiv_usd)}
							</b>
							.
						</p>
					)}
				</div>
				<div className="chips" role="group" aria-label="Period">
					{WINDOWS.map((w) => (
						<button
							key={w}
							type="button"
							className="chip"
							aria-pressed={w === days}
							onClick={() => setParams({ days: String(w) }, { replace: true })}
						>
							{w} days
						</button>
					))}
				</div>
			</header>
			{error && (
				<p className="form-err" role="alert">
					{error.message}
				</p>
			)}
			{isLoading ? (
				<Spinner />
			) : !u || !t ? null : t.jobs === 0 ? (
				<EmptyState
					title={`No jobs in the last ${days} days`}
					hint="Once jobs run, this page shows which projects use which machines, and for how long."
				/>
			) : (
				<>
					<Flow usage={u} />
					<Days daysList={u.days ?? []} days={days} />
					<div className={failures.length > 0 ? "use-end" : undefined}>
						{failures.length > 0 && (
							<section>
								<h2 className="sec sec-head">Why steps failed</h2>
								<ul className="causes">
									{failures.map((f) => (
										<li key={f.kind}>
											<Link to={`/runs?classification=${encodeURIComponent(f.kind)}`}>
												{sentence(f.kind)}
											</Link>
											<span className="meter" aria-hidden="true">
												<i style={{ width: `${Math.max(4, (f.count / most) * 100)}%` }} />
											</span>
											<b className="num">{f.count}</b>
											<small>{f.fixable > 0 && `${f.fixable} with a known fix`}</small>
										</li>
									))}
								</ul>
							</section>
						)}
						<dl className="figures">
							<div title={`${t.runs_success} of ${t.runs} runs`}>
								<dt>Runs passed</dt>
								<dd>{t.runs > 0 ? `${Math.round((t.runs_success / t.runs) * 100)}%` : "None"}</dd>
							</div>
							<div>
								<dt>Typical job</dt>
								<dd>{t.job_median_seconds > 0 ? seconds(t.job_median_seconds) : "None"}</dd>
							</div>
							<div title="From queued to started">
								<dt>Typical wait</dt>
								<dd>{t.queue_median_seconds > 0 ? seconds(t.queue_median_seconds) : "None"}</dd>
							</div>
						</dl>
					</div>
				</>
			)}
		</div>
	);
}

const sentence = (kind: string) => {
	const s = kind.replace(/_/g, " ");
	return s.charAt(0).toUpperCase() + s.slice(1);
};

interface Band {
	key: string;
	name: string;
	sec: number;
	to?: string;
}

/** The biggest few, and everything else as one band, so the widths still add up. */
function bands(all: Band[], noun: string): Band[] {
	const sorted = all.filter((b) => b.sec > 0).sort((a, b) => b.sec - a.sec);
	if (sorted.length <= BANDS) return sorted;
	const rest = sorted.slice(BANDS - 1);
	return [
		...sorted.slice(0, BANDS - 1),
		{
			key: "rest",
			name: `${rest.length} more ${noun}`,
			sec: rest.reduce((n, b) => n + b.sec, 0),
		},
	];
}

/** Projects flow through the hub to the machines that ran them; width is time. */
function Flow({ usage }: { usage: UsageResponse["usage"] }) {
	const [box, setBox] = useState<HTMLElement | null>(null);
	const [w, setW] = useState(0);
	const [hot, setHot] = useState<string | null>(null);
	useLayoutEffect(() => {
		if (!box) return;
		const measure = () => setW(box.clientWidth);
		measure();
		const ro = new ResizeObserver(measure);
		ro.observe(box);
		return () => ro.disconnect();
	}, [box]);

	const total = Math.max(1, usage.totals.runner_seconds);
	const sides = [
		bands(
			(usage.projects ?? []).map((p) => ({
				key: `p-${p.slug}`,
				name: p.name || p.slug,
				sec: p.seconds,
				to: `/projects/${p.slug}`,
			})),
			"projects",
		),
		bands(
			(usage.runners ?? []).map((r) => ({
				key: `r-${r.name}`,
				name: r.name,
				sec: r.seconds,
				to: `/runners?q=${encodeURIComponent(r.name)}`,
			})),
			"machines",
		),
	];
	const H = 400;
	const label = Math.min(280, w * 0.24);
	const drawn = sides.flatMap((side, s) => {
		const dir = s === 0 ? -1 : 1;
		const sum = side.reduce((n, b) => n + b.sec, 0);
		// Both sides describe the same time, so each fills the same height of the hub.
		const k = 160 / Math.max(sum, total);
		let at = H / 2 - (sum * k) / 2;
		return side.map((b, i) => {
			const thick = b.sec * k;
			const hubY = at + thick / 2;
			at += thick;
			const y = side.length > 1 ? 34 + (i * (H - 68)) / (side.length - 1) : H / 2;
			const x = s === 0 ? label : w - label;
			const reach = Math.abs(w / 2 - x) - 70;
			return {
				...b,
				y,
				dir,
				thick: Math.max(3, thick - 2),
				d: `M${x} ${y}C${x - dir * reach * 0.5} ${y} ${w / 2 + dir * (70 + reach * 0.45)} ${hubY} ${w / 2 + dir * 70} ${hubY}`,
			};
		});
	});

	return (
		<section
			ref={setBox}
			className={`usage-flow${hot ? " dim" : ""}`}
			aria-label="Time from projects to machines"
		>
			<svg aria-hidden="true">
				{w > 0 &&
					drawn.map((b) => (
						<path
							key={b.key}
							d={b.d}
							strokeWidth={b.thick}
							className={hot === b.key ? "hot" : undefined}
							onMouseEnter={() => setHot(b.key)}
							onMouseLeave={() => setHot(null)}
						/>
					))}
			</svg>
			{[-1, 1].map((dir) => (
				<ul
					key={dir}
					className={dir < 0 ? "from" : "to"}
					aria-label={dir < 0 ? "Projects" : "Machines"}
				>
					{drawn
						.filter((b) => b.dir === dir)
						.map((b) => (
							<li
								key={b.key}
								style={{ top: b.y, width: label - 18 }}
								onMouseEnter={() => setHot(b.key)}
								onMouseLeave={() => setHot(null)}
							>
								{b.to ? (
									<Link to={b.to} onFocus={() => setHot(b.key)} onBlur={() => setHot(null)}>
										{b.name}
									</Link>
								) : (
									<b>{b.name}</b>
								)}
								<span>{hours(b.sec)}</span>
							</li>
						))}
				</ul>
			))}
			<div className="hub">
				<b>{hours(total).split(" ")[0]}</b>
				<small>{{ s: "seconds", min: "minutes", h: "hours" }[hours(total).split(" ")[1]!]}</small>
			</div>
		</section>
	);
}

function Days({ daysList, days }: { daysList: UsageResponse["usage"]["days"]; days: number }) {
	// Days without a job still take their place, so the row reads as a calendar.
	const buckets = useMemo(() => {
		const byDate = new Map(daysList.map((d) => [d.date.slice(0, 10), d]));
		return Array.from({ length: days }, (_, i) => {
			const d = new Date();
			d.setDate(d.getDate() - (days - 1 - i));
			const date = d.toISOString().slice(0, 10);
			const row = byDate.get(date);
			return {
				date,
				label: d.toLocaleDateString("en-US", { month: "short", day: "numeric" }),
				mins: row?.billable_minutes ?? 0,
				failed: row?.failed_jobs ?? 0,
			};
		});
	}, [daysList, days]);
	const max = Math.max(1, ...buckets.map((b) => b.mins));
	const step = days <= 7 ? 1 : Math.ceil(days / 6);
	return (
		<section className="days" aria-label="Minutes per day">
			<h2 className="sec sec-head">Minutes per day</h2>
			<div className={days > 40 ? "tight" : undefined}>
				{buckets.map((b, i) => {
					const back = buckets.length - 1 - i;
					const says = `${back === 0 ? "Today" : b.label}: ${b.mins} minutes${b.failed ? `, ${b.failed} failed jobs` : ""}`;
					return (
						<Link key={b.date} to={`/runs?day=${b.date}`} title={says} aria-label={says}>
							<i style={{ height: `${Math.max(b.mins > 0 ? 6 : 2, (b.mins / max) * 100)}%` }} />
							{back % step === 0 && <span>{back === 0 ? "Today" : b.label}</span>}
						</Link>
					);
				})}
			</div>
		</section>
	);
}
