import { useCallback, useEffect, useLayoutEffect, useRef } from "react";

type ResizableConstraint = number | (() => number);

/** How far one arrow key moves the edge. */
const KEYBOARD_STEP_PX = 24;

/**
 * The best-effort widths last set in this visit, and whether this computer saved
 * them. One it could not save, or cannot read back, holds until the app closes.
 */
const visitWidths = new Map<string, { width: number | undefined; saved: boolean }>();

function readWidth(storageKey: string, bestEffort: boolean): number {
	const held = bestEffort ? visitWidths.get(storageKey) : undefined;
	if (held && !held.saved) return Number(held.width);
	try {
		return Number(window.localStorage.getItem(storageKey));
	} catch (error) {
		if (!bestEffort) throw error;
		return Number(held?.width);
	}
}

/** Saves the width; without one, forgets the saved width. */
function writeWidth(storageKey: string, width: number | undefined, bestEffort: boolean) {
	let saved = false;
	try {
		if (width === undefined) window.localStorage.removeItem(storageKey);
		else window.localStorage.setItem(storageKey, String(width));
		saved = true;
	} catch (error) {
		if (!bestEffort) throw error;
	}
	if (bestEffort) visitWidths.set(storageKey, { width, saved });
}

interface UseResizableOptions {
	/** CSS custom property to drive, e.g. "--ao-sidebar-w". */
	cssVar: string;
	/**
	 * Limits custom-property invalidation to the elements that consume the
	 * width. Defaults to :root for callers that do not provide local targets.
	 */
	getCssTargets?: () => ReadonlyArray<HTMLElement | null>;
	/** localStorage key to persist the width. */
	storageKey: string;
	/** Leave out to let the stylesheet's own fallback set the width until the person resizes. */
	defaultWidth?: number;
	restoreMin?: number;
	min: ResizableConstraint;
	cacheMinDuringDrag?: boolean;
	max: ResizableConstraint;
	/**
	 * Which edge the drag handle sits on relative to the panel it resizes.
	 * "right" (sidebar handle) grows with rightward drag; "left" (inspector
	 * handle) grows with leftward drag.
	 */
	edge: "left" | "right";
	/** Called once when a collapsed rail drag should reopen the owner. */
	onExpand?: () => void;
	/**
	 * Grow a width clamped by a live `max` (a restore or reset in a narrow window
	 * or zoom) back toward the preferred width when the window resizes. Grow
	 * only: narrowing leaves the var to the consumer's CSS max-width, so a later
	 * split widening (e.g. collapsing a sidebar) still recovers. Only window
	 * resizes count: a sibling panel's spring must not resize this one per frame.
	 */
	reclampOnWindowResize?: boolean;
	/**
	 * Resize as usual when this computer cannot read or save the width, instead of
	 * throwing. The width then lasts until the app closes.
	 */
	bestEffortStorage?: boolean;
	/** Pointer movement needed before a collapsed rail drag expands. */
	expandDragThreshold?: number;
}

/**
 * Pointer-driven panel resize, cloned from agent-orchestrator's useResizable.
 * Persists the width to localStorage and applies it via a CSS custom property
 * to the nearest consuming layout elements. Keeping a high-frequency custom
 * property off :root avoids invalidating unrelated renderer subtrees.
 *
 * Single owner of clamped width (do not regress):
 * - `apply` is write-only: clamp with `min`/`max` only. Callers (esp. inspector)
 *   must pass a live `max` callback — never cache a loose placeholder like
 *   `defaultWidth * 2` as the drag ceiling. The unclamped preference is kept
 *   separately so a window resize can grow a narrow-clamped width back.
 * - On pointerdown, seed the drag from the painted box when it disagrees with
 *   the var (CSS max-width can hold paint below the custom property). Nothing is
 *   written or persisted until the width actually changes.
 * - Drag applies once per frame.
 * - Dragging never auto-collapses: clamp at `min`; collapse stays on explicit UI.
 */
