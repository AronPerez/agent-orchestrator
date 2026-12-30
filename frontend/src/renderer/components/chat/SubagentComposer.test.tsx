import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { SubagentSourceContext, type SubagentSource } from "../../hooks/subagent-source";
import { renderChat as render } from "../../test/render-chat";
import type { ConversationSnapshot } from "../../types/conversation";
import { SubagentComposer } from "./SubagentComposer";

const AT = "2026-08-24T00:00:00Z";

function askedWithAMessageWaiting(state: ConversationSnapshot["controller"]["state"]): ConversationSnapshot {
	return {
		conversationId: "c1", sessionId: "child", harness: "claude-code", controller: { state }, settings: {}, capabilities: [],
		turns: [{ id: "asked", state: "completed", requestedAt: AT }, { id: "next", state: "queued", requestedAt: AT }],
		items: [
			{
				kind: "activity", id: "input-1", turnId: "asked", sequence: 1, revision: 0, activityKind: "user_input", status: "pending",
				requestId: "ao-ask-1", summary: "Which port?", createdAt: AT,
				detail: { inputMode: "form", message: "Which port?", schema: {
					type: "object", required: ["port"],
					properties: { port: { type: "string", title: "Which port?", oneOf: [{ const: "4100", title: "4100" }, { const: "4200", title: "4200" }] } },
				} },
			},
			{ kind: "message", id: "m2", turnId: "next", sequence: 2, revision: 0, role: "user", origin: "human", text: "Use the staging data.", streaming: false, createdAt: AT },
		],
	} as unknown as ConversationSnapshot;
}

function show(state: ConversationSnapshot["controller"]["state"]) {
	const resolveInput = vi.fn();
	const source = { useCommands: () => ({ resolveInput, resolve: vi.fn(), send: vi.fn(), interrupt: vi.fn(), acknowledgeAcceptedTurn: vi.fn(), busy: false }) } as unknown as SubagentSource;
	render(<SubagentSourceContext.Provider value={source}><SubagentComposer sessionId="child" snapshot={askedWithAMessageWaiting(state)} /></SubagentSourceContext.Provider>);
	return resolveInput;
}

it("offers a subagent's question while its agent is alive, also with a message waiting", async () => {
	const resolveInput = show("ready");
	await userEvent.click(screen.getByText("4100"));
	await userEvent.click(screen.getByRole("button", { name: "Continue" }));
	expect(resolveInput).toHaveBeenCalledExactlyOnceWith("ao-ask-1", "accept", { port: "4100" });
});

it("does not offer a subagent's question once its agent is gone, though a message waits", () => {
	show("stopped");
	expect(screen.getByTestId("subagent-composer")).toBeInTheDocument();
	expect(screen.queryByText("Which port?")).not.toBeInTheDocument();
});
