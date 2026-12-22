import { describe, expect, it } from "vitest";
import { buildAutonomyConfig, decisionKindsFromResponse, effectiveReserved, initialAutonomyDraft, isDefaultReserved, toggleReserved, type DecisionKindOption } from "./project-autonomy";

const kinds: DecisionKindOption[] = [
	{ id: "production", label: "Production changes and deploys", reservedByDefault: true },
	{ id: "design", label: "Design and product behaviour", reservedByDefault: true },
	{ id: "credentials", label: "Credentials", reservedByDefault: true },
	{ id: "pr_hygiene", label: "Pull request hygiene", reservedByDefault: false },
	{ id: "other", label: "Anything else", reservedByDefault: true },
];

describe("project autonomy", () => {
	it("reads the defaults when the project has no list", () => {
		expect([...effectiveReserved(undefined, kinds)]).toEqual(["production", "design", "credentials", "other"]);
		expect([...effectiveReserved(["pr_hygiene"], kinds)]).toEqual(["pr_hygiene"]);
	});

	it("toggles a kind into an explicit list in vocabulary order", () => {
		expect(toggleReserved(undefined, kinds, "pr_hygiene", true)).toEqual(["production", "design", "credentials", "pr_hygiene", "other"]);
		expect(toggleReserved(undefined, kinds, "design", false)).toEqual(["production", "credentials", "other"]);
		expect(toggleReserved(["pr_hygiene"], kinds, "production", true)).toEqual(["production", "pr_hygiene"]);
	});

	it("round trips the minimum explicit selection", () => {
		expect(toggleReserved(["credentials", "other"], kinds, "credentials", false)).toEqual(["other"]);
		expect(toggleReserved(["other"], kinds, "other", false)).toEqual([]);
		expect(buildAutonomyConfig("on", [], true)).toEqual({ mode: "on", reserved: [], reservedExplicit: true });
		expect(buildAutonomyConfig("on", undefined, true)).toEqual({ mode: "on" });
		expect(buildAutonomyConfig("on", ["design"], false)).toEqual({ mode: "on", reserved: ["design", "other"] });
		expect(initialAutonomyDraft({ mode: "on", reserved: [], reservedExplicit: true }).reservedKinds).toEqual([]);
	});

	it("knows when the list matches the defaults", () => {
		expect(isDefaultReserved(undefined, kinds)).toBe(true);
		expect(isDefaultReserved(["other", "production", "design", "credentials"], kinds)).toBe(true);
		expect(isDefaultReserved(["production"], kinds)).toBe(false);
	});

	it("saves nothing for a project that stays off with the defaults", () => {
		expect(buildAutonomyConfig("off", undefined, true)).toBeUndefined();
		expect(buildAutonomyConfig("observe", undefined, true)).toEqual({ mode: "observe" });
		expect(buildAutonomyConfig("off", ["design"], true)).toEqual({ reserved: ["design"], reservedExplicit: true });
		expect(buildAutonomyConfig("observe", ["design"], true)).toEqual({ mode: "observe", reserved: ["design"], reservedExplicit: true });
	});

	it("starts the draft from the stored config", () => {
		expect(initialAutonomyDraft(undefined)).toEqual({ autonomyMode: "off", reservedKinds: undefined });
		expect(initialAutonomyDraft({ mode: "observe", reserved: [], reservedExplicit: true })).toEqual({ autonomyMode: "observe", reservedKinds: [] });
		expect(initialAutonomyDraft({ reserved: ["design"] })).toEqual({ autonomyMode: "off", reservedKinds: ["design", "other"] });
		// Mode on is set from the command line; the form must not downgrade it.
		expect(initialAutonomyDraft({ mode: "on" })).toEqual({ autonomyMode: "on", reservedKinds: undefined });
		expect(buildAutonomyConfig("on", undefined, true)).toEqual({ mode: "on" });
	});
});

describe("decisionKindsFromResponse", () => {
	it("keeps kinds that carry their default reservation", () => {
		expect(decisionKindsFromResponse([{ id: "production", label: "Production", reserved: true, reservedByDefault: true }])).toEqual([
			{ id: "production", label: "Production", reservedByDefault: true },
		]);
	});

	it("refuses a response from a daemon that does not report default reservations", () => {
		// A daemon with autonomy levels but without reservedByDefault would make
		// every default-reserved kind look unreserved and one click would save
		// a list that drops them all.
		expect(decisionKindsFromResponse([{ id: "production", label: "Production", reserved: true }])).toBeUndefined();
		expect(decisionKindsFromResponse([])).toBeUndefined();
		expect(decisionKindsFromResponse(undefined)).toBeUndefined();
	});
});
