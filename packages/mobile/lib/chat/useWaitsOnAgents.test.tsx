import { act, createElement } from "react";
import TestRenderer from "react-test-renderer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const board = vi.hoisted(() => ({
	currentHostId: "mac",
	allSessions: [] as Record<string, unknown>[],
	allOrchestrators: [] as Record<string, unknown>[],
	get sessions() { return this.allSessions.filter((session) => session.hostId === this.currentHostId); },
}));
vi.mock("../store", () => ({ useAppSelector: <T,>(selector: (state: typeof board) => T) => selector(board) }));

import { useWaitsOnAgents } from "./useWaitsOnAgents";

const spawned = (subagent: boolean) => ({ kind: "activity", activityKind: "ao_action", detail: { action: "session.spawned", subagent } });
const chat = (turn: string, items: unknown[] = []) => ({ controller: { state: turn === "running" ? "busy" : "ready" }, turns: [{ id: "t", state: turn }], items }) as never;
const orchestrator = (status: string) => ({ id: "orch", status, isTerminal: false }) as never;
const lead = (id: string, over: object = {}) => ({ id, projectId: "shop", projectName: "Shop", mode: "chat", hostId: "mac", hostName: "Mac", status: "idle", ...over });
const worker = (id: string, over: object = {}) => ({ id, projectId: "shop", hostId: "mac", hostName: "Mac", status: "working", ...over });

let waits: boolean;
let tree: TestRenderer.ReactTestRenderer | undefined;
const Probe = ({ link, snapshot }: { link: never; snapshot: never }) => { waits = useWaitsOnAgents(link, snapshot); return null; };
const show = async (link: never, snapshot: never) => {
	await act(async () => { const next = createElement(Probe, { link, snapshot }); tree ? tree.update(next) : (tree = TestRenderer.create(next)); });
	await act(async () => { vi.advanceTimersByTime(2_000); });
	return waits;
};

describe("an orchestrator waiting on the agents it started", () => {
	beforeEach(() => { vi.useFakeTimers(); board.allSessions = []; board.allOrchestrators = [lead("orch")]; });
	afterEach(() => { act(() => tree?.unmount()); tree = undefined; vi.useRealTimers(); });

	it("waits once its turn is over, while a subagent keeps it working, and stops when that ends", async () => {
		expect(await show(orchestrator("working"), chat("running", [spawned(true)]))).toBe(false);
		expect(await show(orchestrator("working"), chat("completed", [spawned(true)]))).toBe(true);
		expect(await show(orchestrator("idle"), chat("completed", [spawned(true)]))).toBe(false);
	});

	it("waits on its own workers, not another's, nor on a status with no agent behind it", async () => {
		board.allSessions = [worker("w", { parentSessionId: "other lead" }), worker("other lead", { status: "idle" })];
		expect(await show(orchestrator("working"), chat("completed", [spawned(false)]))).toBe(false);
		board.allSessions = [worker("w", { parentSessionId: "orch" })];
		expect(await show(orchestrator("idle"), chat("completed"))).toBe(true);
	});

	it("waits on who reports to it now, not on who it started", async () => {
		board.allSessions = [worker("given away", { parentSessionId: "orch", managerSessionId: "lead" }), worker("lead", { parentSessionId: "orch", status: "idle" })];
		expect(await show(orchestrator("idle"), chat("completed"))).toBe(false);
		board.allSessions = [worker("given to it", { parentSessionId: "lead", managerSessionId: "orch" }), worker("lead", { status: "idle" })];
		expect(await show(orchestrator("idle"), chat("completed"))).toBe(true);
	});

	it("waits on the workers of the orchestrator it replaced", async () => {
		board.allSessions = [worker("w", { parentSessionId: "closed orchestrator" })];
		expect(await show(orchestrator("idle"), chat("completed"))).toBe(true);
	});

	it("does not wait on a worker of the same name on another machine", async () => {
		board.allOrchestrators = [lead("orch"), lead("orch", { hostId: "server" })];
		board.allSessions = [worker("w", { parentSessionId: "orch", hostId: "server" }), worker("w", { parentSessionId: "orch", status: "idle" })];
		expect(await show(orchestrator("idle"), chat("completed"))).toBe(false);
	});
});
