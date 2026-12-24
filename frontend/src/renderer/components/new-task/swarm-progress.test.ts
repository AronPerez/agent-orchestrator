import { describe, expect, it } from "vitest";
import type { DecisionCall } from "../../lib/decision-inbox";
import type { WorkspaceSession } from "../../types/workspace";
import { describeSwarm, type SwarmTaskStatus } from "./swarm-progress";

const worker = (id: string, over: Partial<WorkspaceSession> = {}) =>
	({ id, title: `Worker ${id}`, provider: "codex", status: "working", ...over }) as WorkspaceSession;
const task = (status: SwarmTaskStatus["status"], reason = "", sessionIds = ["orch-1", "w1", "w2"]) => ({ status, reason, sessionIds });
const call = (ownerSessionId: string, over: Partial<DecisionCall> = {}) =>
	({ id: "call-1", ownerSessionId, title: "Which page size?", urgency: "blocking", state: "needs_you", ...over }) as DecisionCall;
const sessions = [worker("orch-1"), worker("w1"), worker("w2"), worker("other")];

describe("what a swarm is doing", () => {
	it("says nothing about workers before the first status arrives", () => {
		expect(describeSwarm(undefined, sessions, [])).toMatchObject({ phase: "inProgress", workers: [], working: 0, couldNotStart: 0 });
	});

	it("lists only the workers the task names, never the orchestrator or others", () => {
		const progress = describeSwarm(task("running"), sessions, []);

		expect(progress.phase).toBe("inProgress");
		expect(progress.workers.map((session) => session.id)).toEqual(["w1", "w2"]);
		expect(progress.working).toBe(2);
	});

	it("leaves out a named worker the app does not know yet", () => {
		expect(describeSwarm(task("running", "", ["orch-1", "w1", "unseen"]), sessions, []).workers.map((session) => session.id)).toEqual(["w1"]);
	});

	it("counts only working workers as working", () => {
		const idle = [worker("w1"), worker("w2", { status: "idle" })];

		expect(describeSwarm(task("running"), idle, []).working).toBe(1);
	});

	it("is partly started when one worker could not start and another did", () => {
		const progress = describeSwarm(task("running"), [worker("w1"), worker("w2", { provisionState: "failed" })], []);

		expect(progress).toMatchObject({ phase: "partly", couldNotStart: 1 });
		expect(progress.workers.map((session) => session.id)).toEqual(["w1"]);
	});

	it("does not claim a partial start when no worker started", () => {
		const failed = [worker("w1", { provisionState: "failed" }), worker("w2", { provisionState: "failed" })];

		expect(describeSwarm(task("running"), failed, [])).toMatchObject({ phase: "inProgress", couldNotStart: 2, workers: [] });
	});

	it("says the orchestrator answered when its turn is done", () => {
		expect(describeSwarm(task("done"), sessions, []).phase).toBe("answered");
	});

	it("treats a worker's failure as an answered turn, not a failed one", () => {
		expect(describeSwarm(task("failed", "worker w1 failed: the agent's turn failed"), sessions, []).phase).toBe("answered");
	});

	it("shows the route's reason when the orchestrator's turn failed", () => {
		expect(describeSwarm(task("failed", "the agent needs to sign in again (auth_required)"), sessions, []))
			.toMatchObject({ phase: "failed", reason: "the agent needs to sign in again (auth_required)" });
	});

	it("waits on a blocking decision asked by one of its workers", () => {
		expect(describeSwarm(task("running"), sessions, [call("w2")])).toMatchObject({
			phase: "waiting",
			decision: { id: "call-1", title: "Which page size?", worker: "Worker w2" },
		});
	});

	it.each([
		["a session outside the swarm", call("other")],
		["the orchestrator itself", call("orch-1")],
		["a worker that keeps working meanwhile", call("w1", { urgency: "can_wait" })],
	])("does not wait on a decision asked by %s", (_name, decision) => {
		expect(describeSwarm(task("running"), sessions, [decision]).phase).toBe("inProgress");
	});
});
