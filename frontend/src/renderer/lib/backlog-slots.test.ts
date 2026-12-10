import { describe, expect, it } from "vitest";
import type { BacklogTask } from "../hooks/useBacklog";
import type { WorkspaceSession } from "../types/workspace";
import { slotHolders } from "./backlog-slots";

const NOW = Date.parse("2026-12-10T12:00:00Z");
const ago = (seconds: number) => new Date(NOW - seconds * 1000).toISOString();

const task = (extra: Partial<BacklogTask> = {}) => ({ id: "t1", status: "running", sessionId: "s1", startedAt: ago(600), ...extra }) as BacklogTask;
const session = (state: string, extra: Partial<WorkspaceSession> = {}) =>
	({ id: "s1", activity: { state, lastActivityAt: ago(5) }, ...extra }) as unknown as WorkspaceSession;
const holds = (candidate: WorkspaceSession, running: BacklogTask = task()) => slotHolders([running], [candidate], NOW).has("s1");

// The daemon's CountActiveBacklogSessions, as the board has to repeat it.
describe("slotHolders", () => {
	it.each(["active", "waiting_input", "blocked"])("counts a worker that is %s", (state) => {
		expect(holds(session(state))).toBe(true);
	});

	it.each(["idle", "exited", "unknown"])("does not count a worker that is %s", (state) => {
		expect(holds(session(state))).toBe(false);
	});

	it("counts an idle worker for two minutes after its start", () => {
		expect(holds(session("idle"), task({ startedAt: ago(119) }))).toBe(true);
		expect(holds(session("idle"), task({ startedAt: ago(121) }))).toBe(false);
	});

	it("does not count an ended or moved session, even inside those two minutes", () => {
		const fresh = task({ startedAt: ago(10) });
		expect(holds(session("active", { isTerminated: true }), fresh)).toBe(false);
		expect(holds(session("active", { movedTo: { orgId: "o", sessionId: "c1" } }), fresh)).toBe(false);
	});

	it("counts only the sessions the queue's running tasks name", () => {
		expect(slotHolders([], [session("active")], NOW).size).toBe(0);
		expect(slotHolders([task({ status: "finished" })], [session("active")], NOW).size).toBe(0);
		expect(slotHolders([task({ sessionId: "other" })], [session("active")], NOW).size).toBe(0);
	});
});
