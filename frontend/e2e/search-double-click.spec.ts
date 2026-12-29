import { expect, test, type Locator, type Page } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "reading-list";
const sessionId = "reading-list-worker";
const home = `/#/projects/${projectId}`;
const time = "2026-03-04T10:00:00Z";
// More swarms than Search shows, and enough to fill the Swarms page at any width.
const swarms = Array.from({ length: 24 }, (_, index) => ({
	id: `size${index}`, projectId, clientMessageId: `ao-size-${index}`, recipientSessionId: sessionId, sentToSessionId: sessionId,
	goal: `Check size ${index} of the covers.`, requestedAt: time, endedAt: time, state: "done", workers: [],
}));

type Spot = { x: number; y: number };
type Box = Spot & { width: number; height: number };

const search = (page: Page) => page.getByRole("dialog").getByRole("combobox");
const option = (page: Page, name: string | RegExp) => page.getByRole("dialog").getByRole("option", { name });
const at = (page: Page, hash: string) => expect(page).toHaveURL((url) => url.hash === hash);

async function openApp(page: Page, width: number) {
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [
			{ id: sessionId, provider: "codex", title: "Long titles", mode: "tui" },
			// Enough that their list in Search lies under the row that opens it.
			...["Short", "Old", "New", "Plain", "Missing", "Double"].map((kind) => ({ id: `reading-list-${kind.toLowerCase()}`, provider: "codex", title: `${kind} titles`, mode: "tui" as const })),
		],
	});
	await page.route("**/api/v1/swarms**", async (route) => {
		const { pathname, searchParams } = new URL(route.request().url());
		const state = searchParams.get("state");
		const typed = (searchParams.get("q") ?? "").toLowerCase();
		const found = swarms.filter((each) => (!state || each.state === state) && each.goal.toLowerCase().includes(typed));
		await route.fulfill({ json: pathname === "/api/v1/swarms" ? { swarms: found, total: found.length } : { swarm: swarms.find(({ id }) => pathname.endsWith(`/${id}`)) } });
	});
	await page.goto(home);
	await expect(page.getByRole("button", { name: /^Search/ }).first()).toBeVisible({ timeout: 15_000 });
	// Narrowed once loaded: the sidebar with its Search button folds away.
	await page.setViewportSize({ width, height: 800 });
}

async function findRow(page: Page, words: string, name: string | RegExp) {
	await page.keyboard.press("ControlOrMeta+k");
	await expect(search(page)).toBeFocused();
	await page.keyboard.type(words);
	const row = option(page, name);
	await expect(row).toBeVisible();
	// Later answers can still push it down.
	let last = "";
	await expect(async () => {
		const now = JSON.stringify(await row.boundingBox());
		const settled = now === last;
		last = now;
		expect(settled).toBe(true);
	}).toPass({ intervals: [400] });
	await expect(row).not.toHaveAttribute("aria-disabled", "true");
	return row;
}

const middle = (box: Box): Spot => ({ x: box.x + box.width / 2, y: box.y + box.height / 2 });

/** The middle of what two boxes share. */
function shared(a: Box, b: Box): Spot {
	const x = Math.max(a.x, b.x);
	const y = Math.max(a.y, b.y);
	const width = Math.min(a.x + a.width, b.x + b.width) - x;
	const height = Math.min(a.y + a.height, b.y + b.height) - y;
	expect(Math.min(width, height), "the row and what comes up under it share a spot").toBeGreaterThan(2);
	return middle({ x, y, width, height });
}

/** One press of the mouse where it stands; the second of a double-click has a count of 2. */
async function press(page: Page, clickCount = 1) {
	await page.mouse.down({ clickCount });
	await page.mouse.up({ clickCount });
}

/** The first press of a double-click, then the wait before its second. */
async function firstPress(page: Page, { x, y }: Spot) {
	await page.mouse.move(x, y);
	await press(page);
	await page.waitForTimeout(180);
}

/** Where a row and a control of the page it opens lie over each other, found by opening it once. */
async function spotOver(page: Page, row: Locator, control: Locator): Promise<Spot> {
	const rowBox = (await row.boundingBox())!;
	await row.click();
	await expect(control).toBeVisible();
	const spot = shared(rowBox, (await control.boundingBox())!);
	await page.goto(home);
	await expect(page.getByRole("main")).toBeVisible();
	return spot;
}

const isUnder = (control: Locator, spot: Spot) => control.evaluate((node, { x, y }) => node.contains(document.elementFromPoint(x, y)), spot);

