import { Link, useLocation, useRouteError } from "react-router-dom";

export function NotFoundPage() {
	const { pathname } = useLocation();
	return (
		<div className="pg lost">
			<h1>There is no page here</h1>
			<p>
				Nothing in KERN is at <code>{pathname}</code>.
			</p>
			<Link className="btn solid" to="/">
				Open the overview
			</Link>
		</div>
	);
}

/** A page that threw, or whose code could not be fetched after an update. */
export function BrokenPage() {
	const error = useRouteError();
	return (
		<div className="pg lost" role="alert">
			<h1>This page stopped working</h1>
			<p>{error instanceof Error ? error.message : "It failed without saying why."}</p>
			<button type="button" className="btn solid" onClick={() => window.location.reload()}>
				Reload the page
			</button>
		</div>
	);
}
