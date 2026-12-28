import { describe, expect, it } from "vitest";
import { contractTimeLeft } from "./contractTimeLeft";

const now = Date.parse("2026-12-27T12:00:00Z");
const at = (minutes: number) => new Date(now + minutes * 60_000).toISOString();

describe("contractTimeLeft", () => {
	it.each([
		[18, "18m left"],
		[59.2, "1h left"],
		[61, "2h left"],
		[23 * 60 + 1, "1d left"],
		[0, "Time limit reached"],
	])("rounds %d minutes up as the desktop does", (minutes, text) => {
		expect(contractTimeLeft({ timeboxDeadlineAt: at(minutes) }, now)).toBe(text);
	});

	it("says nothing without a readable deadline, or once the work has ended", () => {
		expect(contractTimeLeft({}, now)).toBeUndefined();
		expect(contractTimeLeft({ timeboxDeadlineAt: "soon" }, now)).toBeUndefined();
		for (const contractOutcome of ["met", "blocked"] as const) {
			expect(contractTimeLeft({ timeboxDeadlineAt: at(18), contractOutcome }, now)).toBeUndefined();
		}
		expect(contractTimeLeft({ timeboxDeadlineAt: at(18), isTerminated: true }, now)).toBeUndefined();
	});

	it("does not count down again on a slow phone clock once the machine recorded the limit", () => {
		expect(contractTimeLeft({ timeboxDeadlineAt: at(18), contractOutcome: "limit_hit" }, now)).toBe("Time limit reached");
	});
});
