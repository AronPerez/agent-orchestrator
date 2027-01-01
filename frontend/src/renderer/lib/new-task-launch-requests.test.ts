import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DelegateTaskBody, LaunchReplay } from "../components/TaskComposer";
import { discardUnsentChatComposerDelivery, newChatDraftScope, parkChatComposerDelivery, prepareChatComposerDelivery, restoreUnsentChatComposerDelivery, returnUnsentChatComposerDelivery } from "./chat-drafts";
import { keepSentRequests, readSentRequests, readTerminalLaunchRequest, writeTerminalLaunchRequest, type TerminalLaunchRequest } from "./new-task-launch-requests";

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

describe("what a task was first sent with", () => {
	const scope = newChatDraftScope();
	const body = { projectId: "proj-1", agent: "codex", brief: "Add a filter", goal: "Ship it", timeboxSeconds: 3600 };
	const prepare = (clientMessageId: string) => {
		const prepared = prepareChatComposerDelivery(scope, { kind: "send", clientMessageId, composerText: "Add a filter", requestText: "Add a filter", attachments: [], optimistic: true } as never);
		if (!prepared.ok) throw new Error("not prepared");
		return prepared.mutation;
	};
	const send = (id: string, sent: object = body) => keepSentRequests("local", scope, id, sent);
	const changed = (id: string) => Boolean(readSentRequests("local", scope)[id]?.changed);
	beforeEach(() => window.localStorage.clear());

	it.each([
		["nothing", {}],
		["its text, which the draft compares", { brief: "Add a filter, edited" }],
		["what belongs to one try", { clientRequestId: "other", taskPreparation: "prepared-2", attachments: [{ data: "eA==", mimeType: "text/plain" }] }],
		["empty values", { model: "", accountId: undefined, fastMode: false, folder: "" }],
		["Chat or Terminal", { mode: "tui" }],
	])("takes a try that differs in %s for a repeat", (_what, change) => {
		prepare("cid-1");
		send("cid-1");
		send("cid-1", { ...body, ...change });
		expect(changed("cid-1")).toBe(false);
	});

	it.each([
		["goal", { goal: "Ship it later" }], ["time limit", { timeboxSeconds: 1800 }], ["project", { projectId: "proj-2" }], ["agent", { agent: "claude-code" }],
		["model", { model: "gpt-5" }], ["effort", { effort: "" }], ["approval", { approvalMode: "auto" }], ["account", { accountId: "work" }], ["branch", { branch: "next" }],
		["folder", { folder: "Later" }], ["manager", { managerSessionId: "release" }], ["Ultracode", { ultracode: true }],
	])("keeps a changed %s, also once it is changed back", (_what, change) => {
		prepare("cid-1");
		send("cid-1");
		send("cid-1", { ...body, ...change });
		expect(changed("cid-1")).toBe(true);
		send("cid-1");
		expect(changed("cid-1")).toBe(true);
	});

	it("keeps the mark of a message that waits above the box, also through Discard and Undo, and never lends it to the next", () => {
		const first = prepare("cid-1");
		send("cid-1");
		send("cid-1", { ...body, goal: "Ship it later" });
		parkChatComposerDelivery(scope, "cid-1");
		prepare("cid-2");
		send("cid-2", { ...body, goal: "Another goal" });
		expect([changed("cid-1"), changed("cid-2")]).toEqual([true, false]);
		discardUnsentChatComposerDelivery(scope, "cid-1");
		restoreUnsentChatComposerDelivery(scope, first);
		expect(changed("cid-1")).toBe(true);
		discardUnsentChatComposerDelivery(scope, "cid-1");
		keepSentRequests("local", scope);
		restoreUnsentChatComposerDelivery(scope, first);
		expect(Object.keys(readSentRequests("local", scope))).toEqual(["cid-2"]);
	});

	it("lasts while the id does", () => {
		prepare("cid-1");
		send("cid-1");
		returnUnsentChatComposerDelivery(scope, "cid-1");
		keepSentRequests("local", scope);
		expect(Object.keys(readSentRequests("local", scope))).toEqual(["cid-1"]);
		prepare("cid-1");
		returnUnsentChatComposerDelivery(scope, "cid-1", undefined, false);
		keepSentRequests("local", scope);
		expect(window.localStorage.getItem("ao.newTask.sentRequests.v1:local")).toBe("{}");
	});

	it("reads broken storage as nothing sent", () => {
		window.localStorage.setItem("ao.newTask.sentRequests.v1:local", "{");
		prepare("cid-1");
		expect(readSentRequests("local", scope)).toEqual({});
		send("cid-1");
		expect(changed("cid-1")).toBe(false);
	});
});
