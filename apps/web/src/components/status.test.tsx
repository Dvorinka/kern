import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { StatusPill, StatusSq, statusClass, statusLabel } from "./status";

describe("status helpers", () => {
	it("maps statuses and conclusions to labels and classes", () => {
		expect(statusLabel("completed", "success")).toBe("success");
		expect(statusClass("completed", "success")).toBe("ok");
		expect(statusLabel("completed", "failure")).toBe("failure");
		expect(statusClass("completed", "failure")).toBe("bad");
		expect(statusLabel("in_progress")).toBe("running");
		expect(statusClass("in_progress")).toBe("live");
		expect(statusLabel("waiting_approval")).toBe("approval");
		expect(statusClass("waiting_approval")).toBe("warn");
		expect(statusLabel("unknown-state")).toBe("queued");
		expect(statusClass("unknown-state")).toBe("dim");
	});

	it("renders status pills and squares", () => {
		const { rerender } = render(<StatusPill status="completed" conclusion="success" />);
		expect(screen.getByText("success")).toBeInTheDocument();
		expect(screen.getByText("success").closest(".tag")).toHaveClass("ok");

		rerender(<StatusPill status="completed" conclusion="failure" />);
		expect(screen.getByText("failure")).toBeInTheDocument();
		expect(screen.getByText("failure").closest(".tag")).toHaveClass("err");

		rerender(<StatusSq status="in_progress" />);
		const sq = document.querySelector(".sq");
		expect(sq).toHaveClass("live");
	});
});
