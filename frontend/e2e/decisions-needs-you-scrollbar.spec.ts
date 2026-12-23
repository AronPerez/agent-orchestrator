import { expect, test } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";

// Playwright hides scrollbars by default; this file is about pulling one. The
// option needs a browser of its own, so these tests have their own file.
test.use({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } });

const divider = "Resize decision list";

for (const rows of [20, 120]) {
	test(`decisions: with ${rows} rows, the list's scrollbar scrolls right up to the divider${rows === 120 ? " @P0" : ""}`, async ({ page }) => {
		// The same classic scrollbar on every system; a Mac's own fades away and cannot be pulled here.
		// In place before the list is drawn: restyled afterwards, Chromium can leave its scrollbar 0 px wide.
		await page.addInitScript((css) => {
			const sheet = new CSSStyleSheet();
			sheet.replaceSync(css);
			document.adoptedStyleSheets = [sheet];
		}, "[data-decision-needs-container] ::-webkit-scrollbar { width: 12px } [data-decision-needs-container] ::-webkit-scrollbar-thumb { background: gray }");
		await openQueue(page, waitingCalls(Array.from({ length: rows }, (_, index) => `Question Q${index + 1}`)), { path: "/#/decisions?view=needs&call=Q2" });
		await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("Question Q2");
		const pane = page.locator("[data-decision-needs-container] > main");
		const scroller = queue(page).locator("..");
		const list = (await scroller.boundingBox())!;
		const width = (await pane.boundingBox())!.width;
		expect(await scroller.evaluate((element) => element.scrollHeight - element.clientHeight)).toBeGreaterThan(100);
		expect(await scroller.evaluate((element: HTMLElement) => element.offsetWidth - element.clientWidth)).toBe(12);

		// Every pixel of the list is the list's own.
		for (const inside of [1, 3, 6]) {
			expect(await scroller.evaluate((element, [x, y]) => element.contains(document.elementFromPoint(x!, y!)), [list.x + list.width - inside, list.y + list.height / 2]), `${inside} px inside the edge`).toBe(true);
		}
		const x = list.x + list.width - 3;
		await page.mouse.move(x, list.y + 30);
		await page.mouse.down();
		await page.mouse.move(x - 40, list.y + 130, { steps: 5 });
		await page.mouse.move(x - 40, list.y + 330, { steps: 5 });
		await page.mouse.up();
		expect(await scroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
		expect((await pane.boundingBox())!.width).toBe(width);

		// The divider starts where the list ends, and still drags from its edge.
		const strip = (await page.getByRole("separator", { name: divider }).boundingBox())!;
		await page.mouse.move(strip.x + 1, 500);
		await page.mouse.down();
		await page.mouse.move(strip.x - 59, 500, { steps: 5 });
		await page.mouse.up();
		await expect.poll(async () => Math.abs((await pane.boundingBox())!.width - (width - 60))).toBeLessThanOrEqual(1);
	});
}
