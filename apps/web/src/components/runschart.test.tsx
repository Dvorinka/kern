import { render, screen, fireEvent } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { RunsChart, runsPerDay, type DayPoint } from "./runschart";
import type { Run } from "../lib/types";

const mockNav = vi.fn();
vi.mock("react-router-dom", async () => {
	const actual = await vi.importActual("react-router-dom");
	return {
		...actual,
		useNavigate: () => mockNav,
	};
});

function makeDays(): DayPoint[] {
	const days: DayPoint[] = [];
	for (let i = 13; i >= 0; i--) {
		const d = new Date();
		d.setDate(d.getDate() - i);
		d.setHours(0, 0, 0, 0);
		days.push({
			label: d.toLocaleDateString(undefined, { month: "short", day: "numeric" }),
			dayISO: d.toISOString(),
			total: i === 0 ? 5 : i === 1 ? 3 : 0,
			failed: i === 0 ? 1 : 0,
			cancelled: 0,
			projects: i === 0 ? [{ slug: "demo", count: 5 }] : [],
			today: i === 0,
		});
	}
	return days;
}

describe("RunsChart", () => {
	it("renders bars as keyboard-accessible buttons with aria-labels", () => {
		render(
			<MemoryRouter>
				<RunsChart days={makeDays()} />
			</MemoryRouter>,
		);
		const buttons = screen.getAllByRole("button");
		expect(buttons.length).toBe(14);
		// Each bar has a descriptive aria-label.
		const todayBtn = buttons[13]!;
		expect(todayBtn.getAttribute("aria-label")).toContain("5 runs");
		expect(todayBtn.getAttribute("aria-label")).toContain("1 failed");
	});

	it("navigates to day filter on click", () => {
		render(
			<MemoryRouter>
				<RunsChart days={makeDays()} />
			</MemoryRouter>,
		);
		const buttons = screen.getAllByRole("button");
		fireEvent.click(buttons[13]!);
		expect(mockNav).toHaveBeenCalledWith(expect.stringContaining("/runs?day="));
	});

	it("shows tooltip on focus for keyboard users", () => {
		render(
			<MemoryRouter>
				<RunsChart days={makeDays()} />
			</MemoryRouter>,
		);
		const buttons = screen.getAllByRole("button");
		fireEvent.focus(buttons[13]!);
		const tooltip = document.querySelector(".rc-tip");
		expect(tooltip).not.toBeNull();
		expect(tooltip?.getAttribute("role")).toBe("tooltip");
	});

	it("hides tooltip on blur", () => {
		render(
			<MemoryRouter>
				<RunsChart days={makeDays()} />
			</MemoryRouter>,
		);
		const buttons = screen.getAllByRole("button");
		fireEvent.focus(buttons[13]!);
		expect(document.querySelector(".rc-tip")).not.toBeNull();
		fireEvent.blur(buttons[13]!);
		expect(document.querySelector(".rc-tip")).toBeNull();
	});

	it("renders empty state text when no runs exist", () => {
		const emptyDays = makeDays().map((d) => ({ ...d, total: 0, failed: 0, projects: [] }));
		render(
			<MemoryRouter>
				<RunsChart days={emptyDays} />
			</MemoryRouter>,
		);
		expect(screen.getByText("no runs yet")).toBeInTheDocument();
	});
});

describe("runsPerDay", () => {
	it("buckets runs into 14 day slots", () => {
		// runsPerDay calls Date.now() internally and uses Math.round on the
		// day delta. Pin the system time to 9 AM so today's runs reliably
		// bucket into slot 13 regardless of when the test actually runs.
		vi.useFakeTimers();
		vi.setSystemTime(new Date("2026-01-15T09:00:00"));
		try {
			const now = new Date();
			const runs = [
				{
					created_at: now.toISOString(),
					conclusion: "success",
					status: "completed",
					project_slug: "a",
				},
				{
					created_at: now.toISOString(),
					conclusion: "failure",
					status: "completed",
					project_slug: "a",
				},
				{
					created_at: now.toISOString(),
					conclusion: "cancelled",
					status: "cancelled",
					project_slug: "b",
				},
			] as Run[];
			const days = runsPerDay(runs);
			expect(days.length).toBe(14);
			const todaySlot = days[13]!;
			expect(todaySlot.total).toBe(3);
			expect(todaySlot.failed).toBe(1);
			expect(todaySlot.cancelled).toBe(1);
			expect(todaySlot.today).toBe(true);
		} finally {
			vi.useRealTimers();
		}
	});
});
