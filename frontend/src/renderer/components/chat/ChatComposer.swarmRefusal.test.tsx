import { act, fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { describe, expect, it, vi } from "vitest";
import { typeInLexicalEditor } from "../../test/lexical";
import { SwarmBoxContext, type SwarmBox } from "../swarm/SwarmBoxContext";
import { TooltipProvider } from "../ui/tooltip";
import { ChatComposer, type ChatComposerHandle } from "./ChatComposer";

const BRIEF = "Add a size filter";

async function refuseSend(draftSessionId: string, code: string, message: string, extra?: { hideInSwarm?: boolean }) {
	const box = createRef<ChatComposerHandle>();
	const onSend = vi.fn().mockRejectedValue(Object.assign(new Error(message), { code, ...extra }));
	const ui = (on: boolean) => (
		<TooltipProvider>
			<SwarmBoxContext.Provider value={{ draftSessionId, on, cards: [] } as Partial<SwarmBox> as SwarmBox}>
				<ChatComposer focusRef={box} draftSessionId={draftSessionId} onSend={onSend} />
			</SwarmBoxContext.Provider>
		</TooltipProvider>
	);
	const view = render(ui(false));
	const field = screen.getByLabelText("Message the agent");
	await typeInLexicalEditor(field, BRIEF);
	fireEvent.keyDown(field, { key: "Enter" });
	expect(await screen.findByRole("alert")).toHaveTextContent(message);
	return { box, setSwarm: (on: boolean) => view.rerender(ui(on)) };
}

describe("the reason of a refused send while Swarm is on", () => {
	it("stays when it is not about starting a task", async () => {
		const { setSwarm } = await refuseSend("swarm-other-refusal", "ATTACHMENT_TOO_LARGE", "The file is too large");
		setSwarm(true);
		expect(screen.getByRole("alert")).toHaveTextContent("The file is too large");
	});

	it("stays for a local draft-save failure that shares TASK_CREATE_FAILED", async () => {
		const { setSwarm } = await refuseSend("swarm-draft-save-refusal", "TASK_CREATE_FAILED", "Draft could not be saved locally");
		setSwarm(true);
		expect(screen.getByRole("alert")).toHaveTextContent("Draft could not be saved locally");
		setSwarm(false);
		expect(screen.getByRole("alert")).toHaveTextContent("Draft could not be saved locally");
	});

	it("hides a refused start while Swarm is on and clears it once a swarm took its text", async () => {
		const { box, setSwarm } = await refuseSend("swarm-took-text", "TASK_CREATE_FAILED", "Agent is not installed", { hideInSwarm: true });
		setSwarm(true);
		expect(screen.queryByRole("alert")).toBeNull();
		setSwarm(false);
		expect(screen.getByRole("alert")).toHaveTextContent("Agent is not installed");
		setSwarm(true);
		expect(screen.queryByRole("alert")).toBeNull();
		act(() => { expect(box.current!.takeSent!("swarm-took-text", BRIEF)).toEqual([]); });
		setSwarm(false);
		expect(screen.queryByRole("alert")).toBeNull();
	});
});
