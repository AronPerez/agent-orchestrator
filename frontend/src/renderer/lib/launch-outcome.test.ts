import { beforeEach, expect, it, vi } from "vitest";
import { askLaunchOutcome } from "./launch-outcome";

const get = vi.hoisted(() => vi.fn());
vi.mock("./host-clients", () => ({ clientForSessionHost: () => ({ GET: get }) }));

beforeEach(() => get.mockReset());

// "unknown" keeps the box locked for a retry; "undecided" frees it and asks again; "starting" and "none" give the text back; "failed" gives the text a new id.
it.each([
	{ answer: { data: { state: "started", session: { id: "s1", projectId: "p1", displayName: "Size filter" } } }, outcome: { kind: "started", task: { session: { id: "s1", projectId: "p1", title: "Size filter" } } } },
	{ answer: { data: { state: "none" } }, outcome: { kind: "none" } },
	{ answer: { data: { state: "starting" } }, outcome: { kind: "starting" } },
	{ answer: { data: { state: "failed" } }, outcome: { kind: "failed" } },
	{ answer: { response: { status: 404 } }, outcome: { kind: "unknown" } },
	{ answer: { response: { status: 403 } }, outcome: { kind: "unknown" } },
	{ answer: { response: { status: 500 } }, outcome: { kind: "undecided" } },
])("reads $answer as $outcome.kind", async ({ answer, outcome }) => {
	get.mockResolvedValue(answer);
	expect(await askLaunchOutcome(undefined, "cid-1")).toEqual(outcome);
});