for (const width of [1280, 390]) {
	test(`renderer: a double-click on "Search all swarms" at ${width} px opens that page and no swarm low on it @P0`, async ({ page }) => {
		await openApp(page, width);
		const spot = middle((await (await findRow(page, "size", "Search all swarms")).boundingBox())!);
		await firstPress(page, spot);
		const under = page.getByRole("main").locator("[data-swarm]").filter({ visible: true });
		await expect.poll(() => under.evaluateAll((rows, { x, y }) => rows.some((row) => row.contains(document.elementFromPoint(x, y))), spot), { intervals: [20] }).toBe(true);
		await press(page, 2);

		await page.waitForTimeout(300);
		await at(page, "#/swarms");
		await expect(page.getByRole("searchbox", { name: "Find a swarm" })).toBeFocused();

		// A new click in the same place opens the swarm there.
		await page.waitForTimeout(600);
		await press(page);
		await expect(page).toHaveURL((url) => url.hash.startsWith("#/swarms/size"));
	});

	test(`renderer: a double-click on a swarm in Search at ${width} px opens its page and nothing high on it @P0`, async ({ page }) => {
		await openApp(page, width);
		const chat = page.getByRole("main").getByRole("button", { name: "Open chat" }).first();
		const spot = await spotOver(page, await findRow(page, "size 3", /Check size 3 /), chat);
		await findRow(page, "size 3", /Check size 3 /);
		await firstPress(page, spot);
		await expect(chat).toBeVisible();
	expect(await isUnder(chat, spot)).toBe(true);
		await press(page, 2);

		await page.waitForTimeout(300);
		await at(page, "#/swarms/size3");
		await expect(page.getByRole("heading", { name: "Check size 3 of the covers." })).toBeVisible();
	});

	test(`renderer: a double-click on Settings or New project in Search at ${width} px leaves it open @P0`, async ({ page }) => {
		await openApp(page, width);
		await firstPress(page, middle((await (await findRow(page, "new project", "New project")).boundingBox())!));
		await press(page, 2);
		await page.waitForTimeout(300);
		await expect(page.getByRole("dialog", { name: "New project" })).toBeVisible();
		await page.keyboard.press("Escape");
		await expect(page.getByRole("dialog")).toHaveCount(0);

		await firstPress(page, middle((await (await findRow(page, "settings", /^Settings/)).boundingBox())!));
		await press(page, 2);
		await page.waitForTimeout(300);
		await expect(page.getByRole("heading", { name: "General" })).toBeVisible();
	});

	test(`renderer: a double-click on Go to session in Search at ${width} px lists the sessions, and a slower click picks one @P0`, async ({ page }) => {
		await openApp(page, width);
		const spot = middle((await (await findRow(page, "go to session", /^Go to session/)).boundingBox())!);
		await firstPress(page, spot);
		const listed = option(page, /titles/);
		await expect(listed).toHaveCount(7);
		expect(await listed.evaluateAll((rows, { x, y }) => rows.some((row) => row.contains(document.elementFromPoint(x, y))), spot)).toBe(true);
		await press(page, 2);

		await page.waitForTimeout(600);
		await at(page, home.slice(1));
		await expect(listed).toHaveCount(7);
		await press(page);
		await expect(page).toHaveURL((url) => url.hash.includes("/sessions/reading-list-"));
	});
}

test("renderer: right after Go to session, a click on another row and Enter each pick a session @P0", async ({ page }) => {
	await openApp(page, 1280);
	await (await findRow(page, "go to session", /^Go to session/)).click();
	await option(page, /Long titles/).hover({ position: { x: 20, y: 5 } });
	await press(page);
	await at(page, `#/projects/${projectId}/sessions/${sessionId}`);

	await page.goto(home);
	await findRow(page, "go to session", /^Go to session/);
	await page.keyboard.press("Enter");
	await expect(option(page, /titles/)).toHaveCount(7);
	await page.keyboard.press("ArrowDown");
	await page.keyboard.press("Enter");
	await expect(page).toHaveURL((url) => url.hash.includes("/sessions/reading-list-"));
});

test("renderer: after a page opened from Search, a click elsewhere works at once and double-clicks select words @P0", async ({ page }) => {
	await openApp(page, 1280);
	const row = await findRow(page, "size", "Search all swarms");
	await row.click();
	const find = page.getByRole("searchbox", { name: "Find a swarm" });
	const box = (await find.boundingBox())!;
	await page.mouse.move(box.x + 40, box.y + box.height / 2);
	const selected = () => find.evaluate((input: HTMLInputElement) => input.value.slice(input.selectionStart ?? 0, input.selectionEnd ?? 0));
	await press(page);
	await press(page, 2);
	expect(await selected()).toBe("size");

	// The same on the spot of the row that was picked, once that double-click is over.
	await page.goto(home);
	const spot = middle((await (await findRow(page, "size", "Search all swarms")).boundingBox())!);
	await page.evaluate(({ x, y }) => {
		const text = document.body.appendChild(document.createElement("p"));
		text.textContent = "Covers";
		text.style.cssText = `position:fixed;left:${x - 20}px;top:${y - 12}px;margin:0;font-size:20px;line-height:24px;user-select:text;z-index:10`;
	}, spot);
	const picked = () => page.evaluate(() => getSelection()?.toString() ?? "");
	await firstPress(page, spot);
	await press(page, 2);
	expect(await picked()).toBe("");
	await page.waitForTimeout(600);
	await press(page);
	await press(page, 2);
	expect(await picked()).toBe("Covers");
});

test("renderer: a double-click in Search presses nothing in a framed page, which answers again afterwards @P0", async ({ page }) => {
	await openApp(page, 1280);
	await page.evaluate(() => {
		const frame = document.body.appendChild(document.createElement("iframe"));
		frame.style.cssText = "position:fixed;inset:0;width:100vw;height:100vh;border:0";
		frame.srcdoc = "<button style='position:fixed;inset:0;width:100%;height:100%' onclick='this.textContent=\"Pressed\"'>Framed</button>";
	});
	const framed = page.frameLocator("iframe[srcdoc]").getByRole("button");
	await expect(framed).toHaveText("Framed");
	await firstPress(page, middle((await (await findRow(page, "size", "Search all swarms")).boundingBox())!));
	await press(page, 2);
	await page.waitForTimeout(600);
	await expect(framed).toHaveText("Framed");
	await press(page);
	await expect(framed).toHaveText("Pressed");
});
