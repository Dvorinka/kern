import { describe, expect, it } from "vitest";
import { LON, LAT, fleetSites, siteCode } from "./fleet-sites";
import type { FleetMapPin } from "../lib/types";

function makePin(over: Partial<FleetMapPin> = {}): FleetMapPin {
	return {
		id: "runner-1",
		name: "runner-1",
		status: "online",
		lat: 52.52,
		lng: 13.405,
		city: "Berlin",
		jobs: [],
		...over,
	} as FleetMapPin;
}

describe("fleet-sites", () => {
	describe("LON/LAT projection", () => {
		it("maps longitude -180 to x=0 and +180 to x=1200", () => {
			expect(LON(-180)).toBe(0);
			expect(LON(180)).toBe(1200);
			expect(LON(0)).toBe(600);
		});

		it("maps latitude 83 to y=0 and -58 to y=470", () => {
			expect(LAT(83)).toBe(0);
			expect(LAT(-58)).toBe(470);
		});
	});

	describe("siteCode", () => {
		it("takes first three chars of first word, lowercased", () => {
			expect(siteCode("Berlin", "hub")).toBe("ber");
			expect(siteCode("New York", "hub")).toBe("new");
			expect(siteCode("  Helsinki  ", "hub")).toBe("hel");
		});

		it("falls back when city is empty", () => {
			expect(siteCode("", "hub")).toBe("hub");
			expect(siteCode("   ", "fallback")).toBe("fal");
		});
	});

	describe("fleetSites", () => {
		it("returns empty array for no runners", () => {
			expect(fleetSites([])).toEqual([]);
		});

		it("skips runners without coordinates", () => {
			const pins = [makePin({ lat: null, lng: null })];
			expect(fleetSites(pins)).toEqual([]);
		});

		it("groups runners at the same rounded coordinates into one site", () => {
			const pins = [
				makePin({ id: "r1", lat: 52.52, lng: 13.405 }),
				makePin({ id: "r2", lat: 52.53, lng: 13.41 }),
			];
			const sites = fleetSites(pins);
			expect(sites).toHaveLength(1);
			expect(sites[0]!.runners).toHaveLength(2);
		});

		it("creates separate sites for distant coordinates", () => {
			const pins = [
				makePin({ id: "r1", lat: 52.52, lng: 13.405, city: "Berlin" }),
				makePin({ id: "r2", lat: 40.71, lng: -74.0, city: "New York" }),
			];
			const sites = fleetSites(pins);
			expect(sites).toHaveLength(2);
		});

		it("marks site as live when any runner has jobs", () => {
			const pins = [
				makePin({
					jobs: [{ runner_id: "r1", key: "build", name: "build" }],
				}),
			];
			const sites = fleetSites(pins);
			expect(sites[0]!.st).toBe("live");
		});

		it("marks site as idle when online but no jobs", () => {
			const pins = [makePin({ status: "online", jobs: [] })];
			const sites = fleetSites(pins);
			expect(sites[0]!.st).toBe("idle");
		});

		it("marks site as off when all runners offline", () => {
			const pins = [makePin({ status: "offline", jobs: [] })];
			const sites = fleetSites(pins);
			expect(sites[0]!.st).toBe("off");
		});

		it("computes site code from city name", () => {
			const pins = [makePin({ city: "Berlin" })];
			const sites = fleetSites(pins);
			expect(sites[0]!.code).toBe("ber");
			expect(sites[0]!.city).toBe("Berlin");
		});

		it("falls back to runner name when no city", () => {
			const pins = [makePin({ city: "", name: "alpha-runner" })];
			const sites = fleetSites(pins);
			expect(sites[0]!.city).toBe("alpha-runner");
			expect(sites[0]!.code).toBe("alp");
		});
	});
});
