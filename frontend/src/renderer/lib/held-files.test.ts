import { beforeEach, describe, expect, it } from "vitest";
import { newChatDraftScope, prepareChatComposerDelivery, readChatSessionDraft, writeChatAttachments, writeChatComposerText } from "./chat-drafts";
import { noteStagedIn, releaseLostStagedFiles } from "./held-files";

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
