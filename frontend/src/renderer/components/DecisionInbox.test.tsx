import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DecisionInboxEntry } from "../lib/decision-inbox";
import { TYPED_NAMES } from "../test/typed-names";
import { DecisionInbox } from "./DecisionInbox";

const entry: DecisionInboxEntry = {
	sourceHostId: "remote-a",
	sourceHostLabel: "Studio laptop",
	call: {
		id: "dec_1",
		link: "ao://decisions/dec_1",
		state: "needs_you",
		stateLabel: "Needs you",
		title: "Which release path should checkout use?",
		context: "The fast path reaches customers today but skips the extended soak.",
		options: [
			{ label: "Ship today", consequence: "Release after the focused checks.", recommended: true },
			{ label: "Soak overnight", consequence: "Delay release by one day for the full suite." },
		],
		links: [],
		projectId: "checkout",
		projectName: "Checkout",
		hostId: "h_origin",
		machineLabel: "Mac mini",
		ownerSessionId: "worker-1",
		ownerSessionName: "Release worker",
		raisedAt: "2026-11-18T10:00:00Z",
		retired: false,
	},
};

const planEntry: DecisionInboxEntry = {
	...entry,
	call: {
		...entry.call,
		title: "Approve this plan?",
		reference: "plan-first",
		options: [
			{ label: "Approve", consequence: "Start implementation exactly as planned.", recommended: true },
			{ label: "Approve with changes", consequence: "Apply the approval note, then start implementation." },
			{ label: "Do not proceed", consequence: "Stop without implementation changes." },
		],
	},
};

