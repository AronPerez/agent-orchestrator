import { expect, test, type Page } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";
import type { FakeAgentController } from "./support/fake-bridge";

// The Needs you list beside an open request: dragged between two limits, folded
// to a strip, and both remembered on this computer.

const MIN = 280;
const STRIP = 48;
const OPEN_Q2 = "/#/decisions?view=needs&call=Q2";
const few = () => waitingCalls([1, 2, 3, 4].map((n) => `Question Q${n}`));

const split = (page: Page) => page.locator("[data-decision-needs-container]");
const divider = (page: Page) => page.getByRole("separator", { name: "Resize decision list" });
const hide = (page: Page) => page.getByRole("button", { name: "Hide decision list" });
const show = (page: Page) => page.getByRole("button", { name: "Show decision list" });
const openButton = (page: Page, n: number) => queue(page).getByRole("button", { name: `Open Question Q${n}`, exact: true });
const isOpen = (page: Page, n: number) => expect(panel(page).getByRole("heading", { level: 2 })).toHaveText(`Question Q${n}`);
const widthOf = (page: Page, selector: string) => page.locator(selector).evaluate((element) => element.getBoundingClientRect().width);
const paneWidth = (page: Page) => widthOf(page, "[data-decision-needs-container] > main");
const splitWidth = (page: Page) => widthOf(page, "[data-decision-needs-container]");
const expectPane = (page: Page, width: number) => expect.poll(async () => Math.abs(await paneWidth(page) - width), { message: `the list pane should be ${width} px wide` }).toBeLessThanOrEqual(1);

/** Follows a decision link, as one in a chat or a notification does. */
const followLink = (page: Page, n: number) => page.evaluate((id) => { location.hash = `#/decisions?view=needs&call=${id}`; }, `Q${n}`);
/** Leaves Needs you for the list and comes back, in the same visit. */
async function leaveAndReturn(page: Page) {
	await page.getByRole("tab", { name: "List", exact: true }).click();
	await expect(divider(page)).toHaveCount(0);
	await page.getByRole("tab", { name: /^Needs you/ }).click();
	await expect(queue(page)).toBeVisible();
	await openButton(page, 2).click();
	await isOpen(page, 2);
}

async function drag(page: Page, by: number) {
	const box = (await divider(page).boundingBox())!;
	const x = box.x + box.width / 2;
	await page.mouse.move(x, 500);
	await page.mouse.down();
	await page.mouse.move(x + by / 2, 500);
	await page.mouse.move(x + by, 500);
	await page.mouse.up();
}

test("decisions: the Needs you list drags between 280 px and 55% and is remembered @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const whole = await splitWidth(page);
	await expectPane(page, whole * 0.4);

	await drag(page, -60);
	const dragged = whole * 0.4 - 60;
	await expectPane(page, dragged);
	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, dragged);

	await drag(page, -900);
	await expectPane(page, MIN);
	await drag(page, 1_000);
	await expectPane(page, whole * 0.55);
	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, whole * 0.55);
	// The request keeps the rest of the page.
	expect(Math.abs(await panel(page).evaluate((element) => element.getBoundingClientRect().width) - whole * 0.45)).toBeLessThanOrEqual(1);
});

test("decisions: arrow keys on the divider move it within the same limits @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const whole = await splitWidth(page);
	await hide(page).focus();
	for (let tabs = 0; tabs < 12 && !(await divider(page).evaluate((element) => element === document.activeElement)); tabs++) await page.keyboard.press("Tab");
	await expect(divider(page)).toBeFocused();
	// Keyboard focus shows on the divider.
	await expect.poll(() => divider(page).locator("[data-resize-line]").evaluate((line) => getComputedStyle(line).opacity)).toBe("1");

	const start = await paneWidth(page);
	await page.keyboard.press("ArrowLeft");
	await expect.poll(() => paneWidth(page)).toBeLessThan(start);
	const narrower = await paneWidth(page);
	await expect(divider(page)).toHaveAttribute("aria-valuenow", String(Math.round(narrower)));
	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, narrower);

	await divider(page).focus();
	await page.keyboard.press("ArrowRight");
	await expectPane(page, start);
	for (let step = 0; step < 40; step++) await page.keyboard.press("ArrowLeft");
	await expectPane(page, MIN);
	await expect(divider(page)).toHaveAttribute("aria-valuemin", String(MIN));
	await expect(divider(page)).toHaveAttribute("aria-valuenow", String(MIN));
	for (let step = 0; step < 60; step++) await page.keyboard.press("ArrowRight");
	await expectPane(page, whole * 0.55);
	await expect(divider(page)).toHaveAttribute("aria-valuemax", String(Math.round(whole * 0.55)));
	await expect(divider(page)).toBeFocused();
});

