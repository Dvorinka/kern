import { StrictMode, Suspense, lazy } from "react";
import { createRoot } from "react-dom/client";
import { createBrowserRouter, Navigate, RouterProvider } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import "./index.css";
import "./styles/shell.css";
import "./styles/overview.css";
import "./styles/runs.css";
import "./styles/pages.css";
import "./styles/fleet.css";
import { AuthProvider } from "./lib/auth";
import { ApiError } from "./lib/client";
import { Layout } from "./components/layout";
import { Spinner } from "./components/ui";
import { BrokenPage, NotFoundPage } from "./routes/not-found";
import { StorageRedirect } from "./routes/storage-redirect";

// Route-level code splitting keeps the initial JS bundle lean and fast.
const LoginPage = lazy(() => import("./routes/login").then((m) => ({ default: m.LoginPage })));
const CliAuthPage = lazy(() =>
	import("./routes/cli-auth").then((m) => ({ default: m.CliAuthPage })),
);
const OverviewPage = lazy(() =>
	import("./routes/overview").then((m) => ({ default: m.OverviewPage })),
);
const ProjectsPage = lazy(() =>
	import("./routes/projects").then((m) => ({ default: m.ProjectsPage })),
);
const RunsPage = lazy(() => import("./routes/runs").then((m) => ({ default: m.RunsPage })));
const RunnersPage = lazy(() =>
	import("./routes/runners").then((m) => ({ default: m.RunnersPage })),
);
const SecretsPage = lazy(() =>
	import("./routes/secrets").then((m) => ({ default: m.SecretsPage })),
);
const StoragePage = lazy(() =>
	import("./routes/storage").then((m) => ({ default: m.StoragePage })),
);
const DeliveriesPage = lazy(() =>
	import("./routes/deliveries").then((m) => ({ default: m.DeliveriesPage })),
);
const SettingsPage = lazy(() =>
	import("./routes/settings").then((m) => ({ default: m.SettingsPage })),
);
const UsagePage = lazy(() => import("./routes/usage").then((m) => ({ default: m.UsagePage })));
const ConnectPage = lazy(() =>
	import("./routes/connect").then((m) => ({ default: m.ConnectPage })),
);
const EnvironmentsPage = lazy(() =>
	import("./routes/environments").then((m) => ({ default: m.EnvironmentsPage })),
);
const PublicRunPage = lazy(() =>
	import("./routes/public-run").then((m) => ({ default: m.PublicRunPage })),
);

const load = (el: React.ReactNode) => <Suspense fallback={<Spinner />}>{el}</Suspense>;

const router = createBrowserRouter([
	{ path: "/login", element: load(<LoginPage />), errorElement: <BrokenPage /> },
	{ path: "/auth/cli", element: load(<CliAuthPage />), errorElement: <BrokenPage /> },
	{ path: "/ci/:id", element: load(<PublicRunPage />), errorElement: <BrokenPage /> },
	{
		path: "/",
		element: <Layout />,
		errorElement: <BrokenPage />,
		children: [
			{
				// Inside the layout, so the navigation survives a page that breaks.
				errorElement: <BrokenPage />,
				children: [
					{ index: true, element: load(<OverviewPage />) },
					{ path: "projects", element: load(<ProjectsPage />) },
					{ path: "projects/:slug", element: load(<ProjectsPage />) },
					{ path: "runs", element: load(<RunsPage />) },
					{ path: "runs/:id", element: load(<RunsPage />) },
					{ path: "runners", element: load(<RunnersPage />) },
					{ path: "fleet", element: <Navigate to="/runners" replace /> },
					{ path: "secrets", element: load(<SecretsPage />) },
					{ path: "environments", element: load(<EnvironmentsPage />) },
					{ path: "storage", element: load(<StoragePage />) },
					{ path: "artifacts", element: <StorageRedirect tab="files" /> },
					{ path: "cache", element: <StorageRedirect tab="cache" /> },
					{ path: "deliveries", element: load(<DeliveriesPage />) },
					{ path: "usage", element: load(<UsagePage />) },
					{ path: "settings", element: load(<SettingsPage />) },
					{ path: "connect", element: load(<ConnectPage />) },
					{ path: "*", element: <NotFoundPage /> },
				],
			},
		],
	},
]);

const qc = new QueryClient({
	defaultOptions: {
		queries: {
			// Asking again does not change a refusal or a missing page.
			retry: (n, e) => n < 1 && !(e instanceof ApiError && e.status < 500),
			refetchOnWindowFocus: false,
		},
	},
});

createRoot(document.getElementById("root")!).render(
	<StrictMode>
		<QueryClientProvider client={qc}>
			<AuthProvider>
				<RouterProvider router={router} />
			</AuthProvider>
		</QueryClientProvider>
	</StrictMode>,
);
