import { afterEach, describe, expect, it, vi } from "vitest";
import { bytes, duration, refName, relTime, seconds, shortSha } from "./format";

describe("format helpers", () => {
	afterEach(() => {
		vi.useRealTimers();
	});

	it("formats relative timestamps", () => {
		vi.useFakeTimers();
		vi.setSystemTime(new Date("2026-01-01T12:00:00Z"));
		expect(relTime(null)).toBe("—");
		expect(relTime(undefined)).toBe("—");
		expect(relTime("2026-01-01T11:59:50Z")).toBe("just now");
		expect(relTime("2026-01-01T11:55:00Z")).toBe("5m ago");
		expect(relTime("2026-01-01T10:00:00Z")).toBe("2h ago");
		expect(relTime("2026-01-01T14:00:00Z")).toBe("2h from now");
		expect(relTime("2025-12-20T12:00:00Z")).toBe("12d ago");
	});

	it("formats durations", () => {
		expect(duration(null, null)).toBe("—");
		expect(duration("2026-01-01T12:00:00Z", "2026-01-01T12:00:00.500Z")).toBe("500ms");
		expect(duration("2026-01-01T12:00:00Z", "2026-01-01T12:00:05Z")).toBe("5s");
		expect(duration("2026-01-01T12:00:00Z", "2026-01-01T12:02:05Z")).toBe("2m 5s");
		expect(duration("2026-01-01T12:00:00Z", "2026-01-01T13:02:05Z")).toBe("1h 2m");
	});

	it("formats seconds", () => {
		expect(seconds(0)).toBe("—");
		expect(seconds(-1)).toBe("—");
		expect(seconds(0.5)).toBe("500ms");
		expect(seconds(12.34)).toBe("12.3s");
		expect(seconds(125)).toBe("2m 5s");
	});

	it("formats byte sizes", () => {
		expect(bytes(null)).toBe("0 B");
		expect(bytes(undefined)).toBe("0 B");
		expect(bytes(0)).toBe("0 B");
		expect(bytes(1023)).toBe("1023 B");
		expect(bytes(1024)).toBe("1.0 KiB");
		expect(bytes(15 * 1024)).toBe("15 KiB");
		expect(bytes(1024 * 1024)).toBe("1.0 MiB");
	});

	it("formats refs and short shas", () => {
		expect(shortSha(null)).toBe("—");
		expect(shortSha("1234567890")).toBe("12345678");
		expect(refName("refs/heads/main")).toBe("main");
		expect(refName("refs/tags/v1.0.0")).toBe("v1.0.0");
		expect(refName(undefined)).toBe("—");
	});
});