test("decisions: a hidden Needs you list is a strip, stays hidden, and comes back at the dragged width @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, -100);
	const dragged = await paneWidth(page);
	expect(Math.abs(dragged - (await splitWidth(page) * 0.4 - 100))).toBeLessThanOrEqual(1);

	// In the same visit, and again after a reload below.
	await hide(page).click();
	await expectPane(page, STRIP);
	await show(page).click();
	await expectPane(page, dragged);

	await hide(page).focus();
	await page.keyboard.press("Enter");
	await expectPane(page, STRIP);
	await expect(show(page)).toBeFocused();
	await expect(queue(page)).toBeHidden();
	await expect(divider(page)).toHaveCount(0);
	// The strip holds the show button and nothing else to press.
	await expect(split(page).locator("> main").getByRole("button")).toHaveCount(1);
	await isOpen(page, 2);

	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, STRIP);
	await expect(queue(page)).toBeHidden();

	await show(page).focus();
	await page.keyboard.press("Enter");
	await expectPane(page, dragged);
	await expect(hide(page)).toBeFocused();
	await expect(queue(page)).toBeVisible();
	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, dragged);
});

test("decisions: hiding the list after opening a request from it leaves focus on the button", async ({ page }) => {
	await openQueue(page, few());
	await openButton(page, 2).click();
	await isOpen(page, 2);
	await hide(page).focus();
	await page.keyboard.press("Enter");
	await expectPane(page, STRIP);
	await expect(show(page)).toBeFocused();
});

test("decisions: the divider works, without an error, when this computer cannot save the width", async ({ page }) => {
	const errors: string[] = [];
	page.on("pageerror", (error) => errors.push(error.message));
	await page.addInitScript(() => {
		const { setItem, removeItem } = Storage.prototype;
		const refuse = (key: string) => { if (key.startsWith("ao.decisions.needs-list")) throw new DOMException("full", "QuotaExceededError"); };
		Storage.prototype.setItem = function (key, value) { refuse(key); setItem.call(this, key, value); };
		Storage.prototype.removeItem = function (key) { refuse(key); removeItem.call(this, key); };
	});
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const start = await splitWidth(page) * 0.4;
	await drag(page, -100);
	await expectPane(page, start - 100);
	await divider(page).focus();
	await page.keyboard.press("ArrowLeft");
	await expectPane(page, start - 124);
	await divider(page).dblclick();
	await expectPane(page, start);
	expect(errors).toEqual([]);
});

test("decisions: with no request open the list fills the page, even one that was hidden", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await hide(page).click();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	// With nothing beside it, the list is the page.
	await expect(openButton(page, 2)).toBeFocused();
	await expectPane(page, await splitWidth(page));
	await expect(hide(page)).toHaveCount(0);
	await expect(show(page)).toHaveCount(0);
	await expect(divider(page)).toHaveCount(0);
});

test("decisions: opening a request with the list hidden moves focus into the request @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await hide(page).click();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await openButton(page, 3).focus();
	await page.keyboard.press("Enter");
	await isOpen(page, 3);
	await expectPane(page, STRIP);
	await expect.poll(() => panel(page).evaluate((element) => element.contains(document.activeElement))).toBe(true);
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 3)).toBeFocused();
});

test("decisions: a narrow window hides the list for an open request, whatever was dragged or hidden @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, 1_000);
	const wide = await paneWidth(page);
	for (const hidden of [false, true]) {
		if (hidden) await hide(page).click();
		await page.setViewportSize({ width: 620, height: 900 });
		await expect(queue(page)).toBeHidden();
		await expect(split(page).locator("> main")).toBeHidden();
		await expect(hide(page)).toHaveCount(0);
		await expect(show(page)).toHaveCount(0);
		await expect(divider(page)).toHaveCount(0);
		await expect.poll(async () => await panel(page).evaluate((element) => element.getBoundingClientRect().width) === await splitWidth(page)).toBe(true);
		await panel(page).getByRole("button", { name: "Close decision" }).click();
		await expect(queue(page)).toBeVisible();
		await expectPane(page, await splitWidth(page));
		await openButton(page, 2).click();
		await isOpen(page, 2);
		await page.setViewportSize({ width: 1440, height: 900 });
		await expectPane(page, hidden ? STRIP : wide);
	}
});

