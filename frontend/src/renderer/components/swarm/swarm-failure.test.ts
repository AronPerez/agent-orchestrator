import { describe, expect, it } from "vitest";
// The service writes the bell's line from the same list (failure_fork_test.go).
import cases from "../../../../../backend/internal/service/swarm/testdata/failure_lines.json";
import { appI18n } from "../../i18n/instance";
import { swarmReason, workerReason } from "./swarm-failure";
import type { Swarm, SwarmWorker } from "./swarm-record";

const t = appI18n.t;
const LISTED = [
	{ sessionId: "storefront-12", name: "Update the notes tests" },
	{ backlogTaskId: "task-9", name: "Update the notes tests" },
];
const swarm = (reason: string | undefined, workers: Partial<SwarmWorker>[] = LISTED, overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "storefront-1",
	sentToSessionId: "storefront-1",
	goal: "Tidy the notes page.",
	turnId: "turn-1",
	requestedAt: "2026-12-24T20:00:00Z",
	state: "failed",
	reason,
	workers: workers.map((worker) => ({ name: "", agent: "claude-code", state: "failed", ...worker })),
	...overrides,
});
const FAILED = { worker: "worker storefront-12 failed: ", "backlog task": "backlog task task-9 failed: ", "": "" };

describe("a stored failure", () => {
	it.each(cases)("$name: a swarm says it plainly, or not at all", ({ by, stored, line, workers }) => {
		expect(swarmReason(swarm(FAILED[by as keyof typeof FAILED] + stored, workers), t) ?? "").toBe(line);
	});

	it.each(cases.filter(({ by }) => by))("$name: the worker's own row says it without the name", ({ by, stored, row, workers }) => {
		expect(workerReason(swarm(undefined, workers), { line: stored, state: by === "backlog task" ? "notStarted" : "failed" }, t) ?? "").toBe(row);
	});

	it("says a deleted goal session, and nothing without a reason", () => {
		expect(swarmReason(swarm(undefined, [], { reasonCode: "goal_session_deleted" }), t)).toBe("Session deleted");
		expect(swarmReason(swarm(undefined), t)).toBeUndefined();
		expect(workerReason(swarm(undefined), {}, t)).toBeUndefined();
	});
});
