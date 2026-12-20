import { createHash } from "node:crypto";
import { act, render } from "@testing-library/react";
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

it("adds caption actions and reference links without changing the existing recipes", () => {
	for (const size of ["xs", "none"] as const) {
		const suffix = size === "xs" ? "h-auto px-0 text-caption" : "h-auto text-caption";
		expect(buttonVariants({ variant: "quiet-caption", size })).toBe(`${buttonVariants({ variant: "quiet", size })} ${suffix}`);
	}
	expect(buttonVariants({ variant: "link-reference", size: "none" })).toBe(buttonVariants({ variant: "link", size: "none" }).replace("hover:text-foreground", "hover:text-foreground text-sm text-foreground"));
	const { getByRole } = render(<Button variant="link-reference" size="sm">Reference</Button>);
	expect(getByRole("button")).toHaveClass("text-sm", "text-foreground", "underline");
	expect(getByRole("button")).not.toHaveClass("h-control-md");
});

it("preserves the existing button recipes across sizes and shapes", () => {
	const variants = ["primary", "accent", "secondary", "outline", "ghost", "quiet", "media", "destructive", "destructive-ghost", "link", "link-quiet"] as const;
	const sizes = ["xs", "sm", "default", "icon-xs", "icon-sm", "icon", "none"] as const;
	const shapes = ["default", "pill"] as const;
	const recipes = variants.flatMap(variant => sizes.flatMap(size => shapes.map(shape => buttonVariants({ variant, size, shape }))));
	expect(createHash("sha256").update(JSON.stringify(recipes)).digest("hex")).toBe("efd18661449c74fb408eb46d783af7667084f1344249371ed3777d8f7a68cf2a");
});
