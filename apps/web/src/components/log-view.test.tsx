import { render, screen, waitFor, fireEvent } from "@testing-library/react";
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
		// The visible line count in the header (not the sr-only aria-live region).
		expect(screen.getByText(/^3 lines/)).toBeInTheDocument();
		expect(screen.queryByText("##[endgroup]")).not.toBeInTheDocument();
		expect(document.body.textContent).not.toContain("\u001b[");

		await waitFor(() => {
			expect(screen.getByText(/log truncated/)).toBeInTheDocument();
		});
		expect(screen.getByText(/showing 256 of 512 bytes/)).toBeInTheDocument();
		expect(
			screen.getByRole("button", { name: /load next page of log output/i }),
		).toBeInTheDocument();
	});

	it("exposes log container with role=log and accessible label", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(JSON.stringify({ text: "hello\nworld\n", size: 12, next_offset: 12 }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					}),
			),
		);

		render(<LogView stepId="step-1" active={false} header="test-step" />);

		await screen.findByText("hello");
		const logRegion = screen.getByRole("log", { name: /test-step/ });
		expect(logRegion).toBeInTheDocument();
		expect(logRegion).toHaveAttribute("tabindex", "0");
	});

	it("toolbar toggle buttons expose aria-pressed state", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(
						JSON.stringify({ text: "line one\nline two\n", size: 18, next_offset: 18 }),
						{
							status: 200,
							headers: { "Content-Type": "application/json" },
						},
					),
			),
		);

		render(<LogView stepId="step-1" active={false} header="build" />);
		await screen.findByText("line one");

		const wrapBtn = screen.getByRole("button", { name: /toggle line wrapping/i });
		expect(wrapBtn).toHaveAttribute("aria-pressed", "true");
		fireEvent.click(wrapBtn);
		expect(wrapBtn).toHaveAttribute("aria-pressed", "false");

		const followBtn = screen.getByRole("button", { name: /toggle auto-scroll/i });
		expect(followBtn).toHaveAttribute("aria-pressed", "true");
	});

	it("level filter chips expose aria-pressed and count labels", async () => {
		const text = "##[error]boom\n##[warning]careful\nnormal line\n";
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(JSON.stringify({ text, size: 48, next_offset: 48 }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					}),
			),
		);

		render(<LogView stepId="step-1" active={false} header="build" />);
		await screen.findByText("boom");

		const errChip = screen.getByRole("button", { name: /filter errors \(1\)/i });
		expect(errChip).toHaveAttribute("aria-pressed", "false");
		fireEvent.click(errChip);
		expect(errChip).toHaveAttribute("aria-pressed", "true");

		const warnChip = screen.getByRole("button", { name: /filter warnings \(1\)/i });
		expect(warnChip).toBeInTheDocument();
	});

	it("arrow keys move line selection within the log", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(
						JSON.stringify({ text: "alpha\nbeta\ngamma\n", size: 17, next_offset: 17 }),
						{
							status: 200,
							headers: { "Content-Type": "application/json" },
						},
					),
			),
		);

		render(<LogView stepId="step-1" active={false} header="build" />);
		await screen.findByText("alpha");

		const logRegion = screen.getByRole("log");
		fireEvent.keyDown(logRegion, { key: "ArrowDown" });
		// First ArrowDown selects line 1
		expect(document.querySelector("#L1")).toHaveClass("l-sel");

		fireEvent.keyDown(logRegion, { key: "ArrowDown" });
		expect(document.querySelector("#L2")).toHaveClass("l-sel");

		fireEvent.keyDown(logRegion, { key: "ArrowUp" });
		expect(document.querySelector("#L1")).toHaveClass("l-sel");
	});

	it("copy button announces via aria-live region", async () => {
		vi.stubGlobal(
			"fetch",
			vi.fn(
				async () =>
					new Response(JSON.stringify({ text: "copy me\n", size: 8, next_offset: 8 }), {
						status: 200,
						headers: { "Content-Type": "application/json" },
					}),
			),
		);
		const writeText = vi.fn().mockResolvedValue(undefined);
		Object.assign(navigator, { clipboard: { writeText } });

		render(<LogView stepId="step-1" active={false} header="build" />);
		await screen.findByText("copy me");

		const copyBtn = screen.getByRole("button", { name: /copy entire log/i });
		fireEvent.click(copyBtn);

		await waitFor(() => {
			expect(screen.getByText("Log copied to clipboard")).toBeInTheDocument();
		});
	});
});
