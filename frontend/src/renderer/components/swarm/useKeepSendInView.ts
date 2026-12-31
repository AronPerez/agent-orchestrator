import { useLayoutEffect, type RefObject } from "react";

const LEAST_HEIGHT = 80;

/** The highest and lowest the message box can reach and still be seen: the window's edges, or those of a box around it. */
function seen(box: Element) {
	let top = 0;
	let bottom = window.innerHeight;
	for (let up = box.parentElement; up; up = up.parentElement) {
		if (getComputedStyle(up).overflowY === "visible") continue;
		const edges = up.getBoundingClientRect();
		top = Math.max(top, edges.top);
		bottom = Math.min(bottom, edges.bottom);
	}
	return { top, bottom };
}

type WorkerTask = HTMLTextAreaElement & {
	createValueRange?(start: number, end: number): { getBoundingClientRect(): DOMRect; disconnect?(): void };
};

function caretBounds(field: WorkerTask) {
	const caret = field.selectionDirection === "backward" ? field.selectionStart : field.selectionEnd;
	const range = field.createValueRange?.(caret, caret);
	const rect = range?.getBoundingClientRect();
	range?.disconnect?.();
	if (rect?.height) return rect;

	const mirror = document.createElement("div");
	const style = getComputedStyle(field);
	mirror.className = "fixed invisible whitespace-pre-wrap wrap-break-word";
	mirror.style.font = style.font;
	mirror.style.width = style.width;
	const text = document.createTextNode(field.value + "\u200b");
	mirror.append(text);
	field.after(mirror);
	const point = document.createRange();
	point.setStart(text, caret);
	const { top, bottom } = point.getBoundingClientRect();
	const offset = field.getBoundingClientRect().top - mirror.getBoundingClientRect().top;
	mirror.remove();
	return { top: top + offset, bottom: bottom + offset };
}

function revealWorkerFocus(list: HTMLElement) {
	const field = document.activeElement;
	if (!(field instanceof HTMLElement) || !list.contains(field)) return;
	const bounds = list.getBoundingClientRect();
	const control = field.getBoundingClientRect();
	const { top, bottom } = field instanceof HTMLTextAreaElement && control.height > bounds.height ? caretBounds(field) : control;
	if (top < bounds.top) list.scrollTop += top - bounds.top;
	else if (bottom > bounds.bottom) list.scrollTop += bottom - bounds.bottom;
}

/** Leaves the list whole while the message box fits. Otherwise gives it the most height that does. */
function fit(list: HTMLElement) {
	const box = list.closest("form");
	if (!box) return;
	// Read now: growing back to full height moves the list to its top.
	const scrolled = list.scrollTop;
	list.style.maxHeight = "";
	list.style.overflowY = "";
	const { top, bottom } = seen(box);
	// Everything over the box, which a long list in a chat pushes off the top:
	// queued messages, an unsent one, the agent's bands and the notices.
	const over = box.previousElementSibling;
	const cutOff = () => box.getBoundingClientRect().bottom > bottom || (!!over && over.getBoundingClientRect().top < top);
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
 * The buttons under a list in the message box, Send among them, stay in view,
 * and so does what is drawn over it: a list too long for the room left scrolls on its own.
 */
export function useKeepSendInView(list: RefObject<HTMLElement | null>) {
	// Before paint, after every change to the rows.
	useLayoutEffect(() => {
		if (list.current) fit(list.current);
	});
	// The window, the goal and what is over the box move it with no change to the rows.
	useLayoutEffect(() => {
		const node = list.current;
		if (!node) return;
		const resize = new ResizeObserver(() => revealWorkerFocus(node));
		resize.observe(node);
		let frame = 0;
		const watch = new ResizeObserver(() => {
			cancelAnimationFrame(frame);
			// Not inside the callback: fitting resizes what is watched.
			frame = requestAnimationFrame(() => fit(node));
		});
		const box = node.closest("form");
		// What holds them: a new one can leave every box around the form the same size.
		if (box?.previousElementSibling) watch.observe(box.previousElementSibling);
		for (let up: Element | null = box; up; up = up.parentElement) watch.observe(up);
		return () => {
			resize.disconnect();
			watch.disconnect();
			cancelAnimationFrame(frame);
		};
	}, [list]);
}