test("decisions: a narrower window holds the list to 55%, and widening gives the dragged width back @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, 1_000);
	const wide = await paneWidth(page);
	await page.setViewportSize({ width: 1100, height: 900 });
	await expect.poll(async () => Math.abs(await paneWidth(page) - await splitWidth(page) * 0.55)).toBeLessThanOrEqual(1);
	// Loaded narrow, the saved width still comes back when there is room.
	await page.reload();
	await isOpen(page, 2);
	await expect.poll(async () => Math.abs(await paneWidth(page) - await splitWidth(page) * 0.55)).toBeLessThanOrEqual(1);
	await page.setViewportSize({ width: 1440, height: 900 });
	await expectPane(page, wide);
});

test("decisions: a list nobody dragged stays at 40% of any window", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	for (const width of [1728, 1100, 1440]) {
		await page.setViewportSize({ width, height: 900 });
		await expect.poll(async () => Math.abs(await paneWidth(page) - await splitWidth(page) * 0.4)).toBeLessThanOrEqual(1);
	}
	// Only a person's own resize is saved: not the first layout, nor a new window size.
	expect(await page.evaluate(() => Object.keys(localStorage).filter((key) => key.includes("needs-list")))).toEqual([]);
});

test("decisions: a double-click on the divider goes back to 40%", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, -100);
	await divider(page).dblclick();
	await expectPane(page, await splitWidth(page) * 0.4);
	await page.reload();
	await isOpen(page, 2);
	await expectPane(page, await splitWidth(page) * 0.4);
});

test("decisions: the hide button stays put while a long list scrolls, and showing the list finds the open row", async ({ page }) => {
	await openQueue(page, waitingCalls(Array.from({ length: 120 }, (_, index) => `Question Q${index + 1}`)));
	await openButton(page, 120).scrollIntoViewIfNeeded();
	const before = await queue(page).evaluate((list) => list.parentElement!.scrollTop);
	await openButton(page, 120).click();
	await isOpen(page, 120);
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await expect(hide(page)).toBeInViewport({ ratio: 1 });
	await drag(page, -900);
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await drag(page, 1_000);
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await hide(page).click();
	await expect(queue(page)).toBeHidden();
	await show(page).click();
	await expect(openButton(page, 120)).toBeInViewport({ ratio: 1 });
	await hide(page).click();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 120)).toBeFocused();
	await expect.poll(() => queue(page).evaluate((list) => list.parentElement!.scrollTop)).toBe(before);
	await openButton(page, 40).scrollIntoViewIfNeeded();
	const secondBefore = await queue(page).evaluate((list) => list.parentElement!.scrollTop);
	expect(secondBefore).not.toBe(before);
	await openButton(page, 40).click();
	await isOpen(page, 40);
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 40)).toBeFocused();
	await expect.poll(() => queue(page).evaluate((list) => list.parentElement!.scrollTop)).toBe(secondBefore);
});

test("decisions: a shorter window brings the open row back, and a person's own scroll is left alone", async ({ page }) => {
	await openQueue(page, waitingCalls(Array.from({ length: 40 }, (_, index) => `Question Q${index + 1}`)));
	const scrollTop = () => queue(page).evaluate((list) => list.parentElement!.scrollTop);
	const paneHeight = () => queue(page).evaluate((list) => list.parentElement!.clientHeight);
	await openButton(page, 30).evaluate((button) => button.closest("li")!.scrollIntoView({ block: "end" }));
	const before = await scrollTop();
	await openButton(page, 30).click();
	await isOpen(page, 30);
	await expect(openButton(page, 30)).toBeInViewport({ ratio: 1 });
	const [width, tall] = [await paneWidth(page), await paneHeight()];
	await page.setViewportSize({ width: 1440, height: 700 });
	await expect.poll(paneHeight).toBeLessThan(tall);
	expect(await paneWidth(page)).toBe(width);
	await expect(openButton(page, 30)).toBeInViewport({ ratio: 1 });
	// Their own scrolling, with nothing changing size, is not undone.
	await queue(page).evaluate((list) => { list.parentElement!.scrollTop = 0; });
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_updated", { callId: "Q30" }));
	await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
	expect(await scrollTop()).toBe(0);
	await expect(openButton(page, 30)).not.toBeInViewport();
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect(openButton(page, 30)).toBeInViewport({ ratio: 1 });
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 30)).toBeFocused();
	await expect.poll(scrollTop).toBe(before);
});

