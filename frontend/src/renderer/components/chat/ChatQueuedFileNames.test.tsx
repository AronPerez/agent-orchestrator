import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { rememberAttachmentName } from "../../lib/chat-attachment-names";
import { chatFixtureEmpty } from "../../lib/chat-fixture";
import { sessionUiKey } from "../../lib/hosts";
import { renderChat } from "../../test/render-chat";
import type { ConversationSnapshot } from "../../types/conversation";
import { ChatWorkspace } from "./ChatWorkspace";

it("keeps the queued card's file names when editing on a remote host", async () => {
	const chat = sessionUiKey(chatFixtureEmpty.sessionId, "box-a");
	const other = sessionUiKey(chatFixtureEmpty.sessionId, "box-b");
	const named = ".ao/attachments/attachment-1.docx";
	const cached = ".ao/attachments/attachment-2.csv";
	const unknown = ".ao/attachments/attachment-3.txt";
	rememberAttachmentName(named, "stale.docx", chat);
	rememberAttachmentName(cached, "totals.csv", chat);
	rememberAttachmentName(unknown, "private.txt", other);

	const now = "2026-09-06T10:00:00Z";
	const snapshot: ConversationSnapshot = {
		...chatFixtureEmpty,
		latestSequence: 1,
		turns: [{ id: "queued", state: "queued", requestedAt: now }],
		items: [{
			kind: "message", id: "message", turnId: "queued", sequence: 1, revision: 0,
			role: "user", origin: "human", streaming: false, createdAt: now,
			text: `Check\n\nAttached files (read these files in the workspace):\n- ${named} (name "plan.docx")\n- ${cached}\n- ${unknown}`,
		}],
	};
	renderChat(<ChatWorkspace snapshot={snapshot} remoteHostId="box-a" uiSessionId={chat} onSend={vi.fn()} onEditQueuedTurn={vi.fn()} />);

	const names = ["plan.docx", "totals.csv", "attachment-3.txt"];
	expect(screen.getByTestId("queued-message-files")).toHaveAttribute("title", names.join(", "));
	await userEvent.click(screen.getByRole("button", { name: "Edit queued message" }));
	for (const name of names) expect(screen.getByLabelText(`Remove ${name}`)).toBeVisible();
});
