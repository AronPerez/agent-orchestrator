import { afterEach, describe, expect, it, vi } from "vitest";
import { beginModalHandoff as begin } from "./modal-handoff";

const standIn = () => document.querySelector("[data-slot='modal-handoff-backdrop']");
const flushObservers = () => new Promise((resolve) => setTimeout(resolve, 0));

function addOverlay(state?: "open" | "closed"): HTMLElement {
	const overlay = document.createElement("div");
	overlay.className = "dialog-overlay";
	if (state) overlay.dataset.state = state;
	document.body.appendChild(overlay);
	return overlay;
}

// End every handoff a test starts, so none of its timers outlives the test
// (one that fires after jsdom is torn down fails the run with "document is
// not defined").
const running: Array<() => void> = [];
const beginModalHandoff = () => {
	const end = begin();
	running.push(end);
	return end;
};

afterEach(() => {
	for (const end of running.splice(0)) end();
	vi.useRealTimers();
	document.body.innerHTML = "";
	delete document.documentElement.dataset.modalHandoff;
});

describe("beginModalHandoff", () => {
	it("holds a stand-in backdrop until the next modal's backdrop arrives, then marks that one", async () => {
		const palette = addOverlay();
		beginModalHandoff();
		expect(standIn()).not.toBeNull();
		expect(document.documentElement.dataset.modalHandoff).toBe("true");

		palette.remove();
		await flushObservers();
		expect(standIn()).not.toBeNull();

		const next = addOverlay("open");
		await flushObservers();
		expect(standIn()).toBeNull();
		expect(next.hasAttribute("data-modal-handoff")).toBe(true);
		await new Promise((resolve) => setTimeout(resolve, 60));
		expect(document.documentElement.dataset.modalHandoff).toBeUndefined();
	});

	it("takes a closing backdrop that reopens as the arriving one", async () => {
		const closing = addOverlay("closed");
		beginModalHandoff();
		closing.dataset.state = "open";
		await flushObservers();
		expect(standIn()).toBeNull();
		expect(closing.hasAttribute("data-modal-handoff")).toBe(true);
	});

	it("ignores backdrops already open when it starts", async () => {
		const open = addOverlay("open");
		beginModalHandoff();
		open.dataset.state = "open";
		await flushObservers();
		expect(standIn()).not.toBeNull();
		expect(open.hasAttribute("data-modal-handoff")).toBe(false);
	});

	it("lets go after a short timeout when no modal opens", () => {
		vi.useFakeTimers();
		beginModalHandoff();
		vi.advanceTimersByTime(249);
		expect(standIn()).not.toBeNull();
		vi.advanceTimersByTime(1);
		expect(standIn()).toBeNull();
		vi.advanceTimersByTime(50);
		expect(document.documentElement.dataset.modalHandoff).toBeUndefined();
	});

	it("ends a waiting handoff at once and leaves no timer behind", () => {
		vi.useFakeTimers();
		const end = beginModalHandoff();
		end();
		expect(standIn()).toBeNull();
		expect(document.documentElement.dataset.modalHandoff).toBeUndefined();
		expect(vi.getTimerCount()).toBe(0);
	});

	it("cancels the fade-flag timer of a handoff that already finished", () => {
		vi.useFakeTimers();
		const end = beginModalHandoff();
		vi.advanceTimersByTime(250);
		expect(standIn()).toBeNull();
		expect(vi.getTimerCount()).toBe(1);
		end();
		expect(document.documentElement.dataset.modalHandoff).toBeUndefined();
		expect(vi.getTimerCount()).toBe(0);
	});
});
