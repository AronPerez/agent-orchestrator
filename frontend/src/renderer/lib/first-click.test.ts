import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { dropRestOfDoubleClick } from "./first-click";

const at = { button: 0, clientX: 100, clientY: 100, get timeStamp() { return Date.now(); } };
let heard: string[];
let target: HTMLButtonElement;

beforeEach(() => {
	vi.useFakeTimers();
	heard = [];
	target = document.body.appendChild(document.createElement("button"));
	for (const type of ["pointerdown", "mousedown", "pointerup", "mouseup", "click", "dblclick"]) document.addEventListener(type, hear);
});
afterEach(() => {
	for (const type of ["pointerdown", "mousedown", "pointerup", "mouseup", "click", "dblclick"]) document.removeEventListener(type, hear);
	vi.advanceTimersByTime(10_000);
	target.remove();
	vi.useRealTimers();
	vi.restoreAllMocks();
});

function hear(event: Event) {
	heard.push(event.type);
}

function send(type: string, init: MouseEventInit): MouseEvent {
	const event = new MouseEvent(type, { bubbles: true, cancelable: true, ...at, ...init });
	target.dispatchEvent(event);
	return event;
}

/** One whole press, as a browser sends it: pointer events carry no count. */
function press(count: number, init: MouseEventInit = {}) {
	send("pointerdown", { ...init, detail: 0 });
	const down = send("mousedown", { ...init, detail: count });
	send("pointerup", { ...init, detail: 0 });
	send("mouseup", { ...init, detail: count });
	send("click", { ...init, detail: count });
	if (count === 2) send("dblclick", { ...init, detail: count });
	return down;
}

const wholePress = ["pointerdown", "mousedown", "pointerup", "mouseup", "click"];
/** A row that its click took away. */
const gone = document.createElement("div");

it("drops the second press of a double-click and leaves the caret where it is", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	vi.advanceTimersByTime(180);
	const down = press(2);
	expect(heard).toEqual([]);
	expect(down.defaultPrevented).toBe(true);
	press(3);
	expect(heard).toEqual([]);
});

it("uses the time of the second press even when dispatch is delayed", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	vi.advanceTimersByTime(180);
	const down = new MouseEvent("pointerdown", { ...at, bubbles: true });
	vi.advanceTimersByTime(450);
	target.dispatchEvent(down);
	send("mousedown", { detail: 2 });
	send("pointerup", {});
	send("mouseup", { detail: 2 });
	expect(heard).toEqual([]);
});

it("drops the click of a slower double-click, as a system may be set to", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	vi.advanceTimersByTime(900);
	press(2);
	// Nothing tells its press-down from a new one, and what that starts, such as a drag, has to hear its end.
	expect(heard).toEqual(["pointerdown", "pointerup"]);
});

it("lets a later press in the same place through, and the double-click it starts", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	vi.advanceTimersByTime(600);
	press(1);
	expect(heard).toEqual(wholePress);
	press(2);
	expect(heard).toEqual([...wholePress, ...wholePress, "dblclick"]);
});

it("lets a press through at once after the pointer moved away", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	send("pointermove", { clientX: 160 });
	press(1, { clientX: 160 });
	expect(heard).toEqual(wholePress);
});

it("lets a tap on another spot through at once, which no movement announces", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	press(1, { clientY: 160 });
	expect(heard).toEqual(wholePress);
});

it("still drops the second press when the hand trembles or drags it", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	send("pointermove", { clientX: 103 });
	send("pointerdown", { detail: 0 });
	send("mousedown", { detail: 2 });
	vi.advanceTimersByTime(1150);
	send("pointermove", { clientX: 160, buttons: 1 });
	send("pointerup", { clientX: 160 });
	send("mouseup", { clientX: 160, detail: 2 });
	send("click", { clientX: 160, detail: 2 });
	expect(heard).toEqual([]);
});

it("lets the press through while what was pressed stays open", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, target);
	press(2);
	expect(heard).toEqual([...wholePress, "dblclick"]);
});

it("lets the other mouse button and a click made by a key through", () => {
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	press(2);
	send("click", { detail: 0 });
	expect(heard).toEqual(["click"]);
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	press(1, { button: 2 });
	expect(heard).toEqual(["click", ...wholePress]);
});

it("does nothing after a click made by a key", () => {
	dropRestOfDoubleClick({ ...at, detail: 0 }, gone);
	press(1);
	expect(heard).toEqual(wholePress);
});

/** The rule's own listeners that still run. */
function watching() {
	return vi.mocked(window.addEventListener).mock.calls.filter(([, , options]) => typeof options === "object" && options.signal && !options.signal.aborted).length;
}

it.each([
	["no other press", () => {}],
	["the window losing focus", () => window.dispatchEvent(new Event("blur"))],
	["the window losing focus in the middle of the dropped press", () => {
		send("pointerdown", { detail: 0 });
		send("mousedown", { detail: 2 });
		window.dispatchEvent(new Event("blur"));
	}],
	["a cancelled second press", () => {
		send("pointerdown", {});
		send("mousedown", { detail: 2 });
		send("pointercancel", {});
	}],
	["a dropped press", () => press(2)],
])("leaves no listener and no frame block behind after %s", (_, happen) => {
	vi.spyOn(window, "addEventListener");
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	expect(watching()).toBeGreaterThan(0);
	happen();
	vi.advanceTimersByTime(1000);
	expect(watching()).toBe(0);
	expect(document.documentElement.hasAttribute("data-double-click-rest")).toBe(false);
	heard = [];
	press(1);
	expect(press(2).defaultPrevented).toBe(false);
	expect(heard).toEqual([...wholePress, ...wholePress, "dblclick"]);
});

it("keeps one rule at a time when a second row is picked right away", () => {
	vi.spyOn(window, "addEventListener");
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	const one = watching();
	vi.advanceTimersByTime(300);
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	expect(watching()).toBe(one);
	vi.advanceTimersByTime(300);
	expect(document.documentElement.hasAttribute("data-double-click-rest")).toBe(true);
	vi.advanceTimersByTime(700);
	expect(watching()).toBe(0);
});

it("turns framed pages off only while a second press can come", () => {
	const frames = () => document.documentElement.hasAttribute("data-double-click-rest");
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	expect(frames()).toBe(true);
	vi.advanceTimersByTime(500);
	expect(frames()).toBe(false);
	dropRestOfDoubleClick({ ...at, detail: 1 }, gone);
	send("pointermove", { clientX: 160 });
	expect(frames()).toBe(false);
});
