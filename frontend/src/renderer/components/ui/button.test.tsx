import { act, fireEvent, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LOADING_DELAY_MS, setLoadingDelayForTest } from "../../lib/loading-delay";
import { Button, buttonVariants } from "./button";

it("keeps quiet links in the shared recipe with disabled styling and wrapping", () => {
	const recipe = buttonVariants({ variant: "link-quiet", size: "none", shape: "pill" });
	expect(recipe).toContain("hover:underline");
	expect(recipe).toContain("focus-visible:underline");
	expect(recipe).toContain("disabled:opacity-50");
	expect(recipe).toContain("rounded-full");
	const { getByRole } = render(<Button variant="link-quiet" disabled>Sample title</Button>);
	const button = getByRole("button", { name: "Sample title" });
	expect(button).toBeDisabled();
	expect(button).toHaveClass("disabled:opacity-50", "disabled:pointer-events-none");
	expect(button).not.toHaveClass("whitespace-nowrap");
});

it("keeps an opt-in disabled button focusable without activating or submitting", async () => {
	const user = userEvent.setup();
	const click = vi.fn();
	const capture = vi.fn();
	const submit = vi.fn((event: React.FormEvent<HTMLFormElement>) => event.preventDefault());
	const form = (disabled: boolean) => <form onSubmit={submit}><Button type="submit" disabled={disabled} focusableWhenDisabled onClick={click} onClickCapture={capture}>Send</Button></form>;
	const { getByRole, rerender } = render(form(true));
	const button = getByRole("button", { name: "Send" });
	await user.tab();
	expect(button).toHaveFocus();
	expect(button).toHaveAttribute("aria-disabled", "true");
	expect(button).toBeEnabled();
	await user.keyboard("{Enter}[Space]");
	fireEvent.click(button);
	expect(click).not.toHaveBeenCalled();
	expect(capture).not.toHaveBeenCalled();
	expect(submit).not.toHaveBeenCalled();
	rerender(form(false));
	expect(button).toHaveFocus();
	await user.keyboard("{Enter}");
	expect(click).toHaveBeenCalledOnce();
	expect(capture).toHaveBeenCalledOnce();
	expect(submit).toHaveBeenCalledOnce();
});

it("keeps an opt-in loading submit focused and blocks activation, including implicit submission", async () => {
	const user = userEvent.setup();
	const click = vi.fn();
	const submit = vi.fn((event: React.FormEvent<HTMLFormElement>) => event.preventDefault());
	const form = (loading: boolean, disabled = false) => <form onSubmit={submit}><Button type="submit" loading={loading} disabled={disabled} focusableWhenDisabled onClick={click}>Send</Button><input aria-label="Message" /></form>;
	const { getByRole, rerender } = render(form(false));
	const button = getByRole("button", { name: "Send" });
	await user.tab();
	rerender(form(true));
	expect(button).toHaveFocus();
	expect(button).toBeEnabled();
	expect(button).toHaveAttribute("aria-disabled", "true");
	expect(button).toHaveAttribute("aria-busy", "true");
	await user.keyboard("{Enter}[Space]");
	fireEvent.click(button);
	await user.tab();
	await user.keyboard("{Enter}");
	expect(click).not.toHaveBeenCalled();
	expect(submit).not.toHaveBeenCalled();
	rerender(form(false, true));
	button.focus();
	await user.keyboard("{Enter}");
	expect(submit).not.toHaveBeenCalled();
	rerender(form(false));
	expect(button).toHaveFocus();
	await user.keyboard("{Enter}");
	expect(click).toHaveBeenCalledOnce();
	expect(submit).toHaveBeenCalledOnce();
});

describe("Button loading delay", () => {
	beforeEach(() => {
		vi.useFakeTimers();
		setLoadingDelayForTest(LOADING_DELAY_MS);
	});
	afterEach(() => vi.useRealTimers());

	const save = (loading: boolean) => <Button loading={loading}>{loading ? "Saving…" : "Save"}</Button>;

	it("blocks clicks at once and holds the resting label until the delay passes", () => {
		const { container, rerender } = render(save(false));
		const button = container.querySelector("button")!;
		rerender(save(true));
		expect(button).toBeDisabled();
		expect(button).toHaveAttribute("aria-busy", "true");
		expect(button).toHaveTextContent(/^Save$/);
		act(() => vi.advanceTimersByTime(LOADING_DELAY_MS));
		expect(button).toHaveTextContent(/^Saving$/);
		expect(button.querySelector(".session-spinner")).toBeInTheDocument();
		rerender(save(false));
		expect(button).toHaveTextContent(/^Save$/);
		expect(button).toBeEnabled();
	});

	it("never shows the spinner for an action that finishes first", () => {
		const { container, rerender } = render(save(false));
		rerender(save(true));
		act(() => vi.advanceTimersByTime(LOADING_DELAY_MS - 1));
		rerender(save(false));
		act(() => vi.advanceTimersByTime(LOADING_DELAY_MS));
		expect(container.querySelector(".session-spinner")).not.toBeInTheDocument();
		expect(container.querySelector("button")).toHaveTextContent(/^Save$/);
	});
});
