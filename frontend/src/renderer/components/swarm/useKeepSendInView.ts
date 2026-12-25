import { useLayoutEffect, type RefObject } from "react";

/** The least the list is held to: about one full task. */
const LEAST_HEIGHT = 144;

/** The lowest the message box can reach and still be seen: the window's edge, or that of a box around it. */
function lowestSeen(box: Element) {
	let lowest = window.innerHeight;
	for (let up = box.parentElement; up; up = up.parentElement) {
		if (getComputedStyle(up).overflowY !== "visible") lowest = Math.min(lowest, up.getBoundingClientRect().bottom);
	}
	return lowest;
}

/** Leaves the list whole while the message box fits. Otherwise gives it the most height that does. */
function fit(list: HTMLElement) {
	const box = list.closest("form");
	if (!box) return;
	// Read now: growing back to full height moves the list to its top.
	const scrolled = list.scrollTop;
	list.style.maxHeight = "";
	list.style.overflowY = "";
	const lowest = lowestSeen(box);
	const cutOff = () => box.getBoundingClientRect().bottom > lowest;
	if (!cutOff()) return;
	list.style.overflowY = "auto";
	let fits = LEAST_HEIGHT;
	let tooTall = list.clientHeight;
	while (tooTall - fits > 1) {
		const height = Math.floor((fits + tooTall) / 2);
		list.style.maxHeight = `${height}px`;
		if (cutOff()) tooTall = height;
		else fits = height;
	}
	list.style.maxHeight = `${fits}px`;
	list.scrollTop = scrolled;
}

/**
 * The buttons under a list in the message box, Send among them, stay in view:
 * a list too long for the room left scrolls on its own.
 */
export function useKeepSendInView(list: RefObject<HTMLElement | null>) {
	// Before paint, after every change to the rows.
	useLayoutEffect(() => {
		if (list.current) fit(list.current);
	});
	// The window, the goal and the notices over the box move it with no change to the rows.
	useLayoutEffect(() => {
		const node = list.current;
		if (!node) return;
		let frame = 0;
		const watch = new ResizeObserver(() => {
			cancelAnimationFrame(frame);
			// Not inside the callback: fitting resizes what is watched.
			frame = requestAnimationFrame(() => fit(node));
		});
		for (let up: Element | null = node.closest("form"); up; up = up.parentElement) watch.observe(up);
		return () => {
			watch.disconnect();
			cancelAnimationFrame(frame);
		};
	}, [list]);
}
