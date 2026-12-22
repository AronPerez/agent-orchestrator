import { expect, test, type Page } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";

const many = () => waitingCalls(Array.from({ length: 120 }, (_, index) => `Question Q${index + 1}`));
const openButton = (page: Page, n: number) => queue(page).getByRole("button", { name: `Open Question Q${n}`, exact: true });
const isOpen = (page: Page, n: number) => expect(panel(page).getByRole("heading", { level: 2 })).toHaveText(`Question Q${n}`);
const place = (page: Page) => queue(page).evaluate((list) => list.parentElement!.scrollTop);

/** Everything a row paints, its pseudo-elements included. */
const paint = (page: Page, row: number) => queue(page).getByRole("listitem").nth(row).evaluate((item) =>
	[item, ...item.querySelectorAll("*")].flatMap((element) => [null, "::before", "::after"].map((pseudo) => {
		const style = getComputedStyle(element, pseudo);
		return ["background-color", "background-image", "color", "box-shadow", "outline-style", "border-top-color", "border-right-width", "border-bottom-color", "border-left-width", "border-left-color", "font-weight", "opacity", "content"]
			.map((property) => style.getPropertyValue(property)).join("|");
	})).join("\n"));

for (const theme of ["dark", "light"] as const) {
	test(`decisions: the open request is marked in the Needs you list, in ${theme} @P0`, async ({ page }) => {
		await openQueue(page, waitingCalls([1, 2, 3, 4].map((n) => `Question Q${n}`)), { theme });
		await openButton(page, 2).click();
		await isOpen(page, 2);
		// Neither the pointer nor focus is on the row, so what is left is the mark itself.
		await page.mouse.move(0, 0);
		await panel(page).getByRole("heading", { level: 2 }).evaluate((heading) => (heading as HTMLElement).focus());
		const neighbour = await paint(page, 2);
		await expect.poll(() => paint(page, 1), { message: "the open row should look different from its neighbour" }).not.toBe(neighbour);

		await openButton(page, 3).click();
		await isOpen(page, 3);
		await page.mouse.move(0, 0);
		await expect.poll(() => paint(page, 1), { message: "the mark leaves the row that is no longer open" }).toBe(neighbour);
		await panel(page).getByRole("button", { name: "Close decision" }).click();
		await expect(panel(page)).toHaveCount(0);
		await openButton(page, 1).focus();
		await expect.poll(() => paint(page, 2), { message: "no row is marked once the request is closed" }).toBe(neighbour);
	});
}

test("decisions: opening the last of 120 keeps its row in view, and closing restores the place @P0", async ({ page }) => {
	await openQueue(page, many());
	await openButton(page, 120).scrollIntoViewIfNeeded();
	const before = await place(page);
	expect(before).toBeGreaterThan(0);
	const height = await queue(page).evaluate((list) => list.scrollHeight);
	await openButton(page, 120).click();
	await isOpen(page, 120);
	// The list gave up width, so its rows wrapped and everything below them moved down.
	expect(await queue(page).evaluate((list) => list.scrollHeight)).toBeGreaterThan(height + 900);
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 120)).toBeFocused();
	await expect.poll(() => place(page)).toBe(before);
});

// The last row says little here: with the list scrolled to its end, the browser's own scroll correction has nowhere to go.
for (const [count, row] of [[20, 10], [40, 20], [120, 60]] as const) {
	test(`decisions: closing a request opened from the middle of ${count} puts the list back exactly @P0`, async ({ page }) => {
		await openQueue(page, waitingCalls(Array.from({ length: count }, (_, index) => `Question Q${index + 1}`)));
		await openButton(page, row).evaluate((button) => button.scrollIntoView({ block: "center" }));
		const before = await place(page);
		expect(before).toBeGreaterThan(0);
		await openButton(page, row).click();
		await isOpen(page, row);
		await expect(openButton(page, row)).toBeInViewport({ ratio: 1 });
		await panel(page).getByRole("button", { name: "Close decision" }).click();
		await expect(openButton(page, row)).toBeFocused();
		await expect.poll(() => place(page)).toBe(before);
	});
}

for (const open of [false, true]) {
	test(`decisions: a row that grows above does not push the list down, with ${open ? "a" : "no"} request open`, async ({ page }) => {
		await openQueue(page, many());
		if (open) {
			await openButton(page, 60).click();
			await isOpen(page, 60);
		}
		await openButton(page, 60).evaluate((button) => button.scrollIntoView({ block: "center" }));
		const top = () => openButton(page, 60).evaluate((button) => Math.round(button.getBoundingClientRect().top));
		const before = await top();
		const height = await queue(page).evaluate((list) => list.scrollHeight);
		await queue(page).getByRole("listitem").nth(2).evaluate((item) => { item.style.paddingTop = "150px"; });
		expect(await queue(page).evaluate((list) => list.scrollHeight)).toBeGreaterThan(height + 100);
		await expect.poll(top).toBe(before);
	});
}

