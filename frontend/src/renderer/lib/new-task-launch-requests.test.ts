import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DelegateTaskBody, LaunchReplay } from "../components/TaskComposer";
import { writeTerminalLaunchRequest } from "./new-task-launch-requests";

const owner = { sessionId: "new-chat:local", incarnation: "new-chat:local" };
const save = (replay: Partial<LaunchReplay>, body: Partial<DelegateTaskBody>) => writeTerminalLaunchRequest({
	version: 1, hostKey: "local", owner, clientMessageId: "cid-1", projectId: "proj-1",
	launch: {
		clientMessageId: "cid-1", projectId: "proj-1", terminal: 1,
		replay: { agent: "codex", mode: "tui", branch: null, ...replay },
		settings: { harness: "codex", projectId: "proj-1", settings: {}, models: [] } as never,
		opening: { clientMessageId: "cid-1", text: "Add a filter", createdAt: "2026-12-28T09:00:00Z" },
	},
	body: { clientRequestId: "cid-1", projectId: "proj-1", brief: "Add a filter", agent: "codex", mode: "tui", ...body },
});

beforeEach(() => { vi.stubGlobal("indexedDB", { open: () => { throw new Error("reached the store"); } }); });
afterEach(() => { vi.unstubAllGlobals(); });

describe("a Terminal start saved before it is sent", () => {
	it("may name the manager it starts for", async () => {
		await expect(save({ managerSessionId: "release" }, { managerSessionId: "release" })).rejects.toThrow("reached the store");
		await expect(save({}, {})).rejects.toThrow("reached the store");
	});

	it("is refused when the saved start and the request name different ones", async () => {
		await expect(save({ managerSessionId: "release" }, {})).rejects.toThrow("Invalid Terminal request");
		await expect(save({}, { managerSessionId: "release" })).rejects.toThrow("Invalid Terminal request");
		await expect(save({ managerSessionId: "release" }, { managerSessionId: "search" })).rejects.toThrow("Invalid Terminal request");
	});
});
