import type { MouseEvent as ReactMouseEvent } from "react";

export function onFirstClick(act?: () => void) {
	return (event: ReactMouseEvent) => {
		if (event.detail > 1) event.preventDefault();
		else act?.();
	};
}

/** How soon the second press of a double-click comes, unless the system is set slower. */
const DOUBLE_CLICK_MS = 500;
/** The slowest double-click watched for; Windows allows 900 ms. */
const SLOW_DOUBLE_CLICK_MS = 1000;
const DOUBLE_CLICK_SLOP_PX = 8;
const PRESS_EVENTS = ["pointerdown", "mousedown", "pointerup", "mouseup", "click", "dblclick"] as const;
let stopWatching: (() => void) | undefined;

/**
 * For a click that takes away what it pressed, such as a Search row: the rest
 * of a double-click would press whatever comes up under the pointer. Drops that
 * press once `pressed` is gone; while it stays, as a switch does, a second press
 * is meant for it. A press elsewhere, or a later one, is a new click and goes
 * through.
 */
export function dropRestOfDoubleClick(first: Pick<MouseEvent, "button" | "clientX" | "clientY" | "detail" | "timeStamp">, pressed: Element): void {
	// Detail 0 is a click made by a key or by code, with no pointer behind it.
	if (first.button !== 0 || first.detail === 0) return;
	stopWatching?.();
	const root = document.documentElement;
	const listening = new AbortController();
	const capture = { capture: true, signal: listening.signal };
	const dropping = { pointer: false, mouse: false };

	const isAway = (event: MouseEvent) => Math.hypot(event.clientX - first.clientX, event.clientY - first.clientY) > DOUBLE_CLICK_SLOP_PX;
	const freeFrames = () => delete root.dataset.doubleClickRest;
	const stop = () => {
		listening.abort();
		window.clearTimeout(framesTimer);
		window.clearTimeout(endTimer);
		freeFrames();
		stopWatching = undefined;
	};
	stopWatching = stop;
	// A press inside a framed page never reaches this window, so frames leave it to the page around them.
	root.dataset.doubleClickRest = "";
	const framesTimer = window.setTimeout(freeFrames, DOUBLE_CLICK_MS);
	let endTimer = window.setTimeout(stop, SLOW_DOUBLE_CLICK_MS);

	const isRest = (event: MouseEvent) => event.button === 0 && !pressed.isConnected && !isAway(event)
		&& (event.detail > 1 || event.timeStamp - first.timeStamp < DOUBLE_CLICK_MS);
	const onPress = (event: MouseEvent) => {
		// Pointer events carry no click count, so a slow second press gets through
		// as one. Then its release must too, or a drag it began would never end.
		const kind = event.type.startsWith("pointer") ? "pointer" : "mouse";
		if (event.type === "pointerdown" || event.type === "mousedown") {
			dropping[kind] = isRest(event);
			if (dropping[kind]) window.clearTimeout(endTimer);
			else if (kind === "mouse") return stop();
		}
		if (!dropping[kind] || (event.type === "click" && event.detail === 0)) return;
		if (event.type === "pointerup" || event.type === "mouseup") {
			window.clearTimeout(endTimer);
			endTimer = window.setTimeout(stop, SLOW_DOUBLE_CLICK_MS);
		}
		event.stopImmediatePropagation();
		// Leaves the caret where the new page put it. A prevented pointerdown would hold back the mouse events after it.
		if (event.type !== "pointerdown") event.preventDefault();
	};
	for (const type of PRESS_EVENTS) window.addEventListener(type, onPress, capture);
	window.addEventListener("blur", stop, { signal: listening.signal });
	window.addEventListener("pointercancel", stop, capture);
	window.addEventListener("pointermove", (event) => {
		// A drag of the dropped press is still that press.
		if (event.buttons === 0 && isAway(event)) stop();
	}, capture);
}
