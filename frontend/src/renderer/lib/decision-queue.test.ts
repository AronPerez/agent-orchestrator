import { describe, expect, it } from "vitest";
import type { DecisionCall } from "./decision-inbox";
import { nextWaitingCall, waitingCalls } from "./decision-queue";

const call = (id: string, raisedAt: string, state: DecisionCall["state"] = "needs_you"): DecisionCall => ({
	id,
	link: `ao://decisions/${id}`,
	state,
	stateLabel: state,
	title: `Question ${id}`,
	context: "",
	options: [],
	links: [],
	projectId: "shop",
	projectName: "Shop",
	hostId: "h_a",
	machineLabel: "mac-mini",
	ownerSessionId: `s-${id}`,
	ownerSessionName: `worker ${id}`,
	raisedAt,
	retired: false,
});

describe("waitingCalls", () => {
	it("keeps only the calls that wait on the person, longest-waiting first", () => {
		const calls = [
			call("dec_c", "2026-11-18T12:00:00Z"),
			call("dec_done", "2026-11-18T08:00:00Z", "done"),
			call("dec_a", "2026-11-18T09:00:00Z"),
			call("dec_progress", "2026-11-18T08:30:00Z", "in_progress"),
			call("dec_b", "2026-11-18T10:00:00Z"),
		];
		expect(waitingCalls(calls).map((item) => item.id)).toEqual(["dec_a", "dec_b", "dec_c"]);
	});

	it("orders calls raised at the same moment by id, so the order never flickers", () => {
		const calls = [call("dec_b", "2026-11-18T09:00:00Z"), call("dec_a", "2026-11-18T09:00:00Z")];
		expect(waitingCalls(calls).map((item) => item.id)).toEqual(["dec_a", "dec_b"]);
	});

	it("leaves the list it was given untouched", () => {
		const calls = [call("dec_b", "2026-11-18T10:00:00Z"), call("dec_a", "2026-11-18T09:00:00Z")];
		waitingCalls(calls);
		expect(calls.map((item) => item.id)).toEqual(["dec_b", "dec_a"]);
	});
});

describe("nextWaitingCall", () => {
	const older = call("dec_a", "2026-11-18T09:00:00Z");
	const newer = call("dec_b", "2026-11-18T10:00:00Z");

	it("is the longest-waiting call other than the one just answered", () => {
		expect(nextWaitingCall([newer, older], "dec_a")?.id).toBe("dec_b");
		expect(nextWaitingCall([newer, older], "dec_b")?.id).toBe("dec_a");
	});

	it("skips the answered call even while a stale list still shows it waiting", () => {
		expect(nextWaitingCall([older], "dec_a")).toBeUndefined();
	});

	it("is nothing when no other call waits", () => {
		expect(nextWaitingCall([{ ...older, state: "in_progress" }, { ...newer, state: "done" }], "dec_a")).toBeUndefined();
		expect(nextWaitingCall([], "dec_a")).toBeUndefined();
	});
});
