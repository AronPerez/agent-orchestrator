// A failed message the agent provably never got (`neverSent`) offers Retry like a
// failure the provider confirmed, and one press sends it once.
import { act, fireEvent, screen } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";

const { postMock } = vi.hoisted(() => ({ postMock: vi.fn() }));

vi.mock("../../lib/api-client", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../../lib/api-client")>();
	return { ...actual, apiClient: { ...actual.apiClient, POST: postMock } };
});

import { ChatWorkspace } from "./ChatWorkspace";
import { toSnapshot, useConversationCommands } from "../../hooks/useConversation";
import { renderChat } from "../../test/render-chat";

const AT = "2026-12-31T16:00:00Z";
const RETRY = { name: "Retry this turn" };

/** What the daemon answers for a chat whose only message failed before a provider confirmed it. */
function failedMessage(neverSent?: boolean) {
	return toSnapshot({
		conversationId: "conv-1", sessionId: "ao-1", mode: "chat", controller: "ready", latestSequence: 1,
		continueTurnId: "", branchedFromEarlierMessage: false, hasMoreBefore: false, nativeForkAvailableAfterSequence: 0,
		settings: {}, activities: [],
		messages: [{
			id: "message-1", turnId: "turn-1", sequence: 1, revision: 1, role: "user", origin: "human",
			text: "Run the tests", streaming: false, createdAt: AT,
		}] as never,
		turns: [{ id: "turn-1", state: "failed", requestedAt: AT, completedAt: AT, errorMessage: "The agent stopped", hasHumanPrompt: true, neverSent }],
	});
}

function Chat({ neverSent }: { neverSent?: boolean }) {
	const { retryControl } = useConversationCommands("ao-1");
	return <ChatWorkspace snapshot={failedMessage(neverSent)} retryControl={retryControl} />;
}

beforeEach(() => {
	postMock.mockReset().mockReturnValue(new Promise(() => {}));
});

it("sends a never-sent message once on a double click", async () => {
	renderChat(<Chat neverSent />);
	const retry = screen.getByRole("button", RETRY);

	// Both clicks land before the pending state is drawn.
	await act(async () => {
		fireEvent.click(retry);
		fireEvent.click(retry);
	});

	expect(postMock).toHaveBeenCalledTimes(1);
	expect(postMock).toHaveBeenCalledWith(
		"/api/v1/sessions/{sessionId}/conversation/turns/{turnId}/retry",
		expect.objectContaining({ params: { path: { sessionId: "ao-1", turnId: "turn-1" } } }),
	);
});

it.each([undefined, false])("offers no retry when the daemon answers neverSent: %s", (neverSent) => {
	renderChat(<Chat neverSent={neverSent} />);

	expect(screen.getByText("Run the tests")).toBeTruthy();
	expect(screen.queryByRole("button", RETRY)).toBeNull();
});