for (const [what, change] of [
	["dragging the divider", async (page: Page) => { await drag(page, -900); await drag(page, 1_000); }],
	["hiding and showing the list", async (page: Page) => { await hide(page).click(); await expect(queue(page)).toBeHidden(); await show(page).click(); }],
	["hiding the list", async (page: Page) => { await hide(page).click(); await expect(queue(page)).toBeHidden(); }],
] as const) {
	test(`decisions: after ${what}, closing a request from the middle of the list puts it back exactly`, async ({ page }) => {
		await openQueue(page, waitingCalls(Array.from({ length: 40 }, (_, index) => `Question Q${index + 1}`)));
		await openButton(page, 20).evaluate((button) => button.scrollIntoView({ block: "center" }));
		const before = await queue(page).evaluate((list) => list.parentElement!.scrollTop);
		expect(before).toBeGreaterThan(0);
		await openButton(page, 20).click();
		await isOpen(page, 20);
		await change(page);
		await panel(page).getByRole("button", { name: "Close decision" }).click();
		await expect(openButton(page, 20)).toBeFocused();
		await expect.poll(() => queue(page).evaluate((list) => list.parentElement!.scrollTop)).toBe(before);
	});
}

test("decisions: with the list already hidden, closing a request from the middle of it puts it back exactly", async ({ page }) => {
	await openQueue(page, waitingCalls(Array.from({ length: 40 }, (_, index) => `Question Q${index + 1}`)));
	await openButton(page, 1).click();
	await hide(page).click();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await openButton(page, 20).evaluate((button) => button.scrollIntoView({ block: "center" }));
	const before = await queue(page).evaluate((list) => list.parentElement!.scrollTop);
	expect(before).toBeGreaterThan(0);
	await openButton(page, 20).click();
	await isOpen(page, 20);
	await expect(queue(page)).toBeHidden();
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(openButton(page, 20)).toBeFocused();
	await expect.poll(() => queue(page).evaluate((list) => list.parentElement!.scrollTop)).toBe(before);
});

test("decisions: only the list's divider takes the keyboard; the sidebar's grip stays out of the tab order", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const grip = page.getByTestId("resize-handle").and(page.locator(":not([role=separator])"));
	await expect(grip).toHaveCount(1);
	const sidebar = page.locator('[data-slot="sidebar-gap"]');
	const width = await sidebar.evaluate((element) => element.getBoundingClientRect().width);
	let dividers = 0;
	for (let tabs = 0; tabs < 60; tabs++) {
		await page.keyboard.press("Tab");
		expect(await grip.evaluate((element) => element === document.activeElement)).toBe(false);
		if (await divider(page).evaluate((element) => element === document.activeElement)) dividers++;
	}
	expect(dividers).toBeGreaterThan(0);
	await grip.evaluate((element: HTMLElement) => element.focus());
	await page.keyboard.press("ArrowRight");
	expect(await sidebar.evaluate((element) => element.getBoundingClientRect().width)).toBe(width);
	expect(await grip.locator("[data-resize-line]").evaluate((line) => getComputedStyle(line).opacity)).toBe("0");
});

test("decisions: the List keeps its layout after leaving Needs you", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, -900);
	await hide(page).click();
	await page.getByRole("tab", { name: "List", exact: true }).click();
	const list = page.locator("[data-decision-row]").first();
	await expect(list).toBeVisible();
	await list.click();
	await expect(panel(page)).toBeVisible();
	for (const name of ["Hide decision list", "Show decision list"]) await expect(page.getByRole("button", { name })).toHaveCount(0);
	await expect(divider(page)).toHaveCount(0);
	const listShare = await list.evaluate((row) => {
		const pane = row.closest("section")!;
		return pane.getBoundingClientRect().width / pane.parentElement!.getBoundingClientRect().width;
	});
	expect(listShare).toBeCloseTo(0.4, 2);
	await expect(page.getByRole("tab", { name: "Board", exact: true })).toHaveCount(0);
});

