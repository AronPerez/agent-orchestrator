import { expect, test, type Page } from "@playwright/test";
import { openQueue, waitingCalls } from "./support/decisions-queue";

// macOS draws a strip over the sidebar's end of the title bar. A narrow window
// turns the open sidebar into a closed drawer, so the page title sits where the
// sidebar was and nothing may cover it.
test.use({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" });

test.beforeEach(async ({ page }) => {
	await page.addInitScript(() => {
		Object.defineProperty(navigator, "platform", { get: () => "MacIntel", configurable: true });
		Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: "macOS" }), configurable: true });
	});
});

const strip = (page: Page) => page.locator('[data-slot="titlebar-drag-region"]');

/** What is painted over the title, and whether all of its text shows. */
const titleState = (page: Page, name: string) => page.getByRole("heading", { level: 1, name, exact: true }).evaluate((heading) => {
	const label = heading.querySelector("span")!;
	const box = heading.getBoundingClientRect();
	const nav = document.querySelector('[data-slot="titlebar-nav"]')!.getBoundingClientRect();
	// Hit testing skips elements that ignore the pointer, but they still paint.
	const everything = document.createElement("style");
	everything.textContent = "* { pointer-events: auto !important; }";
	document.head.append(everything);
	const covers = new Set<string>();
	for (let x = box.left + 1; x < box.right; x += 4) {
		for (const layer of document.elementsFromPoint(x, box.top + box.height / 2)) {
			if (heading.contains(layer)) break;
			if (getComputedStyle(layer).backgroundColor === "rgba(0, 0, 0, 0)") continue;
			covers.add(layer.closest("[data-slot]")?.getAttribute("data-slot") ?? layer.tagName);
		}
	}
	everything.remove();
	return {
		covers: [...covers],
		underButtons: box.left < nav.right,
		shownWhole: label.clientWidth > 0 && label.scrollWidth <= label.clientWidth,
	};
});

for (const [name, path] of [["Decisions", "/#/decisions?view=needs"], ["Automations", "/#/automations"]] as const) {
	test(`the ${name} title is whole in a narrow window @P0`, async ({ page }) => {
		await openQueue(page, waitingCalls(["Should the board link stay visible?"]), { path });
		await expect(page.getByRole("heading", { level: 1, name, exact: true })).toBeVisible({ timeout: 20_000 });
		const wide = await strip(page).boundingBox();

		// 768 px is the narrowest window that still lays the sidebar out.
		for (const width of [1440, 768, 767, 620, 390]) {
			await page.setViewportSize({ width, height: 900 });
			await expect.poll(() => titleState(page, name), { message: `${name} at ${width}px` }).toEqual({ covers: [], underButtons: false, shownWhole: true });
		}

		// Back in a wide window the strip covers the sidebar's end again.
		await page.setViewportSize({ width: 1440, height: 900 });
		await expect.poll(() => strip(page).boundingBox()).toEqual(wide);
	});
}

// These pages have no title bar: their own content runs up behind the window
// buttons, and the strip keeps the two apart in a short window.
for (const [name, path, content] of [["Home", "/#/", "Jump back right in"], ["an unsent new chat", "/#/new", "Session"]] as const) {
	test(`${name} keeps the strip in a narrow window @P0`, async ({ page }) => {
		await openQueue(page, [], { path });
		await expect(page.getByRole("main").getByText(content, { exact: true }).first()).toBeVisible({ timeout: 20_000 });
		const wide = await strip(page).boundingBox();
		expect(wide!.width).toBeGreaterThan(200);
		for (const width of [767, 390]) {
			await page.setViewportSize({ width, height: 900 });
			await expect(page.locator('[data-slot="sidebar-container"]')).toHaveCount(0);
			await expect.poll(() => strip(page).boundingBox(), { message: `${name} at ${width}px` }).toEqual(wide);
		}
	});
}
