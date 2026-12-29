import { describe, expect, it } from "vitest";
import { breakAfterDots, keepPartsWhole } from "./lineBreaks";

/** The words as a line can break them: at its plain spaces only. */
const pieces = (text: string) => text.split(" ").map((piece) => piece.replaceAll("\u00a0", "_"));

describe("line breaks", () => {
	it("lets a dot end a line, never start one", () => {
		expect(pieces(breakAfterDots("Manager · On Build box · Offline"))).toEqual(["Manager_·", "On", "Build", "box_·", "Offline"]);
	});

	it("keeps each count with its word", () => {
		expect(pieces(keepPartsWhole("2 needs you · 3 in review · 10 working"))).toEqual(["2_needs_you_·", "3_in_review_·", "10_working"]);
		expect(keepPartsWhole("")).toBe("");
	});
});
