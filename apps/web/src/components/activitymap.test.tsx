import { render, screen, fireEvent } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { ActivityMap, type DayTotals } from "./activitymap";

const mockNav = vi.fn();
vi.mock("react-router-dom", async () => {
	const actual = await vi.importActual("react-router-dom");
	return {
		...actual,
		useNavigate: () => mockNav,
	};
});

function makeCounts(): DayTotals[] {
	const out: DayTotals[] = [];
	for (let i = 13; i >= 0; i--) {
		const d = new Date();
		d.setDate(d.getDate() - i);
		out.push({
			date: d.toISOString().slice(0, 10),
			total: i === 0 ? 5 : i === 1 ? 2 : 0,
			failed: i === 0 ? 1 : 0,
			cancelled: 0,
			live: 0,
		});
	}
	return out;
}

describe("ActivityMap", () => {
	it("renders day cells as buttons with aria-labels", () => {
		render(
			<MemoryRouter>
				<ActivityMap counts={makeCounts()} weeks={2} />
			</MemoryRouter>,
		);
		const cells = screen.getAllByRole("button");
		expect(cells.length).toBeGreaterThan(0);
		// Each cell has an aria-label with date and count.
		const labeled = cells.filter((c) => c.getAttribute("aria-label")?.includes("runs"));
		expect(labeled.length).toBeGreaterThan(0);
	});

	it("navigates to day filter on cell click", () => {
		render(
			<MemoryRouter>
				<ActivityMap counts={makeCounts()} weeks={2} />
			</MemoryRouter>,
		);
		const cells = screen.getAllByRole("button");
		fireEvent.click(cells[cells.length - 1]!);
		expect(mockNav).toHaveBeenCalledWith(expect.stringContaining("/runs?day="));
	});

	it("renders legend with aria-hidden decorative keys", () => {
		render(
			<MemoryRouter>
				<ActivityMap counts={makeCounts()} weeks={2} />
			</MemoryRouter>,
		);
		const legend = document.querySelector(".amleg");
		expect(legend).not.toBeNull();
		const keys = legend!.querySelectorAll(".key");
		for (const key of keys) {
			expect(key.getAttribute("aria-hidden")).toBe("true");
		}
	});

	it("shows active days count in legend", () => {
		render(
			<MemoryRouter>
				<ActivityMap counts={makeCounts()} weeks={2} />
			</MemoryRouter>,
		);
		expect(screen.getByText(/active days/)).toBeInTheDocument();
	});
});
