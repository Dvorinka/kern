import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LogView } from "./log-view";

describe("LogView", () => {
	afterEach(() => {
		vi.unstubAllGlobals();
	});

	it("strips ANSI, parses command groups, and shows truncation paging", async () => {
		const text =
			"plain \u001b[31mred\u001b[0m line\n##[group]Build stage\n##[error]boom\n##[endgroup]\n";
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(JSON.stringify({ text, size: 512, next_offset: 256 }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					}),
			),
		);

		render(<LogView stepId="step-1" active={false} header="build" />);

		expect(await screen.findByText(/Build stage/)).toBeInTheDocument();
		expect(await screen.findByText("boom")).toBeInTheDocument();
		expect(screen.getByText(/plain red line/)).toBeInTheDocument();
		expect(screen.getByText(/3 lines/)).toBeInTheDocument();
		expect(screen.queryByText("##[endgroup]")).not.toBeInTheDocument();
		expect(document.body.textContent).not.toContain("\u001b[");

		await waitFor(() => {
			expect(screen.getByText(/log truncated/)).toBeInTheDocument();
		});
		expect(screen.getByText(/showing 256 of 512 bytes/)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "load more" })).toBeInTheDocument();
	});
});
