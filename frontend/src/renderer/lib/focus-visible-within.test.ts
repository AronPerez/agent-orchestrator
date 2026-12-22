import { afterEach, describe, expect, it, vi } from "vitest";
import { FOCUS_BY_POINTER, FOCUS_VISIBLE_WITHIN, installFocusVisibleWithin, resetFocusVisibleWithinForTests, syncFocusVisibleWithin } from "./focus-visible-within";

const press = () => document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
const key = () => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Shift", bubbles: true }));

function build() {
	document.body.innerHTML = `<div id="row"><div id="actions"><button id="action">x</button></div></div><button id="other">y</button>`;
	return {
		row: document.getElementById("row")!,
		actions: document.getElementById("actions")!,
		action: document.getElementById("action") as HTMLButtonElement,
		other: document.getElementById("other") as HTMLButtonElement,
	};
}

/** jsdom has no notion of keyboard vs mouse focus, so decide :focus-visible here. */
function focusVisible(visible: boolean) {
	const matches = Element.prototype.matches;
	return vi.spyOn(Element.prototype, "matches").mockImplementation(function (this: Element, selector: string) {
		if (selector === ":focus-visible") return visible && this === document.activeElement;
		return matches.call(this, selector);
	});
}

afterEach(() => {
	resetFocusVisibleWithinForTests();
	vi.restoreAllMocks();
	document.body.innerHTML = "";
});

describe("focus-visible-within", () => {
	it("marks every ancestor of the keyboard-focused element below <body>", () => {
		const { row, actions, action } = build();
		focusVisible(true);
		action.focus();
		syncFocusVisibleWithin();
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(true);
		expect(actions.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(true);
		expect(action.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
		expect(document.body.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
	});

	it("marks nothing for mouse focus", () => {
		const { row, action } = build();
		focusVisible(false);
		action.focus();
		syncFocusVisibleWithin();
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
	});

	it("moves the marks when focus moves and clears them when it leaves", () => {
		const { row, action, other } = build();
		focusVisible(true);
		action.focus();
		syncFocusVisibleWithin();
		other.focus();
		syncFocusVisibleWithin();
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
		other.blur();
		syncFocusVisibleWithin();
		expect(document.querySelectorAll(`[${FOCUS_VISIBLE_WITHIN}]`)).toHaveLength(0);
	});

	it("counts focus handed back after a press as the pointer's until the next key", () => {
		const { row, action, other } = build();
		focusVisible(true);
		installFocusVisibleWithin();
		press();
		action.focus();
		expect(action.hasAttribute(FOCUS_BY_POINTER)).toBe(true);
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);

		other.focus();
		expect(action.hasAttribute(FOCUS_BY_POINTER)).toBe(false);
		expect(other.hasAttribute(FOCUS_BY_POINTER)).toBe(true);

		action.focus();
		key();
		expect(action.hasAttribute(FOCUS_BY_POINTER)).toBe(false);
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(true);
	});

	it("sees the key press when a shortcut stops it before the document", () => {
		const { action } = build();
		focusVisible(true);
		installFocusVisibleWithin();
		const stop = (event: Event) => event.stopPropagation();
		window.addEventListener("keydown", stop, true);
		try {
			press();
			action.focus();
			expect(action.hasAttribute(FOCUS_BY_POINTER)).toBe(true);
			key();
			expect(action.hasAttribute(FOCUS_BY_POINTER)).toBe(false);
		} finally {
			window.removeEventListener("keydown", stop, true);
		}
	});

	it("keeps a pressed text field's ancestors marked", () => {
		document.body.innerHTML = `<div id="row"><input id="field" /><textarea id="area"></textarea><input id="check" type="checkbox" /></div>`;
		focusVisible(true);
		installFocusVisibleWithin();
		const row = document.getElementById("row")!;
		for (const id of ["field", "area"]) {
			press();
			document.getElementById(id)!.focus();
			expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(true);
			expect(document.querySelectorAll(`[${FOCUS_BY_POINTER}]`)).toHaveLength(0);
		}
		press();
		document.getElementById("check")!.focus();
		expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
		expect(document.getElementById("check")!.hasAttribute(FOCUS_BY_POINTER)).toBe(true);
	});

	it("lets go of the old ancestors when the focused element is removed", () => {
		vi.useFakeTimers();
		try {
			const { row, actions, action } = build();
			focusVisible(true);
			action.focus();
			syncFocusVisibleWithin();
			actions.remove();
			vi.advanceTimersByTime(250);
			expect(row.hasAttribute(FOCUS_VISIBLE_WITHIN)).toBe(false);
		} finally {
			vi.useRealTimers();
		}
	});
});
