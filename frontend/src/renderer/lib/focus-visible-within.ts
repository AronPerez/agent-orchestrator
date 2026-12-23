/**
 * Puts `data-focus-visible-within` on every ancestor of the element that has
 * keyboard focus (`:focus-visible`), up to but not including <body>.
 *
 * CSS then writes "a control inside X has keyboard focus" as
 * `X[data-focus-visible-within] …` instead of `X:has(:focus-visible) …`. The
 * two match the same elements: only the focused element can match
 * `:focus-visible`, so X has a focus-visible descendant exactly when it is an
 * ancestor of that element. The `:has()` form made Chromium re-check every
 * sidebar row and group on each DOM change anywhere in the app, about half the
 * style recalc of every streamed chat line. This runs only when focus moves.
 *
 * One case differs. Once Tab was pressed, Chromium can count focus that code
 * hands back after a click (a menu or the palette closing) as keyboard focus.
 * Until the next key press such an element gets `data-focus-by-pointer` and its
 * ancestors no mark, so focus-ring.css draws no ring. Text fields are left out:
 * a click in one always counts as keyboard focus.
 */

export const FOCUS_VISIBLE_WITHIN = "data-focus-visible-within";
export const FOCUS_BY_POINTER = "data-focus-by-pointer";

/** The same fields as "Text fields" in focus-ring.css. */
const TEXT_FIELD = 'input:not([type="checkbox"], [type="radio"], [type="range"], [type="color"], [type="file"], [type="button"], [type="submit"], [type="reset"]), textarea, [contenteditable]:not([contenteditable="false"])';

/** The person's last input was a press, not a key. */
let pointerLast = false;
let focusedByPointer: Element | null = null;
let focused: Element | null = null;
let marked: Element[] = [];
let watch: ReturnType<typeof setTimeout> | undefined;
let observer: MutationObserver | undefined;

function keyboardFocused(doc: Document): Element | null {
	const active = doc.activeElement;
	if (!active || !active.isConnected || active === doc.body || active === doc.documentElement) return null;
	try {
		return active.matches(":focus-visible") ? active : null;
	} catch {
		return null;
	}
}

function clear(): void {
	for (const element of marked) element.removeAttribute(FOCUS_VISIBLE_WITHIN);
	marked = [];
	focused = null;
	if (watch !== undefined) {
		clearTimeout(watch);
		watch = undefined;
	}
	if (observer !== undefined) {
		observer.disconnect();
		observer = undefined;
	}
}

function markFocusedByPointer(element: Element | null): void {
	if (element === focusedByPointer) return;
	focusedByPointer?.removeAttribute(FOCUS_BY_POINTER);
	element?.setAttribute(FOCUS_BY_POINTER, "");
	focusedByPointer = element;
}

/** Brings the attributes in line with where keyboard focus is now. */
export function syncFocusVisibleWithin(doc: Document = document): void {
	const visible = keyboardFocused(doc);
	const byPointer = pointerLast && visible !== null && !visible.matches(TEXT_FIELD);
	markFocusedByPointer(byPointer ? visible : null);
	const next = byPointer ? null : visible;
	// Same element under the same parent: nothing to change.
	if (next && next === focused && next.parentElement === marked[0]) return;
	clear();
	if (!next) return;
	focused = next;
	const body = doc.body;
	for (let element = next.parentElement; element && element !== body && element !== doc.documentElement; element = element.parentElement) {
		element.setAttribute(FOCUS_VISIBLE_WITHIN, "");
		marked.push(element);
	}
	if (typeof MutationObserver !== "undefined") {
		observer = new MutationObserver(() => {
			if (!focused || !focused.isConnected || focused.parentElement !== marked[0]) syncFocusVisibleWithin(doc);
		});
		for (const element of marked) observer.observe(element, { childList: true });
		const rootParent = marked[marked.length - 1]?.parentElement ?? next.parentElement;
		if (rootParent) observer.observe(rootParent, { childList: true });
	}
	watch = setTimeout(() => {
		watch = undefined;
		syncFocusVisibleWithin(doc);
	}, 200);
}

let installed = false;

export function installFocusVisibleWithin(doc: Document = document): void {
	if (installed) return;
	installed = true;
	const sync = () => syncFocusVisibleWithin(doc);
	const syncAsync = () => queueMicrotask(sync);
	doc.addEventListener("focusin", sync, true);
	// Focus leaving to nothing fires only focusout, and activeElement settles after it.
	doc.addEventListener("focusout", syncAsync, true);
	// On the window: a shortcut can stop a key before it reaches the document.
	const input = doc.defaultView ?? doc;
	const keyUsed = () => {
		pointerLast = false;
		sync();
	};
	// A key press can turn a mouse-focused control focus-visible without moving focus.
	input.addEventListener("keydown", keyUsed, true);
	// Tab out of an embedded page: its keydown stays in the frame, only the keyup arrives here.
	input.addEventListener("keyup", (event) => {
		if ((event as KeyboardEvent).key === "Tab") keyUsed();
	}, true);
	input.addEventListener("pointerdown", () => {
		pointerLast = true;
		syncAsync();
	}, true);
	doc.addEventListener("visibilitychange", sync);
	doc.defaultView?.addEventListener("blur", sync);
	sync();
}

/** Test-only: forget the installed listeners' state. */
export function resetFocusVisibleWithinForTests(): void {
	clear();
	markFocusedByPointer(null);
	pointerLast = false;
	installed = false;
}