describe("DecisionInbox", () => {
	beforeEach(() => sessionStorage.clear());
	it("restores an unsent linked-machine note when the bell is reopened", async () => {
		sessionStorage.clear();
		const sample: DecisionInboxEntry = { ...planEntry, call: { ...planEntry.call, id: "dec_lantern", title: "When should the lantern be checked?", options: [{ label: "Proceed", consequence: "" }, { label: "Approve with changes", consequence: "" }] } };
		const props = { entries: [sample], isLoading: false, loadFailed: false, onAnswer: vi.fn(), onRetry: vi.fn() };
		const view = render(<DecisionInbox {...props} />);
		await userEvent.type(screen.getByLabelText("Changes"), "Check the lamp");
		view.unmount();
		render(<DecisionInbox {...props} />);
		expect(screen.getByLabelText("Changes")).toHaveValue("Check the lamp");
		expect(props.onAnswer).not.toHaveBeenCalled();
	});

	it("omits an empty choice description", () => {
		const noDescription = { ...entry, call: { ...entry.call, options: [{ label: "Request changes", consequence: "" }] } };
		const { container } = render(<DecisionInbox entries={[noDescription]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} />);
		expect(screen.getByRole("button", { name: "Request changes" })).not.toHaveAttribute("aria-describedby");
		expect(container.querySelector("#decision-dec_1-option-1")).toBeNull();
	});
	it("shows the exact ask, identity, consequences, and recommendation", () => {
		render(<DecisionInbox entries={[entry]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} />);

		expect(screen.getByText("Decision needed · Checkout")).toBeInTheDocument();
		expect(screen.getByText("Which release path should checkout use?")).toBeInTheDocument();
		expect(screen.getByText(entry.call.context)).toBeInTheDocument();
		expect(screen.getByText("Release worker · Mac mini")).toBeInTheDocument();
		expect(screen.getByText("Release after the focused checks.")).toBeInTheDocument();
		expect(screen.getByText("Delay release by one day for the full suite.")).toBeInTheDocument();
		expect(screen.getByText("Recommended")).toBeInTheDocument();
	});

	it("gives the reason for the recommendation under the recommended option", () => {
		const withReason: DecisionInboxEntry = { ...entry, call: { ...entry.call, recommendWhy: "The soak found nothing in the last ten releases." } };
		render(<DecisionInbox entries={[withReason]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} />);
		expect(screen.getByText("Recommended: The soak found nothing in the last ten releases.")).toBeInTheDocument();
		// The button that takes it says why, along with what it leads to.
		expect(screen.getByRole("button", { name: /^Ship today/ })).toHaveAccessibleDescription("Release after the focused checks. Recommended: The soak found nothing in the last ten releases.");
		expect(screen.getByRole("button", { name: "Soak overnight" })).toHaveAccessibleDescription("Delay release by one day for the full suite.");
	});

	it("sends the one-based offered option inline", async () => {
		const onAnswer = vi.fn();
		render(<DecisionInbox entries={[entry]} isLoading={false} loadFailed={false} onAnswer={onAnswer} onRetry={vi.fn()} />);

		await userEvent.click(screen.getByRole("button", { name: "Soak overnight" }));
		expect(onAnswer).toHaveBeenCalledWith(entry, 2);
	});

	it("requires and sends the note for a plan approval with changes", async () => {
		const onAnswer = vi.fn();
		render(<DecisionInbox entries={[planEntry]} isLoading={false} loadFailed={false} onAnswer={onAnswer} onRetry={vi.fn()} />);

		const submit = screen.getByRole("button", { name: "Approve with changes" });
		expect(submit).toBeDisabled();

		await userEvent.type(screen.getByLabelText("Changes"), "  Add a rollback step.  ");
		expect(submit).toBeEnabled();
		await userEvent.click(submit);

		expect(onAnswer).toHaveBeenCalledWith(planEntry, 2, "Add a rollback step.");
	});

	it("disables every choice for the call while its answer is being sent", () => {
		render(
			<DecisionInbox
				entries={[entry]}
				isLoading={false}
				loadFailed={false}
				onAnswer={vi.fn()}
				onRetry={vi.fn()}
				pending={{ sourceHostId: "remote-a", callId: "dec_1", option: 1 }}
			/>,
		);

		expect(screen.getByRole("button", { name: /Ship today/ })).toBeDisabled();
		expect(screen.getByRole("button", { name: "Soak overnight" })).toBeDisabled();
	});

	it("serializes answers while one call is being sent", () => {
		const other = {
			...entry,
			call: { ...entry.call, id: "dec_2", title: "Which rollout region should go first?" },
		};
		render(
			<DecisionInbox
				entries={[entry, other]}
				isLoading={false}
				loadFailed={false}
				onAnswer={vi.fn()}
				onRetry={vi.fn()}
				pending={{ sourceHostId: "remote-a", callId: "dec_1", option: 1 }}
			/>,
		);

		expect(screen.getAllByRole("button", { name: /Ship today/ })).toHaveLength(2);
		for (const button of screen.getAllByRole("button")) expect(button).toBeDisabled();
	});

	it("keeps the ask actionable after an answer fails", () => {
		render(
			<DecisionInbox
				entries={[entry]}
				isLoading={false}
				loadFailed={false}
				onAnswer={vi.fn()}
				onRetry={vi.fn()}
				answerError={{ sourceHostId: "remote-a", callId: "dec_1", message: "The call changed." }}
			/>,
		);

		expect(screen.getByRole("alert")).toHaveTextContent("The call changed.");
		expect(screen.getByRole("button", { name: /Ship today/ })).toBeEnabled();
	});

	it("offers a retry when decision calls could not load", async () => {
		const onRetry = vi.fn();
		render(<DecisionInbox entries={[]} isLoading={false} loadFailed onAnswer={vi.fn()} onRetry={onRetry} />);

		expect(screen.getByText("Could not load decisions.")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Retry" }));
		expect(onRetry).toHaveBeenCalledTimes(1);
	});

	it("marks a call whose announcement is unread the way unread notification rows are marked", () => {
		render(
			<DecisionInbox entries={[entry]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} unreadCallIds={new Set(["dec_1"])} />,
		);
		const card = screen.getByRole("listitem");
		expect(card).toHaveClass("bg-interactive-hover");
		expect(screen.getByText("Unread")).toHaveClass("sr-only");
	});

	it("leaves a read call unmarked", () => {
		render(<DecisionInbox entries={[entry]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} unreadCallIds={new Set()} />);
		expect(screen.getByRole("listitem")).not.toHaveClass("bg-interactive-hover");
		expect(screen.queryByText("Unread")).not.toBeInTheDocument();
	});

	it("holds every choice for a call whose answer may already be recorded until it is checked again", async () => {
		const onAnswer = vi.fn();
		const onRetry = vi.fn();
		render(
			<DecisionInbox
				entries={[entry]}
				held={new Map([["remote-a:dec_1", "unconfirmed" as const]])}
				isLoading={false}
				loadFailed={false}
				onAnswer={onAnswer}
				onRetry={onRetry}
			/>,
		);
		for (const name of ["Ship today", "Soak overnight"]) {
			expect(screen.getByRole("button", { name: new RegExp(name) })).toBeDisabled();
		}
		expect(screen.getByRole("status")).toHaveTextContent("Your answer may have been recorded. Check again before sending it.");
		await userEvent.click(screen.getByRole("button", { name: "Check again" }));
		expect(onRetry).toHaveBeenCalledTimes(1);
		expect(onAnswer).not.toHaveBeenCalled();
	});

	it("holds the choices without the notice while another surface's answer is in flight", () => {
		render(
			<DecisionInbox entries={[entry]} held={new Map([["remote-a:dec_1", "sending" as const]])} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} />,
		);
		expect(screen.getByRole("button", { name: /Ship today/ })).toBeDisabled();
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
	});

	describe("short card for a call this computer can open", () => {
		const props = (onAnswer = vi.fn(), onOpen = vi.fn()) => ({ entries: [entry], isLoading: false, loadFailed: false, onAnswer, onRetry: vi.fn(), onOpen, canOpen: () => true });

		it("shows the recommendation, takes it in one click, and opens the call for the rest", async () => {
			const onAnswer = vi.fn();
			const onOpen = vi.fn();
			render(<DecisionInbox {...props(onAnswer, onOpen)} />);
			expect(screen.getByText(/^Recommended:/).closest("p")).toHaveTextContent("Recommended: Ship today");
			expect(screen.queryByText(entry.call.context)).not.toBeInTheDocument();
			expect(screen.queryByRole("button", { name: /Soak overnight/ })).not.toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Ship today" }));
			expect(onAnswer).toHaveBeenCalledWith(entry, 1);
			await userEvent.click(screen.getByRole("button", { name: "Open · 1 other option" }));
			await userEvent.click(screen.getByRole("button", { name: entry.call.title }));
			expect(onOpen).toHaveBeenCalledTimes(2);
			expect(onOpen).toHaveBeenCalledWith(entry);
		});

		it("gives the reason with the recommendation, and with the button that takes it", () => {
			const withReason = { ...entry, call: { ...entry.call, recommendWhy: "The soak found nothing in the last ten releases." } };
			render(<DecisionInbox {...props()} entries={[withReason]} />);
			expect(screen.getByText(/^Recommended:/).closest("p")).toHaveTextContent("Recommended: Ship today · The soak found nothing in the last ten releases.");
			expect(screen.getByRole("button", { name: "Ship today" })).toHaveAccessibleDescription("Recommended: Ship today · The soak found nothing in the last ten releases.");
		});

		it("opens the call, not send, when the call takes several options", async () => {
			const onAnswer = vi.fn();
			const onOpen = vi.fn();
			const several = { ...entry, call: { ...entry.call, choose: "several" as const } };
			render(<DecisionInbox {...props(onAnswer, onOpen)} entries={[several]} />);
			await userEvent.click(screen.getByRole("button", { name: "Ship today" }));
			expect(onAnswer).not.toHaveBeenCalled();
			expect(onOpen).toHaveBeenCalledWith(several);
		});

		it("opens the call, not send, when the recommendation needs a note", async () => {
			const onAnswer = vi.fn();
			const onOpen = vi.fn();
			const changes = { ...planEntry, call: { ...planEntry.call, options: planEntry.call.options.map((option, index) => ({ ...option, recommended: index === 1 })) } };
			render(<DecisionInbox {...props(onAnswer, onOpen)} entries={[changes]} />);
			await userEvent.click(screen.getByRole("button", { name: "Approve with changes" }));
			expect(onAnswer).not.toHaveBeenCalled();
			expect(onOpen).toHaveBeenCalledWith(changes);
		});

		it("offers only Open when nothing is recommended", () => {
			const none = { ...entry, call: { ...entry.call, options: entry.call.options.map((option) => ({ ...option, recommended: false })) } };
			render(<DecisionInbox {...props()} entries={[none]} />);
			expect(screen.queryByText(/^Recommended:/)).not.toBeInTheDocument();
			expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual([entry.call.title, "Open"]);
		});

		it("keeps the full card, and the changes typed in it, when the call becomes openable while they are unsent", async () => {
			const { rerender } = render(<DecisionInbox {...props()} entries={[planEntry]} canOpen={() => false} />);
			await userEvent.type(screen.getByLabelText("Changes"), "Keep the old endpoint");
			// The call syncs here while the changes are being typed.
			rerender(<DecisionInbox {...props()} entries={[planEntry]} canOpen={() => true} />);
			expect(screen.getByLabelText("Changes")).toHaveValue("Keep the old endpoint");
			expect(screen.queryByRole("button", { name: /^Open/ })).not.toBeInTheDocument();
			// Once the text is gone, the card turns short.
			await userEvent.clear(screen.getByLabelText("Changes"));
			expect(screen.getByRole("button", { name: /^Open/ })).toBeInTheDocument();
		});

		it("keeps a note being typed when the call moves from a linked machine's list to this computer's", async () => {
			const { rerender } = render(<DecisionInbox {...props()} entries={[planEntry]} canOpen={() => false} />);
			await userEvent.type(screen.getByLabelText("Changes"), "Keep the old endpoint");
			rerender(<DecisionInbox {...props()} entries={[{ ...planEntry, sourceHostId: "local", sourceHostLabel: "" }]} canOpen={() => true} />);
			expect(screen.getByLabelText("Changes")).toHaveValue("Keep the old endpoint");
		});

		it("keeps every option for a call it cannot open here yet", () => {
			render(<DecisionInbox {...props()} canOpen={() => false} />);
			expect(screen.getByText(entry.call.context)).toBeInTheDocument();
			expect(screen.getByRole("button", { name: /Soak overnight/ })).toBeInTheDocument();
			expect(screen.queryByRole("button", { name: /^Open/ })).not.toBeInTheDocument();
		});
	});
});

it.each(TYPED_NAMES)("shows the recommended option %s as typed", (name) => {
	const named: DecisionInboxEntry = { ...entry, call: { ...entry.call, options: [{ label: name, consequence: "", recommended: true }] } };
	const { container } = render(<DecisionInbox entries={[named]} isLoading={false} loadFailed={false} onAnswer={vi.fn()} onRetry={vi.fn()} onOpen={vi.fn()} canOpen={() => true} />);
	const label = container.querySelector("p span.font-medium.text-foreground")!;
	expect(label.textContent).toBe(name);
	expect(label.parentElement!.textContent).toBe(`Recommended: ${name}`);
});
