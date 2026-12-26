import type { ReactNode } from "react";

/** The pages outside the console: the logo on one side, what to do on the other. */
export function Door({ corner, children }: { corner?: ReactNode; children: ReactNode }) {
	return (
		<main className="door">
			{corner && <div className="door-corner">{corner}</div>}
			<div className="fan-signin-stage" aria-hidden="true">
				<img src="/logo.svg" alt="" width="520" height="520" />
			</div>
			<div className="door-panel">{children}</div>
		</main>
	);
}
