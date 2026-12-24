import { client, unwrap } from "./client";

export type BulkRunnerOp = "drain" | "undrain" | "delete" | "update-on" | "update-off";

// runBulkRunnerAction performs one selected-runner operation against the
// generated OpenAPI client; the caller fans it out across the selection.
export async function runBulkRunnerAction(id: string, op: BulkRunnerOp): Promise<unknown> {
	switch (op) {
		case "delete":
			return unwrap(await client.DELETE("/runners/{id}", { params: { path: { id } } }));
		case "drain":
		case "undrain":
			return unwrap(
				await client.POST("/runners/{id}/drain", {
					params: { path: { id } },
					body: { draining: op === "drain" },
				}),
			);
		case "update-on":
		case "update-off":
			return unwrap(
				await client.POST("/runners/{id}/auto-update", {
					params: { path: { id } },
					body: { enabled: op === "update-on" },
				}),
			);
	}
}
