import { Navigate, useLocation } from "react-router-dom";

/**
 * StorageRedirect keeps the old /artifacts and /cache links working after both
 * merged into /storage, carrying any filter (search, project, releases tab)
 * across instead of dropping the reader on the default tab.
 */
export function StorageRedirect({ tab }: { tab: string }) {
	const { search } = useLocation();
	const params = new URLSearchParams(search);
	if (!params.get("tab")) params.set("tab", tab);
	return <Navigate to={`/storage?${params.toString()}`} replace />;
}
