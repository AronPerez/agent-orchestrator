import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import { chatFixtureSettled } from "../../lib/chat-fixture";
import { typeInLexicalEditor } from "../../test/lexical";
import { renderChat } from "../../test/render-chat";
import { ReviewerChatSurface } from "./ReviewerChatSurface";

const mocks = vi.hoisted(() => ({ state: "hibernated", post: vi.fn(), get: vi.fn() }));
vi.mock("../NotificationCenter", () => ({ NotificationCenter: () => null }));
vi.mock("../../lib/host-clients", async (original) => ({
	...(await original<object>()),
	clientForSessionHost: () => ({ POST: mocks.post, GET: mocks.get, PATCH: mocks.post }),
}));
vi.mock("../../hooks/useReviewerConversation", async (original) => ({
	...(await original<object>()),
	useReviewerConversation: () => ({
		snapshot: { ...chatFixtureSettled, controller: { state: mocks.state } },
		isLoading: false, hasOlder: false, isLoadingOlder: false, loadOlder: () => {},
	}),
}));

const page = () => <ReviewerChatSurface reviewId="review-1" workerSessionId="worker-1" onOpenShell={() => {}} />;

beforeEach(() => {
	mocks.state = "hibernated";
	mocks.post.mockReset().mockResolvedValue({ data: {} });
	mocks.get.mockReset().mockResolvedValue({ data: { models: [{ id: "review-model", displayName: "Review model", efforts: [] }] } });
});

it("takes a message for a sleeping reviewer, and leaves its settings until it is back", async () => {
	const view = renderChat(page());
	expect(screen.queryByRole("button", { name: "Resume agent" })).not.toBeInTheDocument();
	expect(screen.getByRole("button", { name: "Approval policy for the next turn" })).toBeDisabled();
	const box = screen.getByLabelText("Message the agent");
	await typeInLexicalEditor(box, "why is this a bug?");
	fireEvent.keyDown(box, { key: "Enter" });
	await waitFor(() => expect(mocks.post).toHaveBeenCalledWith("/api/v1/reviews/{reviewId}/conversation/messages", expect.objectContaining({
		body: expect.objectContaining({ text: "why is this a bug?" }),
	})));
	expect(mocks.get).not.toHaveBeenCalled();

	mocks.state = "ready";
	view.rerender(page());
	expect(await screen.findByRole("button", { name: "Model and reasoning effort for the next turn" })).toBeEnabled();
});

it("gives back a message that could not wake the reviewer", async () => {
	renderChat(page());
	mocks.post.mockResolvedValue({ error: { code: "CHAT_RESUME_FAILED", message: "the stored provider conversation could not be resumed" } });
	const box = screen.getByLabelText("Message the agent");
	await typeInLexicalEditor(box, "why is this a bug?");
	fireEvent.keyDown(box, { key: "Enter" });
	expect(await screen.findByText(/could not be resumed/)).toBeVisible();
	await waitFor(() => expect(screen.getByLabelText("Message the agent")).toHaveTextContent("why is this a bug?"));
});
