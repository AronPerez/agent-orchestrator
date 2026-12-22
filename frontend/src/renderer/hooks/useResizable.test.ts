import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useResizable } from "./useResizable";

describe("useResizable", () => {
	beforeEach(() => {
		document.body.classList.remove("is-resizing-x");
		document.documentElement.style.removeProperty("--test-resizable-w");
		window.localStorage.clear();
	});

	it("captures the pointer and clears resize state when the drag ends", () => {
		const setPointerCapture = vi.fn();
		const releasePointerCapture = vi.fn();
		const { result } = renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 200,
				min: 100,
				max: 400,
				edge: "left",
			}),
		);

		act(() => {
			result.current.onPointerDown({
				preventDefault: vi.fn(),
				clientX: 100,
				pointerId: 7,
				currentTarget: {
					setPointerCapture,
					hasPointerCapture: () => true,
					releasePointerCapture,
				},
			} as unknown as React.PointerEvent<HTMLElement>);
		});

		expect(document.body.classList.contains("is-resizing-x")).toBe(true);
		expect(setPointerCapture).toHaveBeenCalledWith(7);

		act(() => {
			window.dispatchEvent(new PointerEvent("pointercancel", { bubbles: true, pointerId: 7 }));
		});

		expect(document.body.classList.contains("is-resizing-x")).toBe(false);
		expect(releasePointerCapture).toHaveBeenCalledWith(7);
	});

	function widthVar() {
		return document.documentElement.style.getPropertyValue("--test-resizable-w");
	}

	function press(result: { current: ReturnType<typeof useResizable> }, clientX: number) {
		act(() => {
			result.current.onPointerDown({
				preventDefault: vi.fn(),
				clientX,
				pointerId: 1,
				currentTarget: { setPointerCapture: vi.fn(), hasPointerCapture: () => false, releasePointerCapture: vi.fn() },
			} as unknown as React.PointerEvent<HTMLElement>);
		});
	}

	function pointer(type: "pointermove" | "pointerup", clientX: number) {
		act(() => {
			window.dispatchEvent(new PointerEvent(type, { bubbles: true, clientX, pointerId: 1 }));
		});
	}

	// The live cap follows the window; 300 is a narrow window (or a zoomed one).
	let cap = 300;
	const max = () => cap;
	const min = () => Math.min(300, cap);

	function resizeWindow(width: number) {
		cap = width;
		act(() => {
			window.dispatchEvent(new Event("resize"));
		});
	}

	beforeEach(() => {
		cap = 300;
	});

	it("grows a width clamped in a narrow window back to the preference when the window widens", async () => {
		const { rerender } = renderHook(
			({ maxWidth }: { maxWidth: () => number }) =>
				useResizable({
					cssVar: "--test-resizable-w",
					storageKey: "test-resizable-w",
					defaultWidth: 900,
					min,
					max: maxWidth,
					edge: "left",
					reclampOnWindowResize: true,
				}),
			{ initialProps: { maxWidth: max } },
		);
		expect(widthVar()).toBe("300px");

		// A profile switch hands in new constraint callbacks and re-runs the restore.
		rerender({ maxWidth: () => cap });
		expect(widthVar()).toBe("300px");

		resizeWindow(744);
		await waitFor(() => expect(widthVar()).toBe("744px"));
		resizeWindow(1200);
		await waitFor(() => expect(widthVar()).toBe("900px"));
		expect(window.localStorage.getItem("test-resizable-w")).toBeNull();

		// Grow only: narrowing leaves the var to the consumer's CSS max-width.
		resizeWindow(300);
		await new Promise((resolve) => window.requestAnimationFrame(resolve));
		expect(widthVar()).toBe("900px");
	});

	it("leaves the width to an active drag when the window resizes", async () => {
		const { result } = renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 900,
				min,
				max,
				edge: "left",
				reclampOnWindowResize: true,
			}),
		);
		expect(widthVar()).toBe("300px");

		press(result, 100);
		resizeWindow(1200);
		await new Promise((resolve) => window.requestAnimationFrame(resolve));
		expect(widthVar()).toBe("300px");
		pointer("pointerup", 100);

		resizeWindow(1200);
		await waitFor(() => expect(widthVar()).toBe("900px"));
	});

	it("restores a replacement target without shrinking the known width", () => {
		let target = document.createElement("div");
		const original = target;
		let maximum = 400;
		const { result } = renderHook(() => useResizable({
			cssVar: "--test-resizable-w", getCssTargets: () => [target], storageKey: "test-resizable-w",
			defaultWidth: 320, min: 100, max: () => maximum, edge: "right",
		}));
		target = document.createElement("div");
		maximum = 200;
		act(() => result.current.reclamp());
		expect(target.style.getPropertyValue("--test-resizable-w")).toBe("320px");
		expect(original.style.getPropertyValue("--test-resizable-w")).toBe("320px");
	});

	it("ignores window resizes unless asked to re-clamp", async () => {
		renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 900,
				min,
				max,
				edge: "right",
			}),
		);
		expect(widthVar()).toBe("300px");

		resizeWindow(1200);
		await new Promise((resolve) => window.requestAnimationFrame(resolve));
		expect(widthVar()).toBe("300px");
	});

	it("resets the preference on double-click even while the live max is narrow", async () => {
		window.localStorage.setItem("test-resizable-w", "700");
		const { result } = renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 900,
				min,
				max,
				edge: "left",
				reclampOnWindowResize: true,
			}),
		);

		act(() => result.current.onDoubleClick());
		expect(widthVar()).toBe("300px");
		expect(window.localStorage.getItem("test-resizable-w")).toBe("900");

		resizeWindow(1200);
		await waitFor(() => expect(widthVar()).toBe("900px"));
	});

	it("does not write or persist a width for a press, or a drag that cannot change it", async () => {
		const { result } = renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 900,
				min,
				max,
				edge: "left",
				reclampOnWindowResize: true,
			}),
		);

		press(result, 100);
		pointer("pointerup", 100);
		press(result, 100);
		pointer("pointermove", 40);
		pointer("pointerup", 40);
		expect(window.localStorage.getItem("test-resizable-w")).toBeNull();

		// Neither pinned the narrow width: the preference still wins once there is room.
		resizeWindow(1200);
		await waitFor(() => expect(widthVar()).toBe("900px"));
	});

	it("persists a drag that changes the width and keeps it as the preference", async () => {
		cap = 400;
		const { result } = renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 200,
				min: 100,
				max,
				edge: "left",
				reclampOnWindowResize: true,
			}),
		);

		press(result, 100);
		pointer("pointermove", 60);
		pointer("pointerup", 60);
		expect(widthVar()).toBe("240px");
		expect(window.localStorage.getItem("test-resizable-w")).toBe("240");

		resizeWindow(1200);
		await new Promise((resolve) => window.requestAnimationFrame(resolve));
		expect(widthVar()).toBe("240px");
	});

	it("keeps clamping the restored width to a static max", () => {
		window.localStorage.setItem("test-resizable-w", "600");
		renderHook(() =>
			useResizable({
				cssVar: "--test-resizable-w",
				storageKey: "test-resizable-w",
				defaultWidth: 200,
				min: 100,
				max: 400,
				edge: "right",
			}),
		);
		expect(widthVar()).toBe("400px");
	});

	describe("from the keyboard", () => {
		const setup = (options: { defaultWidth?: number } = { defaultWidth: 200 }) => renderHook(() =>
			useResizable({ cssVar: "--test-resizable-w", storageKey: "test-resizable-w", min: 100, max: 260, edge: "right", ...options }),
		);
		const key = (name: string, modifiers: Partial<Pick<KeyboardEvent, "altKey" | "ctrlKey" | "metaKey" | "shiftKey">> = {}) => {
			const event = { key: name, preventDefault: vi.fn(), ...modifiers };
			return event as typeof event & React.KeyboardEvent<HTMLElement>;
		};

		it("moves the edge with the arrow keys, stops at both limits and saves", () => {
			const { result } = setup();
			const right = key("ArrowRight");
			act(() => result.current.onKeyDown(right));
			expect(right.preventDefault).toHaveBeenCalled();
			expect(Number.parseFloat(widthVar())).toBeGreaterThan(200);
			expect(window.localStorage.getItem("test-resizable-w")).toBe(String(Number.parseFloat(widthVar())));
			for (let step = 0; step < 10; step++) act(() => result.current.onKeyDown(key("ArrowRight")));
			expect(widthVar()).toBe("260px");
			for (let step = 0; step < 20; step++) act(() => result.current.onKeyDown(key("ArrowLeft")));
			expect(widthVar()).toBe("100px");
			expect(window.localStorage.getItem("test-resizable-w")).toBe("100");
		});

		it("keeps the preferred width when a key pushes against a limit that is only narrow for now", async () => {
			window.localStorage.setItem("test-resizable-w", "400");
			cap = 900;
			const { result } = renderHook(() =>
				useResizable({ cssVar: "--test-resizable-w", storageKey: "test-resizable-w", min: 100, max, edge: "right", reclampOnWindowResize: true }),
			);
			// The window narrows: CSS max-width holds the paint, a fraction of a pixel off the limit.
			resizeWindow(300);
			vi.spyOn(document.documentElement, "getBoundingClientRect").mockReturnValue({ width: 299.98 } as DOMRect);
			act(() => result.current.onKeyDown(key("ArrowRight")));
			expect(window.localStorage.getItem("test-resizable-w")).toBe("400");
			vi.restoreAllMocks();
			resizeWindow(900);
			await waitFor(() => expect(widthVar()).toBe("400px"));
		});

		it.each([
			["Alt", { altKey: true }],
			["Control", { ctrlKey: true }],
			["Command", { metaKey: true }],
			["Command and Alt", { metaKey: true, altKey: true }],
		])("leaves an arrow key with %s to the browser and the app", (_name, modifiers) => {
			const { result } = setup();
			for (const name of ["ArrowLeft", "ArrowRight"]) {
				const chord = key(name, modifiers);
				act(() => result.current.onKeyDown(chord));
				expect(chord.preventDefault).not.toHaveBeenCalled();
			}
			expect(widthVar()).toBe("200px");
			expect(window.localStorage.getItem("test-resizable-w")).toBeNull();
		});

		it("still moves the edge while Shift is held", () => {
			const { result } = setup();
			act(() => result.current.onKeyDown(key("ArrowRight", { shiftKey: true })));
			expect(widthVar()).toBe("224px");
		});

		it("leaves every other key alone", () => {
			const { result } = setup();
			const up = key("ArrowUp");
			act(() => result.current.onKeyDown(up));
			expect(up.preventDefault).not.toHaveBeenCalled();
			expect(widthVar()).toBe("200px");
			expect(window.localStorage.getItem("test-resizable-w")).toBeNull();
		});
	});

	it("still resizes, and finishes the drag, when this computer cannot save the width", () => {
		const { result } = renderHook(() =>
			useResizable({ cssVar: "--test-resizable-w", storageKey: "test-resizable-w", defaultWidth: 200, min: 100, max: 400, edge: "right", bestEffortStorage: true }),
		);
		const full = vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new Error("full"); });
		const thrown: unknown[] = [];
		const onError = (event: ErrorEvent) => { event.preventDefault(); thrown.push(event.error); };
		window.addEventListener("error", onError);
		try {
			press(result, 100);
			pointer("pointermove", 150);
			pointer("pointerup", 150);
			expect(full).toHaveBeenCalledWith("test-resizable-w", "250");
			expect(widthVar()).toBe("250px");
			// The drag is over: a later move leaves the width alone.
			pointer("pointermove", 300);
			expect(widthVar()).toBe("250px");
			expect(thrown).toEqual([]);
		} finally {
			window.removeEventListener("error", onError);
			full.mockRestore();
		}
	});

	describe("when this computer cannot keep the width", () => {
		const open = (storageKey: string) => renderHook(() =>
			useResizable({ cssVar: "--test-resizable-w", storageKey, defaultWidth: 200, min: 100, max: 400, edge: "right", bestEffortStorage: true }),
		);
		const dragBy = (result: { current: ReturnType<typeof useResizable> }, by: number) => {
			press(result, 100);
			pointer("pointermove", 100 + by);
			pointer("pointerup", 100 + by);
		};
		const refuse = (method: "getItem" | "setItem") => vi.spyOn(window.localStorage, method).mockImplementation(() => { throw new Error("refused"); });
		afterEach(() => { vi.restoreAllMocks(); });

		it.each(["setItem", "getItem"] as const)("brings a dragged width back later in the visit when %s fails", (method) => {
			const storageKey = `test-visit-${method}`;
			refuse(method);
			const first = open(storageKey);
			dragBy(first.result, 50);
			first.unmount();
			expect(widthVar()).toBe("");
			open(storageKey);
			expect(widthVar()).toBe("250px");
		});

		it("brings a reset back too, not the older saved width", () => {
			window.localStorage.setItem("test-visit-reset", "300");
			const first = open("test-visit-reset");
			expect(widthVar()).toBe("300px");
			refuse("setItem");
			act(() => first.result.current.onDoubleClick());
			first.unmount();
			open("test-visit-reset");
			expect(widthVar()).toBe("200px");
		});

		it("follows the saved width again once a save works", () => {
			const full = refuse("setItem");
			const first = open("test-visit-recovers");
			dragBy(first.result, 50);
			full.mockRestore();
			dragBy(first.result, 30);
			expect(window.localStorage.getItem("test-visit-recovers")).toBe("280");
			first.unmount();
			// Saved since then by another window.
			window.localStorage.setItem("test-visit-recovers", "320");
			open("test-visit-recovers");
			expect(widthVar()).toBe("320px");
		});
	});

	it("lets a failed save surface unless the caller asked for best effort", () => {
		const { result } = renderHook(() =>
			useResizable({ cssVar: "--test-resizable-w", storageKey: "test-resizable-w", defaultWidth: 200, min: 100, max: 400, edge: "right" }),
		);
		const full = vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new Error("full"); });
		const thrown: unknown[] = [];
		const onError = (event: ErrorEvent) => { event.preventDefault(); thrown.push(event.error); };
		window.addEventListener("error", onError);
		try {
			press(result, 100);
			pointer("pointermove", 150);
			pointer("pointerup", 150);
			expect(full).toHaveBeenCalledWith("test-resizable-w", "250");
			expect(thrown).toEqual([new Error("full")]);
		} finally {
			window.removeEventListener("error", onError);
			full.mockRestore();
		}
	});

	it("leaves an unset width to the stylesheet until it is resized, and again after a reset", () => {
		const { result } = renderHook(() =>
			useResizable({ cssVar: "--test-resizable-w", storageKey: "test-resizable-w", min: 100, max: 400, edge: "right" }),
		);
		expect(widthVar()).toBe("");
		vi.spyOn(document.documentElement, "getBoundingClientRect").mockReturnValue({ width: 180 } as DOMRect);
		press(result, 100);
		pointer("pointermove", 150);
		pointer("pointerup", 150);
		expect(widthVar()).toBe("230px");
		expect(window.localStorage.getItem("test-resizable-w")).toBe("230");
		act(() => result.current.onDoubleClick());
		expect(widthVar()).toBe("");
		expect(window.localStorage.getItem("test-resizable-w")).toBeNull();
		vi.restoreAllMocks();
	});
});