test("decisions: a row already in view stays where it is when it opens", async ({ page }) => {
	await openQueue(page, many());
	await openButton(page, 3).click();
	await isOpen(page, 3);
	await expect(openButton(page, 3)).toBeInViewport({ ratio: 1 });
	expect(await place(page)).toBe(0);
});

test("decisions: a link to a request brings its row into view", async ({ page }) => {
	await openQueue(page, many(), { path: "/#/decisions?view=needs&call=Q90" });
	await isOpen(page, 90);
	await expect(openButton(page, 90)).toBeInViewport({ ratio: 1 });
});

test("decisions: the open row is in view when a narrow window widens, and closing restores the place", async ({ page }) => {
	await openQueue(page, many(), { width: 620 });
	await openButton(page, 120).scrollIntoViewIfNeeded();
	const before = await place(page);
	await openButton(page, 120).click();
	await isOpen(page, 120);
	await expect(queue(page)).toBeHidden();
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await page.setViewportSize({ width: 1100, height: 900 });
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await page.setViewportSize({ width: 620, height: 900 });
	await expect(queue(page)).toBeHidden();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 120)).toBeFocused();
	await expect.poll(() => place(page)).toBe(before);
});

test("decisions: scrolling the list while a request is open is left alone", async ({ page }) => {
	await openQueue(page, many());
	await openButton(page, 120).click();
	await isOpen(page, 120);
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await queue(page).evaluate((list) => { list.parentElement!.scrollTop = 0; });
	await expect(openButton(page, 1)).toBeInViewport();
	await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
	expect(await place(page)).toBe(0);
});

test("decisions: closing a request opened from another one leaves its own row in view", async ({ page }) => {
	await openQueue(page, many());
	await openButton(page, 1).click();
	await isOpen(page, 1);
	await openButton(page, 90).click();
	await isOpen(page, 90);
	await expect(openButton(page, 90)).toBeInViewport({ ratio: 1 });
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 90)).toBeFocused();
	await expect(openButton(page, 90)).toBeInViewport({ ratio: 1 });
});

test("decisions: words wrap whole and long identifiers stay inside the row @P0", async ({ page }) => {
	const calls = waitingCalls(["Should the greenhouse temperature reset automatically?", "Which backup schedule should run first?", "unbrokentitle".repeat(16)]);
	calls[0].projectName = "Glasshouse greenhouse temperature";
	calls[1].ownerSessionId = "unbrokenidentifier".repeat(12);
	await page.addInitScript(() => localStorage.setItem("ao.decisions.needs-list-width.v1", "280"));
	await openQueue(page, calls, { path: "/#/decisions?view=needs&call=Q2" });
	await expect.poll(() => page.locator("[data-decision-needs-container] > main").evaluate((el) => el.getBoundingClientRect().width)).toBe(280);
	for (const width of [1440, 390]) {
		if (width === 390) {
			await page.setViewportSize({ width, height: 900 });
			await panel(page).getByRole("button", { name: "Close decision" }).click();
		}
		const rows = queue(page).getByRole("listitem");
		const brokenWords = await rows.first().locator("p").evaluateAll((paragraphs) => paragraphs.flatMap((paragraph) => {
			const words: string[] = [];
			const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT);
			while (walker.nextNode()) {
				const node = walker.currentNode;
				for (const match of (node.textContent ?? "").matchAll(/\S+/g)) {
					const range = document.createRange();
					range.setStart(node, match.index!);
					range.setEnd(node, match.index! + match[0].length);
					if (range.getClientRects().length > 1) words.push(match[0]);
				}
			}
			return words;
		}));
		expect(brokenWords).toEqual([]);
		for (const text of [calls[1].ownerSessionId, calls[2].title]) {
			const lines = await queue(page).getByText(text, { exact: true }).evaluate((element) => {
				const range = document.createRange();
				range.selectNodeContents(element);
				return range.getClientRects().length;
			});
			expect(lines).toBeGreaterThan(1);
		}
		for (const row of await rows.all()) {
			const bounds = await row.evaluate((el) => {
				const rowBox = el.getBoundingClientRect();
				const buttonBox = el.querySelector("button")!.getBoundingClientRect();
				const texts = [...el.querySelectorAll("p")];
				return { rowRight: rowBox.right, buttonRight: buttonBox.right, overflow: texts.some((text) => text.scrollWidth > text.clientWidth + 1) };
			});
			expect(bounds.buttonRight).toBeLessThanOrEqual(bounds.rowRight + 1);
			expect(bounds.overflow).toBe(false);
		}
	}
});
