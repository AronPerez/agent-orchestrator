import { useState } from "react";
import userEvent from "@testing-library/user-event";
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { NewTaskGoalDraft } from "../stores/new-task-goal-store";
import { NewTaskGoalFields } from "./NewTaskGoalFields";

const NEEDS_LIMIT = "Add a time limit, or clear the goal.";
const NOTE = "When time is up, the worker is asked to wrap up. It isn't stopped, and spending isn't capped.";

function Harness({ initial, disabled, onSubmit, onChange }: {
	initial?: NewTaskGoalDraft;
	disabled?: boolean;
	onSubmit?: () => void;
	onChange?: (draft: NewTaskGoalDraft | undefined) => void;
}) {
	const [open, setOpen] = useState(Boolean(initial));
	const [draft, setDraft] = useState(initial);
	return (
		<form onSubmit={(event) => { event.preventDefault(); onSubmit?.(); }}>
			<NewTaskGoalFields
				open={open}
				onOpen={() => setOpen(true)}
				draft={draft}
				onChange={(next) => { setDraft(next); onChange?.(next); }}
				disabled={disabled}
			/>
			<button type="submit">Send</button>
		</form>
	);
}

const goalField = () => screen.getByRole("textbox", { name: "Goal" });
const limitField = () => screen.getByRole("combobox", { name: "Time limit" });

describe("NewTaskGoalFields", () => {
	it("starts as a quiet Goal button that opens both fields and focuses the goal", async () => {
		const user = userEvent.setup();
		render(<Harness />);
		const button = screen.getByRole("button", { name: "Goal" });
		expect(button).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByText("Time limit")).toBeNull();
		expect(screen.queryByText(NOTE)).toBeNull();

		button.focus();
		await user.keyboard("{Enter}");
		expect(screen.queryByRole("button", { name: "Goal" })).toBeNull();
		expect(goalField()).toHaveFocus();
		expect(goalField()).toHaveAttribute("placeholder", "Optional");
		expect(limitField()).toHaveTextContent("Optional");
		expect(limitField()).toHaveAccessibleDescription(NOTE);
		expect(screen.queryByRole("alert")).toBeNull();
	});

	it("does not take focus when it is drawn already open", () => {
		render(<Harness initial={{ goal: "Ship the size filter", timeboxSeconds: 7200 }} />);
		expect(goalField()).not.toHaveFocus();
		expect(limitField()).toHaveTextContent("2 hours");
	});

	it("keeps the time limit off until the goal has text, and off again once it is cleared", async () => {
		const user = userEvent.setup();
		const onChange = vi.fn();
		render(<Harness onChange={onChange} />);
		await user.click(screen.getByRole("button", { name: "Goal" }));
		expect(limitField()).toBeDisabled();
		await user.type(goalField(), "   ");
		expect(limitField()).toBeDisabled();
		await user.type(goalField(), "Ship it");
		expect(limitField()).toBeEnabled();

		limitField().focus();
		await user.keyboard("{Enter}");
		expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["Optional", "30 minutes", "1 hour", "2 hours", "4 hours"]);
		await user.click(screen.getByRole("option", { name: "4 hours" }));
		expect(onChange).toHaveBeenLastCalledWith({ goal: "   Ship it", timeboxSeconds: 14_400 });

		await user.clear(goalField());
		expect(onChange).toHaveBeenLastCalledWith(undefined);
		expect(limitField()).toBeDisabled();
		expect(limitField()).toHaveTextContent("Optional");
		expect(screen.queryByRole("alert")).toBeNull();
	});

	it("says a goal alone needs a time limit, tied to both fields, until one is picked", async () => {
		const user = userEvent.setup();
		render(<Harness initial={{ goal: "Ship it" }} />);
		expect(screen.getByRole("alert")).toHaveTextContent(NEEDS_LIMIT);
		expect(goalField()).toHaveAccessibleDescription(`${NEEDS_LIMIT} ${NOTE}`);
		expect(limitField()).toHaveAccessibleDescription(`${NEEDS_LIMIT} ${NOTE}`);
		limitField().focus();
		await user.keyboard("{Enter}");
		await user.click(screen.getByRole("option", { name: "30 minutes" }));
		expect(screen.queryByRole("alert")).toBeNull();
	});

	it("takes no more than 1,000 characters", async () => {
		const user = userEvent.setup();
		const onChange = vi.fn();
		render(<Harness initial={{ goal: "a".repeat(999), timeboxSeconds: 3600 }} onChange={onChange} />);
		await user.type(goalField(), "bcd");
		expect(goalField()).toHaveValue(`${"a".repeat(999)}b`);
		expect(onChange).toHaveBeenLastCalledWith({ goal: `${"a".repeat(999)}b`, timeboxSeconds: 3600 });
	});

	it("does not send the task on Enter in the goal", async () => {
		const user = userEvent.setup();
		const onSubmit = vi.fn();
		render(<Harness initial={{ goal: "Ship it", timeboxSeconds: 3600 }} onSubmit={onSubmit} />);
		await user.type(goalField(), "{Enter}");
		expect(onSubmit).not.toHaveBeenCalled();
	});

	it("keeps a press in its fields from the composer around it", async () => {
		const user = userEvent.setup();
		const onMouseDown = vi.fn();
		render(<div onMouseDown={onMouseDown}><Harness initial={{ goal: "Ship it" }} /></div>);
		await user.click(goalField());
		expect(onMouseDown).not.toHaveBeenCalled();
		expect(goalField()).toHaveFocus();
	});

	it("shows a saved send's values without letting them change", () => {
		const { rerender } = render(<Harness initial={{ goal: "Ship it", timeboxSeconds: 1800 }} disabled />);
		expect(goalField()).toBeDisabled();
		expect(limitField()).toBeDisabled();
		expect(limitField()).toHaveTextContent("30 minutes");
		rerender(<Harness key="closed" disabled />);
		expect(screen.getByRole("button", { name: "Goal" })).toBeDisabled();
	});
});
