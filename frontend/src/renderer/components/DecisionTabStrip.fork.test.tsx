import { useState } from "react";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("../hooks/useDecisionInbox", () => ({ useDecisionDetail: () => ({ data: undefined }) }));

import { DecisionTabStrip } from "./DecisionTabStrip";

afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
});

function Tabs({ onSelect = vi.fn(), onClose = vi.fn() } = {}) {
	const [ids, setIds] = useState(["alpha", "beta"]);
	const [activeId, setActiveId] = useState<string | undefined>("alpha");
	return <DecisionTabStrip ids={ids} activeId={activeId} needsYou={{ count: 1, active: false }} onSelectNeedsYou={vi.fn()} list={{ active: activeId === undefined, onSelect: vi.fn() }} fallback={(id) => ({ title: id, state: "needs_you" })} onSelect={(id) => {
		setActiveId(id);
		onSelect(id);
	}} onClose={(id) => {
		setIds((current) => current.filter((item) => item !== id));
		setActiveId(undefined);
		onClose(id);
	}} />;
}

function expectCloseOwnership(strip: HTMLElement, owner: HTMLElement, closes: HTMLElement[]) {
	expect(strip.contains(owner)).toBe(false);
	expect(owner.parentElement).toBe(strip.parentElement);
	expect(owner).toBeVisible();
	expect(owner).not.toHaveAttribute("tabindex");
	expect(owner).toHaveClass("sr-only");
	expect(owner.closest("[hidden], [inert], [aria-hidden='true']")).toBeNull();
	expect(owner.getAttribute("aria-owns")?.split(" ").map((id) => document.getElementById(id))).toEqual(closes);
	for (const close of closes) {
		expect(close.id).toMatch(/^\S+$/);
		expect(close.closest("[role='tab'], [hidden], [inert], [aria-hidden='true']")).toBeNull();
		expect([...document.querySelectorAll("[aria-owns]")].filter((element) => element.getAttribute("aria-owns")?.split(" ").includes(close.id))).toEqual([owner]);
	}
}

describe("DecisionTabStrip accessibility", () => {
	it("keeps actual tab descendants and links close IDs to an exposed sibling group", () => {
		render(<Tabs />);
		const strip = screen.getByRole("tablist", { name: "Decision tabs" });
		expect(within(strip).getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["Needs you 1", "List", "alpha", "beta"]);
		expect(strip).not.toHaveAttribute("aria-owns");
		const owner = screen.getByRole("group");
		const closes = [screen.getByRole("button", { name: "Close alpha" }), screen.getByRole("button", { name: "Close beta" })];
		expectCloseOwnership(strip, owner, closes);
		expect(new Set(closes.map((button) => button.id)).size).toBe(2);
		expect(closes[0]).toHaveAttribute("tabindex", "0");
		expect(closes[1]).toHaveAttribute("tabindex", "-1");
		expect(within(strip).getAllByRole("tab", { selected: true })).toHaveLength(1);
	});

	it("keeps close IDs stable and unique across strips after reordering", () => {
		const strip = (ids: string[]) => <DecisionTabStrip ids={ids} activeId="alpha space" needsYou={{ count: 0, active: false }} onSelectNeedsYou={vi.fn()} list={{ active: false, onSelect: vi.fn() }} onSelect={vi.fn()} onClose={vi.fn()} fallback={(id) => ({ title: id, state: "needs_you" })} />;
		const { rerender } = render(<>{strip(["alpha space", "beta"])}{strip(["alpha space", "beta"])}</>);
		const before = screen.getAllByRole("button").map((button) => button.id);
		expect(new Set(before).size).toBe(4);
		rerender(<>{strip(["beta", "alpha space"])}{strip(["alpha space", "beta"])}</>);
		const strips = screen.getAllByRole("tablist");
		const groups = screen.getAllByRole("group");
		const buttons = screen.getAllByRole("button");
		expect(buttons.map((button) => button.id)).toEqual([before[1], before[0], before[2], before[3]]);
		expectCloseOwnership(strips[0], groups[0], buttons.slice(0, 2));
		expectCloseOwnership(strips[1], groups[1], buttons.slice(2));
	});

	it("keeps manual arrow navigation, Enter selection and labelled close keyboard focus", async () => {
		const user = userEvent.setup();
		const onSelect = vi.fn();
		const onClose = vi.fn();
		render(<Tabs onSelect={onSelect} onClose={onClose} />);
		const list = screen.getByRole("tab", { name: "List" });
		const alpha = screen.getByRole("tab", { name: "alpha" });
		const beta = screen.getByRole("tab", { name: "beta" });
		alpha.focus();
		await user.keyboard("{ArrowLeft}{Home}");
		expect(screen.getByRole("tab", { name: "Needs you 1" })).toHaveFocus();
		await user.keyboard("{End}");
		expect(beta).toHaveFocus();
		expect(onSelect).not.toHaveBeenCalled();
		await user.keyboard("{ArrowLeft}{ArrowRight}");
		expect(beta).toHaveFocus();
		await user.keyboard("{Enter}");
		expect(beta).toHaveAttribute("aria-selected", "true");
		expect(screen.getByRole("button", { name: "Close alpha" })).toHaveAttribute("tabindex", "-1");
		expect(screen.getAllByRole("tab", { selected: true })).toHaveLength(1);
		await user.tab();
		const closeBeta = screen.getByRole("button", { name: "Close beta" });
		expect(closeBeta).toHaveFocus();
		await user.keyboard("{Enter}");
		expect(onClose).toHaveBeenLastCalledWith("beta");
		expect(alpha).toHaveFocus();
		expect(document.getElementById(closeBeta.id)).toBeNull();
		const strip = screen.getByRole("tablist");
		const owner = screen.getByRole("group");
		expectCloseOwnership(strip, owner, [screen.getByRole("button", { name: "Close alpha" })]);
		await user.keyboard("{Delete}");
		expect(onClose).toHaveBeenLastCalledWith("alpha");
		expect(list).toHaveFocus();
		expect(screen.getAllByRole("tab")).toHaveLength(2);
		expect(screen.getAllByRole("tab", { selected: true })).toHaveLength(1);
		expect(owner).not.toBeInTheDocument();
		expect(screen.queryByRole("group")).not.toBeInTheDocument();
		expect(document.querySelector("[aria-owns]")).toBeNull();
	});

	it("keeps Backspace removal, the pointer close target and the active tab scroll request", async () => {
		const scroll = vi.fn();
		const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");
		Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: scroll });
		try {
			const user = userEvent.setup();
			const onSelect = vi.fn();
			render(<Tabs onSelect={onSelect} />);
			expect(scroll).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" });
			const alpha = screen.getByRole("tab", { name: "alpha" });
			expect(alpha).toHaveAttribute("data-active", "true");
			await user.click(screen.getByRole("button", { name: "Close beta" }));
			expect(screen.queryByRole("tab", { name: "beta" })).not.toBeInTheDocument();
			expect(onSelect).not.toHaveBeenCalled();
			alpha.focus();
			await user.keyboard("{Backspace}");
			expect(screen.getByRole("tab", { name: "List" })).toHaveFocus();
		} finally {
			cleanup();
			if (descriptor) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", descriptor);
			else Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
		}
	});
});
