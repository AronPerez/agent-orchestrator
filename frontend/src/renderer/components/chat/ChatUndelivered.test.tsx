import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { OriginMessage, TurnOutcome } from "./ChatTimelineItems";
import type { ConversationMessage } from "../../types/conversation";
import { chatFixture } from "../../lib/chat-fixture";

const note =
	"Your message to [Planner](ao://sessions/p1/p1-1) was not delivered: the agent stopped first. " +
	"Send it again if it is still needed.\n\nYour message:\nPlease check the release notes.";

const source = chatFixture.items.find((item) => item.id === "m-4") as ConversationMessage;
const message: ConversationMessage = {
	...source,
	origin: "automation",
	senderSessionId: undefined,
	senderDisplayName: undefined,
	senderLabel: undefined,
	clientMessageId: "ao-undelivered-turn-1",
	text: note,
};

describe("a message that never reached its agent", () => {
	it("says so on the receiver's turn instead of blaming a turn that never ran", () => {
		render(<TurnOutcome state="failed" error="controller ended before the message was delivered" />);

		expect(screen.getByText("Not delivered: the agent stopped first")).toBeInTheDocument();
		expect(screen.queryByText("The agent ran into a problem")).not.toBeInTheDocument();
		expect(screen.queryByText(/controller ended/)).not.toBeInTheDocument();
	});

	it("names the receiver on the sender's folded note and keeps the message inside", async () => {
		const user = userEvent.setup();
		render(<OriginMessage message={message} />);

		const toggle = screen.getByRole("button");
		expect(toggle).toHaveAccessibleName(/^Not delivered to Planner /);
		expect(screen.getByRole("link", { name: "Planner" })).toHaveAttribute("href", "ao://sessions/p1/p1-1");
		expect(screen.queryByText(/release notes/)).not.toBeInTheDocument();

		await user.click(toggle);
		expect(screen.getByText(/release notes/)).toBeInTheDocument();
	});

	it("leaves another daemon note that quotes those words alone", () => {
		render(<OriginMessage message={{ ...message, clientMessageId: "report-batch:1" }} />);

		expect(screen.getByRole("button")).toHaveAccessibleName(/^Automation update /);
	});
});