test("decisions: the width comes back when the sidebar closes, without a window resize @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await drag(page, 1_000);
	const wide = await paneWidth(page);
	await page.setViewportSize({ width: 1100, height: 900 });
	// Loaded with too little room, the list opens narrower than it was dragged.
	await page.reload();
	await isOpen(page, 2);
	const cramped = await splitWidth(page);
	await expectPane(page, cramped * 0.55);
	for (const hidden of [false, true]) {
		// The same when the list is away while the room appears.
		if (hidden) await hide(page).click();
		await page.keyboard.press("ControlOrMeta+b");
		await expect.poll(() => splitWidth(page)).toBeGreaterThan(cramped + 100);
		if (hidden) await show(page).click();
		await expectPane(page, Math.min(wide, await splitWidth(page) * 0.55));
		await page.keyboard.press("ControlOrMeta+b");
		await expect.poll(() => splitWidth(page)).toBe(cramped);
		await page.reload();
		await isOpen(page, 2);
		await expectPane(page, cramped * 0.55);
	}
});

test("decisions: hiding the list keeps focus on the button after the window was narrow for a while @P0", async ({ page }) => {
	await openQueue(page, few());
	await openButton(page, 1).focus();
	await page.setViewportSize({ width: 620, height: 900 });
	await expect.poll(() => splitWidth(page)).toBeLessThan(620);
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect.poll(() => splitWidth(page)).toBeGreaterThan(760);
	await followLink(page, 2);
	await isOpen(page, 2);
	await hide(page).focus();
	await page.keyboard.press("Enter");
	await expectPane(page, STRIP);
	await expect(show(page)).toBeFocused();
});

test("decisions: a dragged width this computer cannot save lasts until the app is closed @P0", async ({ page }) => {
	await page.addInitScript(() => {
		const { setItem, removeItem } = Storage.prototype;
		const refuse = (key: string) => { if (key.startsWith("ao.decisions.needs-list")) throw new DOMException("full", "QuotaExceededError"); };
		Storage.prototype.setItem = function (key, value) { refuse(key); setItem.call(this, key, value); };
		Storage.prototype.removeItem = function (key) { refuse(key); removeItem.call(this, key); };
	});
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const start = await splitWidth(page) * 0.4;
	await drag(page, -100);
	await leaveAndReturn(page);
	await expectPane(page, start - 100);
	// So does putting it back to 40%.
	await divider(page).dblclick();
	await leaveAndReturn(page);
	await expectPane(page, start);
});

test("decisions: the divider works, without an error, when this computer cannot read the saved width @P0", async ({ page }) => {
	const errors: string[] = [];
	page.on("pageerror", (error) => errors.push(error.message));
	await page.addInitScript(() => {
		localStorage.setItem("ao.decisions.needs-list-width.v1", "300");
		const { getItem } = Storage.prototype;
		Storage.prototype.getItem = function (key) {
			if (key.startsWith("ao.decisions.needs-list")) throw new DOMException("denied", "SecurityError");
			return getItem.call(this, key);
		};
	});
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	const start = await splitWidth(page) * 0.4;
	await expectPane(page, start);
	await drag(page, -100);
	await expectPane(page, start - 100);
	await leaveAndReturn(page);
	await expectPane(page, start - 100);
	await hide(page).click();
	await expectPane(page, STRIP);
	await show(page).click();
	await expectPane(page, start - 100);
	expect(errors).toEqual([]);
});

test("decisions: with the list hidden, a failed refresh says so above the request and can be retried @P0", async ({ page }) => {
	await openQueue(page, few(), { path: OPEN_Q2 });
	await isOpen(page, 2);
	await hide(page).click();
	await expectPane(page, STRIP);
	const failing = (url: URL) => url.pathname.endsWith("/decisions/board");
	await page.route(failing, (route) => route.fulfill({ status: 500, json: { error: "internal", code: "DECISION_BOARD_FAILED", message: "Unable to load decisions", requestId: "req-42" } }));
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_updated", { callId: "Q2" }));
	const error = split(page).getByRole("alert");
	await expect(error).toBeVisible();
	await expect(error).toContainText("Unable to load decisions");
	const [message, request] = [(await error.boundingBox())!, (await panel(page).boundingBox())!];
	expect(message.y + message.height).toBeLessThanOrEqual(request.y);
	await isOpen(page, 2);

	// Shown, the list says it itself: once, not twice.
	await show(page).click();
	await expect(error).toHaveCount(1);
	await expect(split(page).locator("> main").getByRole("alert")).toBeVisible();
	await hide(page).click();
	await expect(error).toHaveCount(1);

	await page.unroute(failing);
	await error.getByRole("button", { name: "Retry" }).click();
	await expect(error).toHaveCount(0);
});
