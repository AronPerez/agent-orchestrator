import type { Page } from "@playwright/test";

/**
 * Where the desktop window drags along one line of the page, as [from, to)
 * pixel ranges.
 *
 * A browser hit-tests what is painted on top. The desktop app does not: it
 * takes every element with an app-region in document order, and where two
 * overlap the later one wins, whatever their z-index or pointer-events. In a
 * range returned here a press moves the window and never reaches the page.
 */
export const windowDragRanges = (page: Page, y: number) => page.evaluate((line) => {
	const regions = [...document.querySelectorAll<HTMLElement>("*")].flatMap((element) => {
		const style = getComputedStyle(element);
		const mode = style.getPropertyValue("app-region") || style.getPropertyValue("-webkit-app-region");
		if ((mode !== "drag" && mode !== "no-drag") || style.visibility !== "visible" || element.getClientRects().length === 0) return [];
		const box = element.getBoundingClientRect();
		return line >= box.top && line < box.bottom ? [{ left: box.left, right: box.right, drag: mode === "drag" }] : [];
	});
	const ranges: [number, number][] = [];
	for (let x = 0; x < innerWidth; x += 1) {
		const last = regions.findLast((region) => x + 0.5 >= region.left && x + 0.5 < region.right);
		if (!last?.drag) continue;
		const open = ranges.at(-1);
		if (open?.[1] === x) open[1] = x + 1;
		else ranges.push([x, x + 1]);
	}
	return ranges;
}, y);