export function useResizable({
	cssVar,
	getCssTargets,
	storageKey,
	defaultWidth,
	restoreMin,
	min,
	cacheMinDuringDrag = false,
	max,
	edge,
	onExpand,
	reclampOnWindowResize = false,
	bestEffortStorage = false,
	expandDragThreshold = 8,
}: UseResizableOptions) {
	const widthRef = useRef<number | undefined>(defaultWidth);
	// The width the user asked for, before the live clamp.
	const preferredWidthRef = useRef<number | undefined>(defaultWidth);
	const frameRef = useRef<number | null>(null);
	const pendingWidthRef = useRef<number | null>(null);
	const appliedTargetsRef = useRef(new Set<HTMLElement>());
	const activeDragCleanupRef = useRef<(() => void) | null>(null);
	// A re-clamp asked for during a drag, run when the drag ends.
	const reclampAfterDragRef = useRef(false);
	const dragMinRef = useRef<number | null>(null);
	const minValue = useCallback(() => {
		if (dragMinRef.current !== null) return dragMinRef.current;
		const value = typeof min === "function" ? min() : min;
		if (cacheMinDuringDrag && activeDragCleanupRef.current) dragMinRef.current = value;
		return value;
	}, [cacheMinDuringDrag, min]);
	const maxValue = useCallback(() => (typeof max === "function" ? max() : max), [max]);
	const clamp = useCallback((width: number) => Math.min(maxValue(), Math.max(minValue(), width)), [maxValue, minValue]);
	const cssTargets = useCallback(
		() =>
			getCssTargets
				? getCssTargets().filter((target): target is HTMLElement => target !== null)
				: [document.documentElement],
		[getCssTargets],
	);

	const apply = useCallback(
		(next: number) => {
			const clamped = clamp(next);
			widthRef.current = clamped;
			const targets = cssTargets();
			for (const target of targets) {
				if (target.style.getPropertyValue(cssVar) !== `${clamped}px`) {
					target.style.setProperty(cssVar, `${clamped}px`);
			}
				appliedTargetsRef.current.add(target);
			}
		},
		[clamp, cssTargets, cssVar],
	);

	const clear = useCallback(() => {
		widthRef.current = undefined;
		for (const target of appliedTargetsRef.current) target.style.removeProperty(cssVar);
		appliedTargetsRef.current.clear();
	}, [cssVar]);

	// The painted box when it disagrees with the var: CSS max-width can hold width
	// below it, and an unset width is only ever painted.
	const currentWidth = useCallback(() => {
		const painted = cssTargets()
			.map((target) => target.getBoundingClientRect().width)
			.find((width) => width > 0);
		const known = widthRef.current;
		const width = painted !== undefined && (known === undefined || Math.abs(painted - known) > 0.5) ? painted : known;
		return clamp(width ?? minValue());
	}, [clamp, cssTargets, minValue]);

	const save = useCallback(() => {
		preferredWidthRef.current = widthRef.current;
		writeWidth(storageKey, widthRef.current, bestEffortStorage);
	}, [bestEffortStorage, storageKey]);

	const applyOnFrame = useCallback(
		(next: number) => {
			pendingWidthRef.current = next;
			if (frameRef.current !== null) return;
			frameRef.current = window.requestAnimationFrame(() => {
				frameRef.current = null;
				const pending = pendingWidthRef.current;
				pendingWidthRef.current = null;
				if (pending !== null) apply(pending);
			});
		},
		[apply],
	);

	const flushPending = useCallback(() => {
		if (frameRef.current !== null) {
			window.cancelAnimationFrame(frameRef.current);
			frameRef.current = null;
		}
		const pending = pendingWidthRef.current;
		pendingWidthRef.current = null;
		if (pending !== null) apply(pending);
	}, [apply]);

	// Restore persisted width before first paint so the sidebar does not appear
	// at the default width on reload and then jump/animate to the stored width.
	useLayoutEffect(() => {
		const saved = readWidth(storageKey, bestEffortStorage);
		const restored = Number.isFinite(saved) && saved > 0 ? saved : defaultWidth;
		preferredWidthRef.current = restored === undefined || restoreMin === undefined ? restored : Math.max(restoreMin, restored);
		if (preferredWidthRef.current === undefined) clear();
		else apply(preferredWidthRef.current);
		return () => {
			activeDragCleanupRef.current?.();
			if (frameRef.current !== null) window.cancelAnimationFrame(frameRef.current);
			clear();
		};
	}, [apply, bestEffortStorage, clear, defaultWidth, restoreMin, storageKey]);

	// Grow the width back toward the preferred one, and up to a `min` that rose
	// (a measured floor), within `max`. Grow only, as on a window resize.
	const reclamp = useCallback(() => {
		// A drag owns the width until it ends; the check runs then.
		if (activeDragCleanupRef.current) {
			dragMinRef.current = null;
			reclampAfterDragRef.current = true;
			return;
		}
		reclampAfterDragRef.current = false;
		if (preferredWidthRef.current === undefined || widthRef.current === undefined) return;
		const desired = Math.max(minValue(), preferredWidthRef.current);
		if (desired <= widthRef.current + 0.5) {
			for (const target of cssTargets()) {
				if (appliedTargetsRef.current.has(target)) continue;
				target.style.setProperty(cssVar, `${widthRef.current}px`);
				appliedTargetsRef.current.add(target);
			}
			return;
		}
		const next = Math.min(maxValue(), desired);
		if (next > widthRef.current + 0.5) apply(next);
	}, [apply, cssTargets, cssVar, maxValue, minValue]);

	useEffect(() => {
		if (!reclampOnWindowResize) return;
		let frame: number | null = null;
		const onResize = () => {
			if (frame !== null) return;
			frame = window.requestAnimationFrame(() => {
				frame = null;
				reclamp();
			});
		};
		window.addEventListener("resize", onResize);
		return () => {
			window.removeEventListener("resize", onResize);
			if (frame !== null) window.cancelAnimationFrame(frame);
		};
	}, [reclamp, reclampOnWindowResize]);

	const onPointerDown = useCallback(
		(event: React.PointerEvent<HTMLElement>) => {
			activeDragCleanupRef.current?.();
			event.preventDefault();
			const pointerId = event.pointerId;
			const captureTarget = event.currentTarget;
			captureTarget.setPointerCapture?.(pointerId);
			const startX = event.clientX;
			const startWidth = currentWidth();
			const sign = edge === "right" ? 1 : -1;
			// Nothing is written or persisted until the width actually changes: a
			// press, or a drag in a window too narrow to resize, must not pin the
			// panel at its narrow-window width.
			let changed = false;
			document.body.classList.add("is-resizing-x");

			const finish = () => {
				window.removeEventListener("pointermove", onMove);
				window.removeEventListener("pointerup", onEnd);
				window.removeEventListener("pointercancel", onEnd);
				window.removeEventListener("blur", finish);
				flushPending();
				dragMinRef.current = null;
				document.body.classList.remove("is-resizing-x");
				if (captureTarget.hasPointerCapture?.(pointerId)) captureTarget.releasePointerCapture(pointerId);
				if (changed) save();
				if (activeDragCleanupRef.current === finish) activeDragCleanupRef.current = null;
				if (reclampAfterDragRef.current && !activeDragCleanupRef.current) reclamp();
			};
			const onEnd = (e: PointerEvent) => {
				if (e.pointerId === pointerId) finish();
			};
			// Keep only the newest pointer position for the next paint.
			// Collapse stays on explicit controls — `apply` clamps at `min`.
			const onMove = (e: PointerEvent) => {
				if (e.pointerId !== pointerId) return;
				const next = clamp(startWidth + sign * (e.clientX - startX));
				if (!changed && Math.abs(next - startWidth) < 0.5) return;
				changed = true;
				applyOnFrame(next);
			};
			window.addEventListener("pointermove", onMove);
			window.addEventListener("pointerup", onEnd);
			window.addEventListener("pointercancel", onEnd);
			window.addEventListener("blur", finish);
			activeDragCleanupRef.current = finish;
		},
		[applyOnFrame, clamp, currentWidth, edge, flushPending, reclamp, save],
	);

	const onCollapsedPointerDown = useCallback(
		(event: React.PointerEvent<HTMLElement>) => {
			activeDragCleanupRef.current?.();
			const pointerId = event.pointerId;
			const captureTarget = event.currentTarget;
			captureTarget.setPointerCapture?.(pointerId);
			const startX = event.clientX;
			const sign = edge === "right" ? 1 : -1;
			let expanded = false;
			document.body.classList.add("is-resizing-x");

			const finish = () => {
				window.removeEventListener("pointermove", onMove);
				window.removeEventListener("pointerup", onEnd);
				window.removeEventListener("pointercancel", onEnd);
				window.removeEventListener("blur", finish);
				flushPending();
				dragMinRef.current = null;
				document.body.classList.remove("is-resizing-x");
				if (captureTarget.hasPointerCapture?.(pointerId)) captureTarget.releasePointerCapture(pointerId);
				if (expanded) save();
				if (activeDragCleanupRef.current === finish) activeDragCleanupRef.current = null;
				if (reclampAfterDragRef.current && !activeDragCleanupRef.current) reclamp();
			};
			const onEnd = (e: PointerEvent) => {
				if (e.pointerId === pointerId) finish();
			};
			const onMove = (e: PointerEvent) => {
				if (e.pointerId !== pointerId) return;
				const delta = sign * (e.clientX - startX);
				if (delta < expandDragThreshold) return;
				if (!expanded) {
					expanded = true;
					onExpand?.();
				}
				applyOnFrame(minValue() + delta);
			};
			window.addEventListener("pointermove", onMove);
			window.addEventListener("pointerup", onEnd);
			window.addEventListener("pointercancel", onEnd);
			window.addEventListener("blur", finish);
			activeDragCleanupRef.current = finish;
		},
		[applyOnFrame, edge, expandDragThreshold, flushPending, minValue, onExpand, reclamp, save],
	);

	/**
	 * Arrow keys move a focused handle, within the same limits as a drag. With Alt,
	 * Control or Command they belong to the browser and the app (Alt+Left is Back).
	 */
	const onKeyDown = useCallback(
		(event: React.KeyboardEvent<HTMLElement>) => {
			if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
			if (event.altKey || event.ctrlKey || event.metaKey) return;
			event.preventDefault();
			const grows = (event.key === "ArrowRight") === (edge === "right");
			const width = currentWidth();
			const next = clamp(width + (grows ? KEYBOARD_STEP_PX : -KEYBOARD_STEP_PX));
			// Against a limit nothing moves: as with a drag, that must not pin a width
			// the window is only too narrow for right now.
			if (Math.abs(next - width) < 0.5) return;
			apply(next);
			save();
		},
		[apply, clamp, currentWidth, edge, save],
	);

	/** Double-click the handle to reset to the default width. */
	const onDoubleClick = useCallback(() => {
		preferredWidthRef.current = defaultWidth;
		if (defaultWidth === undefined) clear();
		else apply(defaultWidth);
		writeWidth(storageKey, defaultWidth, bestEffortStorage);
	}, [apply, bestEffortStorage, clear, defaultWidth, storageKey]);

	return { onKeyDown, onPointerDown, onCollapsedPointerDown, onDoubleClick, reclamp };
}
