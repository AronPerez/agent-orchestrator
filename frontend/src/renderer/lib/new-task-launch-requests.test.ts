import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DelegateTaskBody, LaunchReplay } from "../components/TaskComposer";
import { readTerminalLaunchRequest, writeTerminalLaunchRequest, type TerminalLaunchRequest } from "./new-task-launch-requests";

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

let saved: TerminalLaunchRequest | undefined;
function request(result: unknown) {
	const pending = { result, onsuccess: undefined as (() => void) | undefined };
	queueMicrotask(() => pending.onsuccess?.());
	return pending;
}

beforeEach(() => {
	saved = undefined;
	const store = {
		put: (value: TerminalLaunchRequest) => { saved = structuredClone(value); },
		get: () => request(structuredClone(saved)),
	};
	const transaction = () => {
		const running = { objectStore: () => store, oncomplete: undefined as (() => void) | undefined };
		queueMicrotask(() => running.oncomplete?.());
		return running;
	};
	vi.stubGlobal("indexedDB", { open: () => request({ transaction }) });
});
afterEach(() => { vi.unstubAllGlobals(); });

describe("a Terminal start saved before it is sent", () => {
	it.each(["fld_0123456789ab", "Launch week"])("keeps the folder %s for a retry", async (folder) => {
		await save({ folder }, { folder });
		await expect(readTerminalLaunchRequest("local", owner, "cid-1")).resolves.toMatchObject({
			launch: { replay: { folder } }, body: { folder },
		});
	});

	it("refuses a folder that changed, appeared or disappeared since the saved start", async () => {
		await expect(save({ folder: "Launch week" }, { folder: "Backlog" })).rejects.toThrow("Invalid Terminal request");
		await expect(save({}, { folder: "Launch week" })).rejects.toThrow("Invalid Terminal request");
		await expect(save({ folder: "Launch week" }, {})).rejects.toThrow("Invalid Terminal request");
	});

	it("refuses to retry a saved request whose folder no longer matches the replay", async () => {
		await save({ folder: "Launch week" }, { folder: "Launch week" });
		saved!.body.folder = "Backlog";
		await expect(readTerminalLaunchRequest("local", owner, "cid-1")).rejects.toThrow("Invalid saved Terminal request");
	});

	it("may name the manager it starts for", async () => {
		await expect(save({ managerSessionId: "release" }, { managerSessionId: "release" })).resolves.toBeUndefined();
		await expect(save({}, {})).resolves.toBeUndefined();
	});

	it("is refused when the saved start and the request name different ones", async () => {
		await expect(save({ managerSessionId: "release" }, {})).rejects.toThrow("Invalid Terminal request");
		await expect(save({}, { managerSessionId: "release" })).rejects.toThrow("Invalid Terminal request");
		await expect(save({ managerSessionId: "release" }, { managerSessionId: "search" })).rejects.toThrow("Invalid Terminal request");
	});
});
