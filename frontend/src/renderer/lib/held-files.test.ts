import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { dropSwarmRequest, SWARM_UNDO_MS, useSwarmStore, type SwarmRequest } from "../components/swarm/swarm-request";
import { useFileAttachments } from "../hooks/useFileAttachments";
import { chatDraftScopeKey, newChatDraftScope, prepareChatComposerDelivery, readChatSessionDraft, writeChatAttachments, writeChatComposerText } from "./chat-drafts";
import { noteStagedIn, pruneHeldFiles, releaseLostStagedFiles, saveHeldFiles } from "./held-files";

const scope = newChatDraftScope();
const NOTES = { id: "notes", path: ".ao/attachments/attachment-a1.txt", name: "sizes.txt", mimeType: "text/plain", bytes: 5 };
const PICTURE = { id: "picture", path: ".ao/attachments/attachment-b2.png", name: "filter.png", mimeType: "image/png", bytes: 7 };
const CLOUD = { id: "cloud", path: "ao-cloud-attachment:att_1", name: "plan.pdf", mimeType: "application/pdf", bytes: 9 };
const alive = (preparation: string) => preparation === "workspace-2";
const saved = () => readChatSessionDraft(scope).composer;

describe("releaseLostStagedFiles", () => {
	beforeEach(() => {
		window.localStorage.clear();
	});

	it("holds the files of a workspace that is gone, and takes their pictures out of the text", () => {
		writeChatComposerText(scope, `Match ${PICTURE.path} on the shop page`);
		writeChatAttachments(scope, [NOTES, PICTURE]);
		noteStagedIn("workspace-1", [NOTES]);
		releaseLostStagedFiles(scope, alive);
		expect(saved().attachments).toEqual([{ ...NOTES, path: "" }, { ...PICTURE, path: "" }]);
		expect(saved().text).toBe("Match on the shop page");
	});

	it("leaves a file kept in Cloud", () => {
		writeChatAttachments(scope, [CLOUD]);
		releaseLostStagedFiles(scope, alive);
		expect(saved().attachments).toEqual([CLOUD]);
	});

	it("leaves the files of a workspace that is still there", () => {
		const kept = { ...PICTURE, id: "kept" };
		writeChatComposerText(scope, `Match ${kept.path}`);
		writeChatAttachments(scope, [kept]);
		noteStagedIn("workspace-2", [kept]);
		releaseLostStagedFiles(scope, alive);
		expect(saved()).toMatchObject({ text: `Match ${kept.path}`, attachments: [kept] });
	});

	it("does not get a lost path back from the box that was closed", async () => {
		const staged = { ...NOTES, id: "staged" };
		const box = () => renderHook(() => useFileAttachments({ initialKey: chatDraftScopeKey(scope), prepareAttachments: async (files) => files.map((file) => ({ ...file, id: staged.id, stagedPath: staged.path })) }));
		const closed = box();
		await act(async () => { await closed.result.current.addFiles([new File(["sizes"], staged.name, { type: staged.mimeType })]); });
		closed.unmount();
		writeChatAttachments(scope, [staged]);

		releaseLostStagedFiles(scope, alive);

		const reopened = box();
		expect(reopened.result.current.attachments).toEqual([expect.objectContaining({ id: "staged", name: NOTES.name })]);
		expect(reopened.result.current.attachments[0].stagedPath).toBeUndefined();
	});

	it("leaves a send that may be out as it went", () => {
		writeChatComposerText(scope, "Add a size filter");
		writeChatAttachments(scope, [NOTES]);
		expect(prepareChatComposerDelivery(scope, {
			kind: "send", composerText: "Add a size filter", attachments: [NOTES], requestText: "Add a size filter", clientMessageId: "send-1",
		}).ok).toBe(true);
		const before = saved();
		releaseLostStagedFiles(scope, alive);
		expect(saved()).toEqual(before);
	});
});

/** Just enough IndexedDB for the copies: one store, whose keys are a scope and a file's id. */
function copyStore() {
	const rows = new Map<string, [scope: string, id: string]>();
	const request = <T,>(result: T) => {
		const pending = { result } as { result: T; onsuccess?: () => void };
		queueMicrotask(() => pending.onsuccess?.());
		return pending;
	};
	const store = {
		put: ({ scope, id }: { scope: string; id: string }) => request(rows.set(JSON.stringify([scope, id]), [scope, id])),
		getAllKeys: (scope: string) => request([...rows.values()].filter((key) => key[0] === scope)),
		delete: (key: [string, string]) => request(rows.delete(JSON.stringify(key))),
	};
	const transaction = () => {
		const running = { objectStore: () => store } as { objectStore: () => typeof store; oncomplete?: () => void };
		queueMicrotask(() => running.oncomplete?.());
		return running;
	};
	vi.stubGlobal("indexedDB", { open: () => request({ transaction }) });
	vi.stubGlobal("IDBKeyRange", { bound: ([scope]: [string]) => scope });
	return () => [...rows.values()].map(([, id]) => id).sort();
}

it("keeps the copies that a goal of any project may bring back, on each computer apart, until its Undo is over", async () => {
	vi.useFakeTimers();
	window.localStorage.clear();
	const copies = copyStore();
	const elsewhere = newChatDraftScope("box-a");
	const file = (id: string) => ({ ...NOTES, id, data: "c2l6ZXM=" });
	const goal = (over: Partial<SwarmRequest>): SwarmRequest =>
		({ projectId: "storefront", clientMessageId: "ao-task-1", createdAt: "2026-01-01T00:00:00Z", draftText: "Add a size filter", workers: [], boxFiles: [], files: [], ...over });
	try {
		await saveHeldFiles(scope, ["in-box", "staged", "held", "unnamed"].map(file));
		await saveHeldFiles(elsewhere, ["there", "unnamed-there"].map(file));
		writeChatAttachments(scope, [{ ...NOTES, id: "in-box" }]);
		useSwarmStore.setState({ requests: {
			"local:storefront": goal({ boxFiles: [{ ...NOTES, id: "staged" }] }),
			"local:warehouse": goal({ projectId: "warehouse", heldFiles: [{ ...NOTES, id: "held", path: "" }] }),
			"box-a:storefront": goal({ hostId: "box-a", boxFiles: [{ ...NOTES, id: "there" }] }),
		} });

		await pruneHeldFiles(scope);
		expect(copies()).toEqual(["held", "in-box", "staged", "there", "unnamed-there"]);
		await pruneHeldFiles(elsewhere);
		expect(copies()).toEqual(["held", "in-box", "staged", "there"]);

		dropSwarmRequest("box-a:storefront");
		// As another window sees it, which knows only what is stored.
		useSwarmStore.setState({ discarded: {} });
		await pruneHeldFiles(elsewhere);
		expect(copies()).toContain("there");
		await vi.advanceTimersByTimeAsync(SWARM_UNDO_MS);
		expect(copies()).toEqual(["held", "in-box", "staged"]);
	} finally {
		useSwarmStore.setState({ requests: {}, discarded: {} });
		vi.unstubAllGlobals();
		vi.useRealTimers();
	}
});
