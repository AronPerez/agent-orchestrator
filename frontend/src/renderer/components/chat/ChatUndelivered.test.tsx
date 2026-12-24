import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { OriginMessage, TurnOutcome } from "./ChatTimelineItems";
import type { ConversationMessage } from "../../types/conversation";
import { chatFixture } from "../../lib/chat-fixture";
import { appI18n } from "../../i18n";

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

	it("speaks the app's language, with the name where that language puts it", async () => {
		await appI18n.changeLanguage("ja");
		try {
			render(
				<>
					<OriginMessage message={message} />
					<TurnOutcome state="failed" error="controller ended before the message was delivered" />
				</>,
			);

			expect(screen.getByRole("link", { name: "Planner" }).parentElement).toHaveTextContent(
				"Planner に配信されませんでした",
			);
			expect(screen.getByText("配信されませんでした: 先にエージェントが停止しました")).toBeInTheDocument();
		} finally {
			await act(() => appI18n.changeLanguage("en"));
		}
	});

	it("shows a name that looks like markup as it is typed", () => {
		render(<OriginMessage message={{ ...message, text: note.replace("[Planner]", "[<b>Q&A</b>]") }} />);

		expect(screen.getByRole("link", { name: "<b>Q&A</b>" })).toHaveAttribute("href", "ao://sessions/p1/p1-1");
	});

	it("leaves another daemon note that quotes those words alone", () => {
		render(<OriginMessage message={{ ...message, clientMessageId: "report-batch:1" }} />);

		expect(screen.getByRole("button")).toHaveAccessibleName(/^Automation update /);
	});
});
