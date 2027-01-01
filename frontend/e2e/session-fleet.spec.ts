import { expect, test, type Locator, type Page, type TestInfo } from "@playwright/test";
import { showNewSidebar, startInNewFolder } from "./support/new-task-goal";
import { installFakeAgent, installFakeBridge } from "./support/fake-bridge";
import { installSessionGoals } from "./support/session-goals";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";

test("resizing a focused goal keeps Escape in Fleet details @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await installFakeBridge(page);
	await page.goto("/#/projects/ao-demo");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	const card = page.getByRole("treeitem", { name: /^Wait for CI on project settings copy, Worker/ });
	await card.click();
	const details = page.getByRole("group", { name: "Selected session" });
	const goal = details.getByText(/^Rewrite the project settings copy/);
	await details.getByRole("button", { name: "Show more" }).focus();
	await page.keyboard.press("Enter");
	await expect(details.getByRole("button", { name: "Show less" })).toBeFocused();
	await page.setViewportSize({ width: 900, height: 900 });
	await expect(details.getByRole("button", { name: "Show less" })).toHaveCount(0);
	await expect(goal).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(details).toHaveCount(0);
	await expect(card).toBeFocused();
});

// Renderer evidence with synthetic data, not proof of live fleet relationships.
test("project fleet shows hierarchy and a session's work @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeBridge(page);
	await page.goto("/#/projects/ao-demo");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	await expect(page.getByRole("region", { name: "Session fleet" })).toBeVisible();
	await expect(page.getByText("Preview data · Synthetic sessions, not the live fleet.")).toBeVisible();
	// The project tab is the shared fleet canvas, scoped to this project and starting at its machine.
	await expect(page.getByRole("treeitem", { name: /^This computer/ })).toHaveAttribute("aria-level", "1");
	await page.getByRole("treeitem", { name: /^Build screenshot-ready dashboard data, Manager/ }).click();
	// A picked session's details open in a panel beside the canvas, not inside it.
	const panel = page.getByRole("complementary", { name: "Session details" });
	const details = panel.getByRole("group", { name: "Selected session" });
	await expect(details.getByRole("button", { name: "Open session" })).toBeVisible();
	await expect(page.getByRole("tree", { name: "Session hierarchy" }).getByRole("group", { name: "Selected session" })).toHaveCount(0);
	// Reports and messages are read in the session, not listed in Fleet.
	await expect(details.getByText("Communication")).toHaveCount(0);
	await page.screenshot({ path: testInfo.outputPath("fleet-dark.png"), fullPage: true });
	await page.getByRole("button", { name: "Collapse Build screenshot-ready dashboard data" }).click();
	await expect(page.getByRole("treeitem", { name: /^Resolve reviewer feedback on terminal polish, Worker/ })).toHaveCount(0);
	await page.getByRole("button", { name: "Expand Build screenshot-ready dashboard data" }).click();
	await page.getByRole("treeitem", { name: /^Resolve reviewer feedback on terminal polish, Worker/ }).click();
	// Picking another session swaps what the one panel shows.
	await expect(page.getByRole("group", { name: "Selected session" })).toHaveCount(1);
	await expect(details.getByText(/CI:/)).toBeVisible();
	// Search and the status filters live in the map's menu; the Board keeps its own field.
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const rowCount = await tree.getByRole("treeitem").count();
	await expect(page.getByRole("searchbox")).toHaveCount(0);
	const menu = page.getByRole("menu", { name: "Fleet options" });
	// Empty map space, by pointer.
	await tree.click({ button: "right", position: { x: 12, y: 12 } });
	await expect(menu).toBeVisible();
	await expect(menu.getByText("Needs you")).toHaveCount(0);
	await page.screenshot({ path: testInfo.outputPath("fleet-menu.png") });
	await menu.getByRole("menuitem", { name: /^Search fleet/ }).click();
	const search = page.getByRole("searchbox", { name: "Search fleet" });
	await expect(search).toBeFocused();
	await expect(page.getByRole("searchbox")).toHaveCount(1);
	await search.fill("reviewer feedback");
	// The match stays with the cards that lead to it.
	await expect(tree.getByRole("treeitem")).toHaveCount(4);
	await expect(page.getByRole("treeitem", { name: /^Build screenshot-ready dashboard data, Manager/ })).toBeVisible();
	await expect(details.getByText(/CI:/)).toBeVisible();

	// The same menu from a card, by keyboard. A status that matches nothing says so.
	const card = page.getByRole("treeitem", { name: /^Resolve reviewer feedback on terminal polish, Worker/ });
	await card.focus();
	await page.keyboard.press("Shift+F10");
	await expect(menu.getByRole("menuitem", { name: /^Archive session/ })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	await expect(card).toBeFocused();
	await page.keyboard.press("Shift+F10");
	await page.keyboard.press("ArrowDown");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("ArrowDown");
	await expect(menu.getByRole("menuitem", { name: /^Statuses/ })).toBeFocused();
	await page.keyboard.press("ArrowRight");
	await expect(page.getByRole("menuitemradio", { name: /^All/ })).toBeFocused();
	const working = page.getByRole("menuitemradio", { name: /^Working/ });
	await working.focus();
	await page.keyboard.press("Enter");
	await expect(page.getByRole("heading", { name: "No matches" })).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("fleet-empty.png") });
	await page.getByRole("button", { name: "Clear Working filter" }).click();
	await expect(tree.getByRole("treeitem")).toHaveCount(4);
	await page.getByRole("button", { name: "Close search" }).click();
	await expect(tree.getByRole("treeitem")).toHaveCount(rowCount);
	await expect(page.getByRole("searchbox")).toHaveCount(0);

	// Opening the menu on a branch's fold control leaves the branch open.
	const fold = page.getByRole("button", { name: "Collapse Build screenshot-ready dashboard data" });
	await fold.click({ button: "right" });
	await expect(menu).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	await expect(page.getByRole("treeitem", { name: /^Build screenshot-ready dashboard data, Manager/ })).toHaveAttribute("aria-expanded", "true");
	await expect(fold).toBeVisible();

	// By status lists the same sessions under their state, with who each reports to.
	await tree.click({ button: "right", position: { x: 12, y: 12 } });
	await menu.getByRole("menuitem", { name: /^Group sessions/ }).click();
	await page.getByRole("menuitemradio", { name: /^By status/ }).click();
	await expect(page.getByRole("heading", { name: /^Needs you · \d+/ })).toBeVisible();
	await expect(page.getByRole("button", { name: /, Reports to Build screenshot-ready dashboard data, / }).first()).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("fleet-by-status.png") });
	const entry = page.getByRole("button", { name: /^Resolve reviewer feedback on terminal polish/ });
	await expect(entry).toHaveAttribute("aria-pressed", "true");
	await entry.focus();
	await page.keyboard.press("Shift+F10");
	await expect(menu).toBeVisible();
	await menu.getByRole("menuitem", { name: /^Group sessions/ }).click();
	await page.getByRole("menuitemradio", { name: /^By manager/ }).click();
	await expect(tree.getByRole("treeitem")).toHaveCount(rowCount);

	await page.setViewportSize({ width: 640, height: 900 });
	await page.emulateMedia({ colorScheme: "light" });
	await expect(page.getByRole("button", { name: "Reply" })).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("fleet-narrow.png"), fullPage: true });
	// The menu and its submenu stay inside a narrow window.
	await panel.getByRole("button", { name: "Close details" }).click();
	await tree.click({ button: "right", position: { x: 600, y: 600 } });
	await menu.getByRole("menuitem", { name: /^Statuses/ }).click();
	const submenu = page.getByRole("menu").filter({ has: page.getByRole("menuitemradio", { name: /^All/ }) });
	await expect(submenu).toBeVisible();
	for (const surface of [menu, submenu]) {
		await expect.poll(async () => {
			const box = await surface.boundingBox();
			return box !== null && box.x >= 0 && box.y >= 0 && box.x + box.width <= 640 && box.y + box.height <= 900;
		}).toBe(true);
	}
	await page.screenshot({ path: testInfo.outputPath("fleet-narrow-menu.png") });
	await page.keyboard.press("Escape");
	await page.getByRole("treeitem", { name: /^Resolve reviewer feedback on terminal polish, Worker/ }).click();
	await page.getByRole("button", { name: "Reply" }).click();
	await expect(page).toHaveURL(/sessions\/demo-needs-input/);
});

test("a session's goal, time left and verification show in its Fleet details @T0", async ({ page }) => {
	await page.clock.setFixedTime(new Date("2026-11-20T15:00:00Z"));
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeBridge(page);
	await page.goto("/#/projects/ao-demo");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	const panel = page.getByRole("complementary", { name: "Session details" });
	const details = panel.getByRole("group", { name: "Selected session" });
	const headings = details.getByRole("heading", { level: 3 });
	const noSidewaysScroll = () => expect.poll(() => panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);

	// A goal that fits has no button.
	await page.getByRole("treeitem", { name: /^Merge README screenshot asset update, Worker/ }).click();
	await expect(headings).toHaveText(["Goal", "Verification", "Work"]);
	await expect(details.getByText("Replace the README screenshots with the current app.")).toBeVisible();
	await expect(details.getByText("2h left", { exact: true })).toBeVisible();
	await expect(details.getByText("Verified", { exact: true })).toBeVisible();
	await expect(details.getByRole("button", { name: /^Show (more|less)$/ })).toHaveCount(0);
	await noSidewaysScroll();

	// A longer one is really cut to three lines, and opens and closes from the keyboard.
	const longGoal = page.getByRole("treeitem", { name: /^Wait for CI on project settings copy, Worker/ });
	await longGoal.click();
	const goal = details.getByText(/^Rewrite the project settings copy/);
	const lines = () => goal.evaluate((element) => Math.round(element.clientHeight / parseFloat(getComputedStyle(element).lineHeight)));
	await expect(details.getByText("45m left", { exact: true })).toBeVisible();
	await expect(details.getByText("Unverified", { exact: true })).toBeVisible();
	expect(await lines()).toBe(3);
	expect(await goal.evaluate((element) => element.scrollHeight > element.clientHeight + 1)).toBe(true);
	await details.getByRole("button", { name: "Show more" }).focus();
	await page.keyboard.press("Enter");
	const showLess = details.getByRole("button", { name: "Show less" });
	await expect(showLess).toBeFocused();
	await expect(showLess).toHaveAttribute("aria-expanded", "true");
	expect(await lines()).toBeGreaterThan(3);
	await noSidewaysScroll();
	await page.keyboard.press("Enter");
	await expect(details.getByRole("button", { name: "Show more" })).toHaveAttribute("aria-expanded", "false");
	expect(await lines()).toBe(3);

	// Opened, then another session picked and this one again: closed.
	await page.keyboard.press("Enter");
	await expect(showLess).toBeVisible();
	await page.getByRole("treeitem", { name: /^Merge README screenshot asset update, Worker/ }).click();
	await longGoal.click();
	await expect(details.getByRole("button", { name: "Show more" })).toBeVisible();

	// A session with neither shows only its work, as before.
	await page.getByRole("treeitem", { name: /^Build screenshot-ready dashboard data, Manager/ }).click();
	await expect(headings).toHaveText(["Work"]);

	// In a narrow window the panel covers the canvas: still no sideways scroll, even for one long word.
	await longGoal.click();
	await page.setViewportSize({ width: 640, height: 900 });
	await expect(goal).toBeVisible();
	await noSidewaysScroll();
	const longWord = "unbroken".repeat(60);
	await goal.evaluate((element, word) => { element.textContent = word; }, longWord);
	await noSidewaysScroll();
	expect(await details.getByText(longWord).evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
});

test("a stack keeps its state dot when Fleet is zoomed out to tiles @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	// Sessions in one state with nothing under them pile into one stack from five up.
	await installFakeAgent(page, {
		workers: Array.from({ length: 5 }, (_, index) => ({ id: `piled-${index}`, title: `Piled worker ${index + 1}` })),
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const stack = tree.getByRole("treeitem", { name: /^\d+ Working$/ });
	const dot = stack.locator(".fleet-canvas-mark");
	await expect(stack).toBeVisible();
	const colour = await dot.evaluate((element) => getComputedStyle(element).backgroundColor);
	expect(colour).not.toBe("rgba(0, 0, 0, 0)");

	const zoomOut = page.getByRole("button", { name: "Zoom out" });
	for (let step = 0; step < 8 && (await tree.getAttribute("data-tiles")) === null; step += 1) await zoomOut.click();
	await expect(tree).toHaveAttribute("data-tiles", "");
	// A tile hides the stack's label, so the dot is all that still says its state.
	await expect(stack.getByText(/^\d+ Working$/)).toBeHidden();
	await expect(dot).toHaveCSS("background-color", colour);
	// One dot stands for many sessions, so it is drawn at least as large as a single card's icon.
	const icon = tree.getByRole("treeitem", { name: /^This computer/ }).locator("svg").first();
	const [dotBox, iconBox] = [await dot.boundingBox(), await icon.boundingBox()];
	expect(dotBox!.width).toBeGreaterThanOrEqual(iconBox!.width);
});

test("Fleet stylesheet draws the tree, connectors and open tray at their geometry @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, {
		workers: Array.from({ length: 5 }, (_, index) => ({ id: `geometry-${index}`, title: `Geometry worker ${index + 1}` })),
	});
	await page.goto("/#/fleet");
	const canvas = page.getByRole("tree", { name: "Session hierarchy" });
	await canvas.getByRole("treeitem", { name: /^\d+ Working$/ }).click();
	const tray = canvas.locator(".fleet-canvas-tray");
	await expect(tray).toHaveCount(1);
	const geometry = await canvas.evaluate((surface) => {
		const tree = surface.querySelector<HTMLElement>(".fleet-canvas-tree")!;
		const connector = surface.querySelector<SVGSVGElement>(".fleet-canvas-connectors")!;
		const tray = surface.querySelector<HTMLElement>(".fleet-canvas-tray")!;
		for (const [element, properties] of [
			[surface as HTMLElement, { "--fleet-pan-x": "67px", "--fleet-pan-y": "79px", "--fleet-zoom": "0.75" }],
			[tree, { "--fleet-width": "640px", "--fleet-height": "480px" }],
			[connector, { "--fleet-left": "41px", "--fleet-top": "53px" }],
			[tray, { "--fleet-left": "83px", "--fleet-top": "97px", "--fleet-width": "211px", "--fleet-height": "143px" }],
		] as const) for (const [name, value] of Object.entries(properties)) element.style.setProperty(name, value);
		const origin = surface.getBoundingClientRect();
		return [tree, connector, tray].map((element) => {
			const rect = element.getBoundingClientRect();
			return { x: rect.left - origin.left, y: rect.top - origin.top, width: rect.width, height: rect.height };
		});
	});
	for (const [actual, expected] of [
		[geometry[0], { x: 67, y: 79, width: 480, height: 360 }],
		[geometry[1], { x: 67 + 0.75 * 41, y: 79 + 0.75 * 53 }],
		[geometry[2], { x: 67 + 0.75 * 83, y: 79 + 0.75 * 97, width: 0.75 * 211, height: 0.75 * 143 }],
	] as const) {
		for (const [key, value] of Object.entries(expected)) expect(actual[key as keyof typeof actual]).toBeCloseTo(value, 1);
	}
});

for (const colorScheme of ["light", "dark"] as const) {
	test(`the picked card's path is drawn in its own blue, and Focus team has its own row, ${colorScheme} @T0`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await page.emulateMedia({ reducedMotion: "reduce", colorScheme });
		await installFakeAgent(page, {
			workers: [
				{ id: "path", title: "Path manager", parentSessionId: "fake-proj-orchestrator" },
				...Array.from({ length: 3 }, (_, index) => ({ id: `path-${index}`, title: `Path worker ${index + 1}`, parentSessionId: "path" })),
			],
		});
		await page.goto("/#/fleet");
		const canvas = page.getByRole("tree", { name: "Session hierarchy" });
		const picked = canvas.getByRole("treeitem", { name: /^Path worker 2/ });
		await picked.click();
		await expect(picked).toHaveAttribute("aria-selected", "true");
		const edge = await picked.evaluate((card) => getComputedStyle(card).borderTopColor);
		const path = canvas.locator(".fleet-canvas-line-strong path").first();
		await expect(path).toHaveCSS("stroke", edge);
		await expect(canvas.locator(".fleet-canvas-line path").first()).not.toHaveCSS("stroke", edge);

		// Focus team takes a row of its own under the main button.
		const details = page.getByRole("group", { name: "Selected session" });
		const [open, team, block] = await Promise.all([
			details.getByRole("button", { name: "Open session" }).boundingBox(),
			details.getByRole("button", { name: "Focus team" }).boundingBox(),
			details.getByRole("heading", { level: 2 }).boundingBox(),
		]);
		expect(team!.y).toBeGreaterThanOrEqual(open!.y + open!.height);
		expect(team!.width).toBeCloseTo(block!.width, 0);
	});
}

for (const grouping of ["map", "status list"] as const) {
	test(`Escape steps from the details back to the whole fleet on the ${grouping} @T0`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 720 });
		await page.emulateMedia({ reducedMotion: "reduce" });
		const asking = { status: "needs_input", activity: "waiting_input" as const };
		const team = (id: string, title: string) => [
			{ id, title, parentSessionId: "fake-proj-orchestrator" },
			...Array.from({ length: 4 }, (_, index) => ({ id: `${id}-${index}`, title: `${title} worker ${index + 1}`, parentSessionId: id, ...(index < 2 ? asking : {}) })),
		];
		await installFakeAgent(page, { workers: [...team("north", "North"), ...team("south", "South")] });
		await page.goto("/#/fleet");
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const menu = page.getByRole("menu", { name: "Fleet options" });
		const choose = async (submenu: RegExp, choice: RegExp) => {
			await page.keyboard.press("Shift+F10");
			await menu.getByRole("menuitem", { name: submenu }).press("ArrowRight");
			await page.getByRole("menuitemradio", { name: choice }).press("Enter");
			await expect(page.getByRole("menu")).toHaveCount(0);
			// The page takes the keyboard back a moment after the menu is gone.
			await expect(page.locator("body")).not.toBeFocused();
		};
		const worker = grouping === "map"
			? tree.getByRole("treeitem", { name: /^South worker 2,/ })
			: page.getByRole("button", { name: /^South worker 2\b/ });
		await tree.getByRole("treeitem", { name: /^South worker 2,/ }).focus();
		if (grouping === "status list") await choose(/^Group sessions/, /^By status/);
		await choose(/^Focus a team/, /^South/);
		await choose(/^Statuses/, /^Needs you/);
		await expect(page.getByText("2 of 5 sessions").first()).toBeVisible();
		await worker.focus();
		await page.keyboard.press("Space");
		const details = page.getByRole("complementary", { name: "Session details" });
		await expect(details).toBeVisible();

		for (const gone of [details, page.getByRole("button", { name: "Clear Needs you filter" }), page.getByRole("button", { name: "All teams" })]) {
			await expect(gone).toHaveCount(1);
			await page.keyboard.press("Escape");
			await expect(gone).toHaveCount(0);
			await expect(worker).toBeFocused();
			await expect(worker).toBeInViewport({ ratio: 1 });
		}
	});
}

test("Escape steps back right after the empty map is dragged or clicked @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { workers: [
		{ id: "north", title: "North", parentSessionId: "fake-proj-orchestrator" },
		{ id: "north-1", title: "North worker 1", parentSessionId: "north", status: "needs_input", activity: "waiting_input" as const },
		{ id: "north-2", title: "North worker 2", parentSessionId: "north" },
	] });
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const worker = tree.getByRole("treeitem", { name: /^North worker 1,/ });
	const details = page.getByRole("complementary", { name: "Session details" });
	const filter = page.getByRole("button", { name: "Clear Needs you filter" });
	const strongLines = tree.locator(".fleet-canvas-line-strong");
	const pressEmptyMap = async (right: number) => {
		const map = (await tree.boundingBox())!;
		const pan = () => tree.evaluate((surface) => parseFloat(surface.style.getPropertyValue("--fleet-pan-x")));
		const before = await pan();
		await page.mouse.move(map.x + 12, map.y + map.height - 60);
		await page.mouse.down();
		if (right) await page.mouse.move(map.x + 12 + right, map.y + map.height - 60, { steps: 4 });
		await page.mouse.up();
		await expect.poll(async () => Math.round(await pan() - before)).toBe(right);
	};

	await pressEmptyMap(40);
	await expect(strongLines).toHaveCount(0);
	await expect(tree).toHaveCSS("outline-style", "none");
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await page.getByRole("menuitem", { name: /^Statuses/ }).click();
	await page.getByRole("menuitemradio", { name: /^Needs you/ }).click();
	await expect(page.getByRole("menu")).toHaveCount(0);
	// The menu gives the keyboard to a card, not back to the bare map.
	await expect(tree.locator('[role="treeitem"]:focus')).toHaveCount(1);

	for (const right of [40, 0]) {
		await worker.click();
		await expect(details).toBeVisible();
		await pressEmptyMap(right);
		await expect(details).toBeVisible();
		await page.keyboard.press("Escape");
		await expect(details).toHaveCount(0);
		await expect(worker).toBeFocused();
	}
	await pressEmptyMap(40);
	await page.keyboard.press("Escape");
	await expect(filter).toHaveCount(0);
	await expect(worker).toBeFocused();
});

test("Fleet goals preserve list lines, including blank and Windows lines @T0", async ({ page }) => {
	await installSessionGoals(page);
	await page.goto("/#/projects/fake-proj");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	await page.getByRole("button", { name: "Stacks" }).click();
	await page.getByRole("treeitem", { name: /^List goal, Worker/ }).click();
	const details = page.getByRole("group", { name: "Selected session" });
	const goal = details.getByText("One Two Three Four Five Six", { exact: true });
	const lineCount = () => goal.evaluate((element) => Math.round(element.clientHeight / parseFloat(getComputedStyle(element).lineHeight)));
	expect(await lineCount()).toBe(3);
	await details.getByRole("button", { name: "Show more" }).click();
	expect(await lineCount()).toBe(7);
	await page.getByRole("treeitem", { name: /^Short lines, Worker/ }).click();
	await expect(details.getByRole("button", { name: "Show more" })).toBeVisible();
	await page.getByRole("treeitem", { name: /^List goal, Worker/ }).click();
	await expect(details.getByRole("button", { name: "Show more" })).toBeVisible();
});

test("Fleet steps between results and returns the keyboard to a visible card, wide and narrow @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeAgent(page, {
		workers: Array.from({ length: 5 }, (_, index) => ({ id: `stepped-${index}`, title: `Stepped worker ${index + 1}` })),
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const stack = tree.getByRole("treeitem", { name: /^\d+ Working$/ });
	const worker = (number: number) => tree.getByRole("treeitem", { name: new RegExp(`^Stepped worker ${number},`) });
	const panel = page.getByRole("complementary", { name: "Session details" });
	const next = panel.getByRole("button", { name: "Next result" });
	const previous = panel.getByRole("button", { name: "Previous result" });

	// The project's orchestrator is the first of the six results.
	await stack.click();
	await worker(1).click();
	await expect(panel.getByText("2 of 6", { exact: true })).toBeVisible();
	await previous.click();
	await expect(previous).toBeDisabled();
	await next.click();
	await stack.click();
	await expect(worker(1)).toHaveCount(0);
	await next.click();
	await expect(worker(2)).toHaveAttribute("aria-selected", "true");
	await expect(worker(2)).toBeInViewport({ ratio: 1 });

	for (const [width, from] of [[1280, 2], [640, 3]] as const) {
		await page.setViewportSize({ width, height: 900 });
		if (!(await panel.count())) await worker(from).click();
		await next.focus();
		await page.keyboard.press("Enter");
		await expect(panel.getByText(`${from + 2} of 6`, { exact: true })).toBeVisible();
		await expect(next).toBeFocused();
		await expect.poll(() => panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
		await page.screenshot({ path: testInfo.outputPath(`fleet-step-${width}.png`) });
		await page.keyboard.press("Escape");
		await expect(panel).toHaveCount(0);
		await expect(worker(from + 1)).toBeFocused();
		await expect(worker(from + 1)).toBeInViewport({ ratio: 1 });
	}

	await worker(4).click();
	await next.focus();
	await page.keyboard.press("Enter");
	await expect(next).toBeDisabled();
	await expect(panel.getByRole("heading", { level: 2, name: "Stepped worker 5" })).toBeFocused();
	await panel.getByRole("button", { name: "Close details" }).press("Enter");
	await expect(worker(5)).toBeFocused();
	await expect(worker(5)).toBeInViewport({ ratio: 1 });
});

for (const view of ["map", "status list"] as const) {
	test(`Shift+Tab after Next result returns to the selected worker on the ${view} @T0`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
		await installFakeAgent(page, {
			workers: [
				{ id: "asking-lead", title: "Asking lead", parentSessionId: "fake-proj-orchestrator" },
				...waitingWorkers.map((worker) => ({ ...worker, parentSessionId: "asking-lead" })),
			],
		});
		await page.goto("/#/fleet");
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const menu = page.getByRole("menu", { name: "Fleet options" });
		const panel = page.getByRole("complementary", { name: "Session details" });
		const next = panel.getByRole("button", { name: "Next result" });
		const choose = async (submenu: RegExp, name: RegExp | string) => {
			await tree.click({ button: "right", position: { x: 4, y: 4 } });
			await menu.getByRole("menuitem", { name: submenu }).click();
			await page.getByRole("menuitemradio", { name }).click();
			await expect(menu).toHaveCount(0);
		};
		await choose(/^Statuses/, /^Needs you/);
		await tree.getByRole("treeitem", { name: /^Asking worker 1,/ }).click();
		await panel.getByRole("button", { name: "Focus team" }).click();
		if (view === "status list") await choose(/^Group sessions/, "By status");
		// Far enough that the first worker is out of view.
		for (let step = 0; step < 50; step += 1) await next.click();

		const title = (await panel.getByRole("heading", { level: 2 }).textContent())!;
		expect(title).not.toBe("Asking worker 1");
		const card = view === "map"
			? tree.getByRole("treeitem", { name: new RegExp(`^${title},`) })
			: page.getByRole("button", { name: new RegExp(`^${title}\\b`) });
		await expect(card).toBeInViewport({ ratio: 0.999 });
		const before = await card.boundingBox();
		// Back past the panel's other buttons and the map's zoom controls.
		const inView = () => page.evaluate(() => !document.activeElement?.closest("aside") && !document.activeElement?.matches(".fleet-canvas button"));
		do await page.keyboard.press("Shift+Tab"); while (!(await inView()));
		await expect(card).toBeFocused();
		await expect(panel.getByRole("heading", { level: 2, name: title })).toBeVisible();
		expect(await card.boundingBox()).toEqual(before);
		if (view === "status list") return;

		// The list opens at its top, far above this worker, so the keyboard starts on an entry in view.
		await choose(/^Group sessions/, "By status");
		const entry = page.getByRole("listitem").getByRole("button").and(page.locator(":focus"));
		await expect(entry).toBeInViewport({ ratio: 0.999 });
	});
}

test("Team list keeps the manager's row in view above the worker the keyboard reaches, wide and narrow @T0", async ({ page }) => {
	const team = (id: string, title: string, names: string[]) => [
		{ id, title, parentSessionId: "web-app-orchestrator" },
		...names.map((name, index) => ({ id: `${id}-${index}`, title: name, parentSessionId: id })),
	];
	const garden = ["Arrange seed planner", "Tidy watering checklist", "Polish harvest summary", "Sort tool shed list"];
	const kitchen = ["Update recipe cards", "Check pantry counts", "Plan bread rota", "Label spice jars"];
	// Low enough that each team scrolls under its manager.
	await page.setViewportSize({ width: 1280, height: 280 });
	await installFakeAgent(page, {
		projectId: "web-app",
		projectName: "Web app",
		orchestrator: { title: "Fleet lead" },
		workers: [...team("garden", "Garden manager", garden), ...team("kitchen", "Kitchen manager", kitchen)],
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	await expect(tree.getByRole("treeitem", { name: /^Garden manager/ })).toBeVisible();
	await tree.click({ button: "right", position: { x: 12, y: 12 } });
	await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Group sessions/ }).click();
	await page.getByRole("menuitemradio", { name: "Team list" }).click();
	const details = page.getByRole("complementary", { name: "Session details" });
	await expect(details.getByRole("heading", { level: 2 })).toHaveText(garden[0]!);

	const row = (name: string) => page.locator("button[aria-pressed]").filter({ hasText: new RegExp(`^${name}`) });
	const inView = (name: string) => row(name).evaluate((element) => {
		const box = element.getBoundingClientRect();
		return [3, box.height - 3].every((y) => element.contains(document.elementFromPoint(box.left + 20, box.top + y)));
	});
	// Only a manager's row held over its workers has a fill to hide them with.
	const fillOf = (name: string) => row(name).evaluate((element) => getComputedStyle(element.closest("h3")!).backgroundColor);
	expect(await fillOf("Kitchen manager")).toBe("rgba(0, 0, 0, 0)");
	await row("Label spice jars").focus();
	await expect.poll(() => fillOf("Kitchen manager")).not.toBe("rgba(0, 0, 0, 0)");
	for (const [manager, names] of [["Kitchen manager", kitchen.slice(0, -1)], ["Garden manager", garden]] as const) {
		for (const name of [...names].reverse()) {
			await page.keyboard.press("ArrowUp");
			await expect(row(name)).toBeFocused();
			expect(await inView(name), name).toBe(true);
			expect(await inView(manager), `${manager} over ${name}`).toBe(true);
		}
		await page.keyboard.press("ArrowUp");
		await expect(row(manager)).toBeFocused();
	}

	await page.setViewportSize({ width: 700, height: 480 });
	await expect(details).toHaveCount(0);
	await row("Check pantry counts").click();
	const [open, focusTeam] = await Promise.all(["Open session", "Focus team"].map((name) => details.getByRole("button", { name }).boundingBox()));
	expect(focusTeam!.y).toBe(open!.y);
	// Every name stands as far from its arrow, whether it is a button or not. At a line's end there is no name to measure.
	const gaps = await details.getByRole("navigation").evaluate((path) => {
		const boxes = [...path.querySelectorAll("li")].map((step) => step.querySelector("svg, span")!.getBoundingClientRect());
		return boxes.slice(1).flatMap((box, index) => (box.left > boxes[index]!.left ? [Math.round(box.left - boxes[index]!.right)] : []));
	});
	expect(gaps.length).toBeGreaterThan(4);
	expect(new Set(gaps)).toEqual(new Set([8]));
	await details.getByRole("navigation").getByRole("button", { name: "Kitchen manager" }).click();
	await expect(details.getByRole("heading", { level: 2 })).toHaveText("Kitchen manager");
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(700);
	await page.keyboard.press("Escape");
	await expect(row("Kitchen manager")).toBeFocused();
});

test("details over a narrow map hold the keyboard until they close or the map is uncovered @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 960, height: 720 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeAgent(page, {
		workers: [
			{ id: "release", title: "Checkout release", parentSessionId: "fake-proj-orchestrator" },
			...Array.from({ length: 5 }, (_, index) => ({ id: `covered-${index}`, title: `Covered worker ${index + 1}`, parentSessionId: "release" })),
		],
	});
	await page.goto("/#/projects/fake-proj");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	const tree = page.locator('[role="tree"][aria-label="Session hierarchy"]');
	const worker = tree.locator('[role="treeitem"][title="Covered worker 3"]');
	const panel = page.getByRole("complementary", { name: "Session details" });
	const title = panel.getByRole("heading", { level: 2, name: "Covered worker 3" });
	const onMap = () => tree.evaluate((element) => element.contains(document.activeElement));

	await tree.locator("[data-fleet-stack]").click();
	await worker.focus();
	await page.keyboard.press("Space");
	await expect(panel).toHaveCSS("position", "absolute");
	await expect(title).toBeFocused();
	await expect(panel.getByText("Reports to Checkout release", { exact: true })).toBeVisible();
	await page.keyboard.press("ArrowLeft");
	await expect(title).toBeFocused();
	for (const key of ["Tab", "Shift+Tab"]) {
		for (let turn = 0; turn < 8; turn += 1) {
			await page.keyboard.press(key);
			expect(await onMap()).toBe(false);
		}
	}
	await page.screenshot({ path: testInfo.outputPath("details-over-map.png") });
	await title.focus();
	await page.keyboard.press("Escape");
	await expect(panel).toHaveCount(0);
	await expect(worker).toBeFocused();
	await expect(worker).toBeInViewport({ ratio: 1 });

	await page.setViewportSize({ width: 1280, height: 720 });
	await page.keyboard.press("Space");
	await expect(panel).toHaveCSS("position", "static");
	await expect(worker).toBeFocused();
	await page.setViewportSize({ width: 960, height: 720 });
	await expect(title).toBeFocused();
	await page.setViewportSize({ width: 1280, height: 720 });
	await expect(panel).toHaveCSS("position", "static");
	await expect(title).toBeFocused();
	// The stylesheet uncovers the map a moment before the map takes focus again.
	await expect(page.locator("[inert]").filter({ has: tree })).toHaveCount(0);
	await worker.focus();
	await page.keyboard.press("ArrowLeft");
	await expect(tree.locator('[role="treeitem"][title="Covered worker 2"]')).toBeFocused();
});

const panOf = (tree: Locator) => tree.evaluate((element: HTMLElement) => ({
	x: element.style.getPropertyValue("--fleet-pan-x"),
	y: element.style.getPropertyValue("--fleet-pan-y"),
}));

test("closing the menu or search leaves the whole-fleet map where it was panned @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeBridge(page);
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	// The first card is the map's tab stop, the one focus goes back to.
	const first = tree.getByRole("treeitem").first();
	await expect(first).toBeInViewport();
	const panAway = async () => {
		const fitted = await panOf(tree);
		await tree.hover({ position: { x: 500, y: 500 } });
		await page.mouse.wheel(900, 700);
		await expect.poll(() => panOf(tree)).not.toEqual(fitted);
		await expect(first).not.toBeInViewport();
		return panOf(tree);
	};
	const emptySpace = async () => {
		const box = (await tree.boundingBox())!;
		return { x: box.width - 40, y: box.height - 90 };
	};
	const panned = await panAway();

	// Pointer: the menu from empty space, dismissed.
	await tree.click({ button: "right", position: await emptySpace() });
	await expect(menu).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	await expect(first).toBeFocused();
	expect(await panOf(tree)).toEqual(panned);

	// Keyboard: from the focused card, still off screen.
	await page.keyboard.press("Shift+F10");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	await expect(first).toBeFocused();
	expect(await panOf(tree)).toEqual(panned);

	// A submenu, then out of it and out of the menu.
	await page.keyboard.press("Shift+F10");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("ArrowDown");
	await expect(menu.getByRole("menuitem", { name: /^Statuses/ })).toBeFocused();
	await page.keyboard.press("ArrowRight");
	await expect(page.getByRole("menuitemradio", { name: /^All/ })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	await expect(first).toBeFocused();
	expect(await panOf(tree)).toEqual(panned);

	// Search opened and closed without typing.
	await page.keyboard.press("Shift+F10");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("Enter");
	const search = page.getByRole("searchbox", { name: "Search fleet" });
	await expect(search).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(first).toBeFocused();
	expect(await panOf(tree)).toEqual(panned);

	// Arrow keys still bring the card they move to into view.
	await page.keyboard.press("ArrowDown");
	await expect.poll(() => panOf(tree)).not.toEqual(panned);
	await expect(tree.locator('[role="treeitem"]:focus')).toBeInViewport();
});

test("only Search fleet shows an icon in the map's menu, and other menus stay words only @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 800 });
	await installFakeAgent(page, { workers: [{ id: "listed", title: "Listed worker" }] });
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	// A submenu's chevron stands at the end of its row and stays.
	const leadingIcons = (rows: Locator) => rows.locator(".action-menu-item > svg:not(.ml-auto)");
	const shownIcons = (rows: Locator) => leadingIcons(rows).filter({ visible: true });

	await tree.click({ button: "right", position: { x: 12, y: 12 } });
	await expect(menu.getByRole("menuitem", { name: "Search fleet" }).locator("svg")).toBeVisible();
	await expect(shownIcons(menu)).toHaveCount(1);
	await menu.getByRole("menuitem", { name: /^Layout/ }).click();
	const layouts = page.getByRole("menu", { name: /^Layout/ });
	await expect(layouts.getByRole("menuitemradio").first()).toBeVisible();
	await expect(shownIcons(layouts)).toHaveCount(0);
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);

	await tree.getByRole("treeitem", { name: /^Listed worker/ }).click({ button: "right" });
	await expect(shownIcons(menu)).toHaveCount(1);
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);

	await page.getByRole("button", { name: /^Project actions for / }).first().click({ button: "right", force: true });
	const project = page.getByRole("menu");
	await expect(project.getByRole("menuitem", { name: /New task/ })).toBeVisible();
	expect(await leadingIcons(project).count()).toBeGreaterThan(0);
	await expect(shownIcons(project)).toHaveCount(0);
});

const fiveTeams = ([["Delta", 8], ["Echo", 4], ["Foxtrot", 2], ["Golf", 1], ["Hotel", 3]] as const).flatMap(([name, count]) => [
	{ id: name, title: `${name} team`, parentSessionId: "five-orchestrator" },
	...Array.from({ length: count }, (_, index) => ({ id: `${name}-${index}`, title: `${name} worker ${index + 1}`, parentSessionId: name, status: "idle" as const, activity: "idle" as const })),
]);

const fiftyTeams = Array.from({ length: 50 }, (_, team) => [
	{ id: `team-${team}`, title: `Team ${team + 1}`, parentSessionId: "fifty-orchestrator" },
	...Array.from({ length: 4 }, (_, index) => ({ id: `team-${team}-${index}`, title: `Team ${team + 1} worker ${index + 1}`, parentSessionId: `team-${team}`, status: "idle" as const, activity: "idle" as const })),
]).flat();

for (const { name, platform, userAgent } of [
	{ name: "macOS", platform: "MacIntel", userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" },
	{ name: "Linux", platform: "Linux x86_64", userAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" },
]) test.describe(name, () => {
	test.use({ userAgent });

	test("Fit shows all of a very large fleet, and zooming by hand goes on from there @T0", async ({ page }, testInfo) => {
		await page.setViewportSize({ width: 1280, height: 800 });
		await page.emulateMedia({ reducedMotion: "reduce" });
		await page.addInitScript((system) => {
			Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: system }), configurable: true });
		}, name);
		await installFakeAgent(page, { platform, projectId: "fifty", workers: fiftyTeams });
		await page.goto("/#/fleet");
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const cards = tree.getByRole("treeitem");
		const fit = page.getByRole("button", { name: "Fit to view" });
		const zoomIn = page.getByRole("button", { name: "Zoom in" });
		const zoomOut = page.getByRole("button", { name: "Zoom out" });
		const zoom = async () => Number(await tree.getAttribute("data-zoom"));
		const cutCards = async () => {
			const [map, controls] = [(await tree.boundingBox())!, (await fit.locator("..").boundingBox())!];
			return cards.evaluateAll((all, room) => all.map((card) => card.getBoundingClientRect())
				.filter(({ left, right, top, bottom }) => left < room.left || right > room.right || top < room.top || bottom > room.bottom).length,
			{ left: map.x, right: map.x + map.width, top: map.y, bottom: controls.y });
		};
		await expect(tree.getByRole("treeitem", { name: /^Team \d+/ })).toHaveCount(250);

		await fit.click();
		await expect.poll(cutCards).toBe(0);
		const fitted = await zoom();
		expect(fitted).toBeLessThan(0.1);
		await page.screenshot({ path: testInfo.outputPath("fit-250.png") });

		await zoomOut.click();
		expect(await zoom()).toBe(fitted);
		const map = (await tree.boundingBox())!;
		await page.mouse.move(map.x + map.width / 2, map.y + map.height / 2);
		await page.keyboard.down("Meta");
		await page.mouse.wheel(0, 200);
		await page.mouse.wheel(0, -50);
		await page.keyboard.up("Meta");
		await expect.poll(zoom).toBeCloseTo(fitted * 2 ** 0.1, 2);
		await expect.poll(zoom).toBeGreaterThan(fitted);

		await fit.click();
		await expect.poll(zoom).toBe(fitted);
		await zoomIn.click();
		await expect.poll(zoom).toBeCloseTo(fitted * 1.2, 2);
		await zoomIn.click();
		await zoomOut.click();
		await zoomOut.click();
		await zoomOut.click();
		await expect.poll(zoom).toBe(0.1);

		await cards.first().focus();
		await page.keyboard.press("0");
		await expect.poll(zoom).toBe(fitted);
		await page.setViewportSize({ width: 1280, height: 700 });
		await expect.poll(zoom).toBeLessThan(fitted);
		expect(await cutCards()).toBe(0);
	});
});

// Off the Mac the map is 8px narrower, so at 1280 the teams stand in one column and another one is on the right.
for (const { name, platform, userAgent, rightHandWorker } of [
	{ name: "macOS", platform: "MacIntel", userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36", rightHandWorker: /^Echo worker 2/ },
	{ name: "Linux", platform: "Linux x86_64", userAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36", rightHandWorker: /^Foxtrot worker 1/ },
]) test.describe(name, () => {
	test.use({ userAgent });

	const install = async (page: Page, fleet: Parameters<typeof installFakeAgent>[1]) => {
		await page.addInitScript((system) => {
			Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: system }), configurable: true });
		}, name);
		await installFakeAgent(page, { platform, ...fleet });
	};
	const installFiveTeams = (page: Page) => install(page, { projectId: "five", workers: fiveTeams });

	for (const width of [1280, 700]) test(`closing the details cuts no card beside an empty side at ${width} @T0`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 800 });
		await page.emulateMedia({ reducedMotion: "reduce" });
		await installFiveTeams(page);
		await page.goto("/#/fleet");
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const details = page.getByRole("complementary", { name: "Session details" });
		/** Free room beside the drawing, less than none where a card is cut. */
		const sides = async () => {
			const map = (await tree.boundingBox())!;
			const cards = await tree.getByRole("treeitem").evaluateAll((all) => all.map((card) => card.getBoundingClientRect()).map(({ left, right }) => ({ left, right })));
			return { left: Math.min(...cards.map(({ left }) => left)) - map.x, right: map.x + map.width - Math.max(...cards.map(({ right }) => right)) };
		};
		await tree.getByRole("treeitem", { name: rightHandWorker }).click();
		await expect(details).toBeVisible();
		await expect.poll(async () => (await sides()).left).toBeLessThan(-1);
		// In a narrow window the details cover the map instead of standing beside it.
		await page.setViewportSize({ width, height: 800 });
		await details.getByRole("button", { name: "Close details" }).first().click();
		await expect(details).toHaveCount(0);
		await expect.poll(async () => {
			const { left, right } = await sides();
			return (left < -1 && right > 24) || (right < -1 && left > 24);
		}).toBe(false);
		await expect(tree.getByRole("treeitem", { name: rightHandWorker })).toBeInViewport({ ratio: 0.99 });
	});

	// The button does every case. Escape shares its path and a click never moves the map, so a few on one layout will do.
	const ways = name === "macOS" ? ["the button", "Escape", "a click on the card"] as const : ["the button"] as const;
	for (const by of ways) test(`closing the details with ${by} leaves a map the person moved where it is, unless it hides the picked card @T0`, async ({ page }) => {
		// Every step loads the page again, up to six times, which a busy machine cannot do in the usual 30 seconds.
		test.setTimeout(90_000);
		await page.setViewportSize({ width: 1280, height: 800 });
		await page.emulateMedia({ reducedMotion: "reduce" });
		await installFiveTeams(page);
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const card = tree.getByRole("treeitem", { name: /^Echo worker 4/ });
		const details = page.getByRole("complementary", { name: "Session details" });
		const place = async () => (await card.boundingBox())!;
		const settled = async () => {
			let last = await place();
			await expect.poll(async () => {
				const before = last;
				await page.waitForTimeout(150);
				last = await place();
				return Math.abs(last.x - before.x) + Math.abs(last.y - before.y);
			}).toBeLessThan(0.1);
			return last;
		};
		const drag = async (right: number, down = 0) => {
			const map = (await tree.boundingBox())!;
			await page.mouse.move(map.x + 12, map.y + 200);
			await page.mouse.down();
			await page.mouse.move(map.x + 12 + right, map.y + 200 + down, { steps: 4 });
			await page.mouse.up();
		};
		/** The card's lower edge is then 20px above the map's, level with the controls and to their right. */
		const besideControls = async () => {
			const map = (await tree.boundingBox())!;
			const { y, height } = await place();
			await drag(0, map.y + map.height - 20 - y - height);
		};
		const zoomIn = () => page.getByRole("button", { name: "Zoom in" }).click();
		const close = details.getByRole("button", { name: "Close details" }).first();
		const closeDetails = async () => {
			if (by === "the button") await close.click();
			else if (by === "Escape") {
				await close.focus();
				await page.keyboard.press("Escape");
			} else {
				const { x, y } = await place();
				await page.mouse.click(x + 12, y + 12);
			}
			await expect(details).toHaveCount(0);
		};
		const opened = async (move: () => Promise<void>) => {
			await page.goto("about:blank");
			await page.goto("/#/fleet");
			await card.click();
			await expect(details).toBeVisible();
			await settled();
			await move();
			return settled();
		};
		const moves: [string, () => Promise<void>][] = [["right 90", () => drag(90)], ["beside the controls", besideControls]];
		if (by === "the button") moves.push(["right 200", () => drag(200)], ["zoomed in", zoomIn]);
		for (const [moved, move] of moves) await test.step(moved, async () => {
			const before = await opened(move);
			await closeDetails();
			await expect(card).toBeFocused();
			const after = await settled();
			for (const side of ["x", "y", "width"] as const) expect(Math.abs(after[side] - before[side]), side).toBeLessThan(1);
		});

		// The Fit button's view still shows every card once the details close.
		if (by === "the button") await test.step("at Fit", async () => {
			await opened(() => page.getByRole("button", { name: "Fit to view" }).click());
			await closeDetails();
			await settled();
			const map = (await tree.boundingBox())!;
			const controls = (await page.getByRole("button", { name: "Zoom in" }).locator("..").boundingBox())!;
			const cards = await tree.getByRole("treeitem").evaluateAll((all) => all.map((one) => one.getBoundingClientRect()).map(({ left, top, right, bottom }) => ({ left, top, right, bottom })));
			const hidden = cards.filter(({ left, top, right, bottom }) =>
				left < map.x - 1 || top < map.y - 1 || right > map.x + map.width + 1 || bottom > map.y + map.height + 1
				|| (left < controls.x + controls.width && right > controls.x && top < controls.y + controls.height && bottom > controls.y));
			expect(hidden).toEqual([]);
		});

		// Out of view with the whole width too: the card comes back, just past the edge it left.
		// There it cannot be clicked.
		if (by === "a click on the card") return;
		const before = await opened(() => drag(700));
		const map = async () => (await tree.boundingBox())!;
		await closeDetails();
		const after = await settled();
		const edge = (await map()).x + (await map()).width;
		expect(before.x + before.width).toBeGreaterThan(edge);
		expect(edge - after.x - after.width).toBeGreaterThanOrEqual(0);
		expect(edge - after.x - after.width).toBeLessThan(30);
		expect(Math.abs(after.y - before.y)).toBeLessThan(1);
	});

	test("a long manager's name on a By status card gives way to the status after it @T0", async ({ page }) => {
		const pr = { number: 12, url: "https://example.test/pr/12", state: "open", ci: "failing", review: "none", mergeability: "unknown", reviewComments: false, updatedAt: "2026-12-27T10:00:00Z" } as const;
		// Four cards across start at 1170 on macOS and at 1178 on Linux. There a card is at its narrowest.
		await page.setViewportSize({ width: 1178, height: 800 });
		await install(page, {
			workers: [
				{ id: "garden", title: "Garden manager who also looks after the greenhouse and the compost" },
				{ id: "summary", title: "Polish harvest summary", parentSessionId: "garden", status: "ci_failed", activity: "idle", prs: [pr] },
				{ id: "shed", title: "Sort tool shed list", parentSessionId: "garden", status: "changes_requested", activity: "idle", prs: [pr] },
			],
		});
		await page.goto("/#/fleet");
		await page.getByRole("tree", { name: "Session hierarchy" }).click({ button: "right", position: { x: 12, y: 12 } });
		await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Group sessions/ }).click();
		await page.getByRole("menuitemradio", { name: /^By status/ }).click();
		const card = (name: RegExp) => page.getByRole("listitem").getByRole("button", { name });
		// The text under the title as it is drawn, line by line, and how far its last words reach past their column.
		const drawn = (name: RegExp) => card(name).evaluate((element) => {
			const text = element.querySelector(".text-xs")!;
			const lines = new Map<number, string>();
			const walker = document.createTreeWalker(text, NodeFilter.SHOW_TEXT);
			const range = document.createRange();
			let right = 0;
			for (let node = walker.nextNode(); node; node = walker.nextNode()) {
				for (let index = 0; index < node.textContent!.length; index++) {
					range.setStart(node, index);
					range.setEnd(node, index + 1);
					const box = range.getBoundingClientRect();
					const top = Math.round(box.top);
					lines.set(top, (lines.get(top) ?? "") + node.textContent![index]);
					right = box.right;
				}
			}
			const name = text.firstElementChild!;
			return { lines: [...lines.values()], past: Math.max(0, right - text.getBoundingClientRect().right), name: name.clientWidth, cut: name.scrollWidth > name.clientWidth };
		});

		await expect(card(/^Polish harvest summary/)).toBeVisible();
		expect((await card(/^Polish harvest summary/).boundingBox())!.width).toBeLessThan(220);
		const summary = await drawn(/^Polish harvest summary/);
		expect(summary.lines).toEqual(["Garden manager who also looks after the greenhouse and the compost · CI failed"]);
		expect(summary).toMatchObject({ cut: true, past: 0 });
		expect(summary.name).toBeGreaterThan(40);
		// Too much for one line: it wraps, but no line begins with the dot.
		const shed = await drawn(/^Sort tool shed list/);
		expect(shed.lines.length).toBeGreaterThan(1);
		expect(shed.lines.filter((line) => line.trimStart().startsWith("·"))).toEqual([]);
		expect(shed).toMatchObject({ cut: true, past: 0 });
	});

	test("Change manager moves a session, then a whole team, with the keyboard on the moved card @T0", async ({ page }, testInfo) => {
		const asked: unknown[] = [];
		await page.route("http://127.0.0.1:8080/api/v1/access/check", (route) => {
			asked.push(route.request().postDataJSON());
			return route.fulfill({ json: { allowed: true } });
		});
		await storeManagers(page);
		const { tree, card, panel, picture, titles, overlaps } = await openTeams(page, testInfo, { install });
		const menu = page.getByRole("menu", { name: "Fleet options" });
		const picker = page.getByRole("dialog", { name: "Change manager" });
		const field = picker.getByRole("combobox", { name: "Search fleet" });
		const before = ["Checkout release", "Confirm tax rounding", "Check payment retries", "Receipts team"];
		const release = async () => {
			const all = await titles();
			return all.slice(all.indexOf("Checkout release"), all.indexOf("Checkout release") + 4);
		};
		const width = (value: number) => page.setViewportSize({ width: value, height: 800 });
		const inView = async (title: string) => {
			const [box, map] = [await card(title).boundingBox(), await tree.boundingBox()];
			return box!.x >= map!.x && box!.y >= map!.y && box!.x + box!.width <= map!.x + map!.width && box!.y + box!.height <= map!.y + map!.height;
		};
		await expect(card("Confirm tax rounding")).toBeVisible();
		await expect.poll(() => asked).toEqual([{ method: "PUT", path: "/api/v1/sessions/release/manager" }]);

		// One session, by pointer.
		for (const value of [700, 1280]) {
			await width(value);
			await card("Confirm tax rounding").click({ button: "right" });
			await expect(menu.getByText("Confirm tax rounding")).toBeVisible();
			await picture(`change-manager-menu-${value}`);
			await menu.getByRole("menuitem", { name: "Change manager" }).click();
			await expect(field).toBeFocused();
			await expect(picker.getByRole("option", { selected: true })).toHaveText(/Checkout release.*Current/);
			await picture(`change-manager-list-${value}`);
			await page.keyboard.press("Escape");
			await expect(picker).toHaveCount(0);
			await expect(card("Confirm tax rounding")).toBeFocused();
		}
		await page.keyboard.press("Shift+F10");
		await page.keyboard.press("Enter");
		await expect(field).toBeFocused();
		await page.keyboard.type("search team");
		await page.keyboard.press("Enter");
		await expect(picker).toHaveCount(0);
		await expect(page.getByText("Moved to Search team")).toBeVisible();
		await expect(card("Confirm tax rounding")).toBeFocused();
		expect((await titles()).slice((await titles()).indexOf("Search team")).slice(0, 4)).toEqual(["Search team", "Rank exact matches", "Index new products", "Confirm tax rounding"]);
		await expect(panel.getByText("Reports to Search team", { exact: true })).toBeVisible();
		await expect(panel.getByText("Spawned by Checkout release", { exact: true })).toBeVisible();
		await expect.poll(() => inView("Confirm tax rounding")).toBe(true);
		expect(await overlaps()).toBe(false);
		await picture("change-manager-moved-1280");
		await width(700);
		await picture("change-manager-moved-700");
		await width(1280);
		await page.getByRole("button", { name: "Undo" }).click();
		await expect.poll(release).toEqual(before);
		await expect(card("Confirm tax rounding")).toBeFocused();
		await expect.poll(() => inView("Confirm tax rounding")).toBe(true);

		// A whole team, from its details.
		await card("Checkout release").click();
		const button = panel.getByRole("button", { name: "Change manager" });
		for (const value of [700, 1280]) {
			await width(value);
			await button.click();
			await expect(picker.getByText("Checkout release · 2 sessions come along").first()).toBeVisible();
			await picture(`change-manager-team-list-${value}`);
			await page.keyboard.press("Escape");
			await expect(button).toBeFocused();
		}
		await button.click();
		await picker.getByRole("option", { name: /^Mobile team/ }).click();
		await expect(page.getByText("Moved to Mobile team")).toBeVisible();
		await expect(card("Checkout release")).toBeFocused();
		expect((await titles()).slice(-6)).toEqual(["Mobile team", "Fix the cart badge", "Load pictures sooner", "Checkout release", "Confirm tax rounding", "Check payment retries"]);
		await expect.poll(() => inView("Checkout release")).toBe(true);
		expect(await overlaps()).toBe(false);
		await picture("change-manager-team-moved-1280");
		await width(700);
		await picture("change-manager-team-moved-700");
	});
});

test("the map goes straight to its place when the details close @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	// Drawn a little below full size, which the room beside the details would not be.
	await installFakeAgent(page, {
		workers: ["Delta", "Echo", "Foxtrot", "Golf"].flatMap((name) => [
			{ id: name, title: `${name} team` },
			...[1, 2].map((index) => ({ id: `${name}-${index}`, title: `${name} worker ${index}`, parentSessionId: name })),
		]),
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const details = page.getByRole("complementary", { name: "Session details" });
	const zoom = () => tree.getAttribute("data-zoom");
	await expect.poll(zoom).not.toBe("1.000");
	const whole = await zoom();
	for (const name of [/^Delta worker 1/, /^Golf worker 2/]) {
		await tree.getByRole("treeitem", { name }).click();
		await expect(details).toBeVisible();
		await expect.poll(() => tree.evaluate((map) => map.clientWidth)).toBeLessThan(700);
		const steps = await tree.evaluateHandle((map: HTMLElement) => {
			const seen: string[] = [];
			const note = () => {
				const now = ["--fleet-pan-x", "--fleet-pan-y", "--fleet-zoom"].map((name) => map.style.getPropertyValue(name)).join(" ");
				if (now !== seen.at(-1)) seen.push(now);
			};
			new MutationObserver(note).observe(map, { attributeFilter: ["style"] });
			note();
			return seen;
		});
		await details.getByRole("button", { name: "Close details" }).first().click();
		await expect(details).toHaveCount(0);
		await expect.poll(() => tree.evaluate((map) => map.clientWidth)).toBeGreaterThan(1000);
		await page.waitForTimeout(300);
		// Where it was beside the details, and where it is now.
		expect((await steps.jsonValue()).length, String(name)).toBeLessThanOrEqual(2);
		expect(await zoom()).toBe(whole);
	}
});

const listedBy = async (page: Page, view: RegExp) => {
	// A fresh load: coming back from a session keeps the view it was opened from.
	await page.goto("about:blank");
	await page.goto("/#/projects/five");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	await expect(tree.getByRole("treeitem").first()).toBeVisible();
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Group sessions/ }).click();
	await page.getByRole("menuitemradio", { name: view }).click();
	await expect(page.getByRole("menu")).toHaveCount(0);
	return page.getByRole("region", { name: "Session fleet" }).getByRole("listitem").getByRole("button");
};
/** Two clicks at one point of the window, with what the second one finds there. */
const doubleClickAt = async (page: Page, x: number, y: number) => {
	await page.mouse.move(x, y);
	await page.mouse.down();
	await page.mouse.up();
	await expect(page.getByRole("complementary", { name: "Session details" })).toBeVisible();
	const under = await page.evaluate(([left, top]) => document.elementFromPoint(left!, top!)?.closest("button, [role=treeitem], aside")?.textContent ?? "", [x, y]);
	await page.mouse.down({ clickCount: 2 });
	await page.mouse.up({ clickCount: 2 });
	return under;
};

for (const width of [1280, 1440, 700, 390]) test(`a double-click opens the session of its first click at ${width} @T0`, async ({ page }) => {
	// Four full page loads.
	test.slow();
	await page.setViewportSize({ width, height: 800 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId: "five", workers: fiveTeams });
	const sessions = [{ title: "Delta team", id: "Delta" }, { title: "Foxtrot team", id: "Foxtrot" }, { title: "Golf team", id: "Golf" }, { title: "Hotel worker 3", id: "Hotel-2" }];
	const found: string[] = [];
	for (const { title, id } of sessions) {
		const card = (await listedBy(page, /^By status/)).filter({ hasText: new RegExp(`^${title}`) });
		await card.scrollIntoViewIfNeeded();
		const box = (await card.boundingBox())!;
		found.push(await doubleClickAt(page, box.x + 60, box.y + box.height / 2));
		await expect(page).toHaveURL(new RegExp(`/${id}$`));
	}
	// The point of the test: the first click put something else under the pointer.
	expect(found.filter((under, index) => !under.startsWith(sessions[index]!.title)).length).toBeGreaterThan(1);
});

test("a double-click opens the session of its first click on the map and over a details button @T0", async ({ page }) => {
	test.slow();
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId: "five", workers: fiveTeams });
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	// At the right edge the map goes aside for the details; at 700 they cover it.
	for (const { width, title, id } of [{ width: 1280, title: "Golf worker 1", id: "Golf-0" }, { width: 700, title: "Golf team", id: "Golf" }]) {
		await page.setViewportSize({ width, height: 800 });
		await page.goto("about:blank");
		await page.goto("/#/projects/five");
		await page.getByRole("button", { name: "Fleet", exact: true }).click();
		const card = tree.getByRole("treeitem", { name: new RegExp(`^${title}`) });
		await expect(card).toBeVisible();
		// The map draws once at its origin before it frames the cards.
		await expect.poll(() => panOf(tree)).not.toEqual({ x: "0px", y: "0px" });
		const box = (await card.boundingBox())!;
		expect(await doubleClickAt(page, box.x + 60, box.y + box.height / 2)).not.toMatch(new RegExp(`^${title}`));
		await expect(page).toHaveURL(new RegExp(`/${id}$`));
	}

	const cards = await listedBy(page, /^By status/);
	const details = page.getByRole("complementary", { name: "Session details" });
	const managers = cards.filter({ hasText: /^\w+ team/ });
	await managers.first().click();
	const button = (await details.getByRole("button", { name: "Focus team" }).boundingBox())!;
	await page.keyboard.press("Escape");
	await expect(details).toHaveCount(0);
	// A manager's card that the button will cover, and a point both share.
	const shared = (await managers.evaluateAll((all) => all.map((element) => ({ title: element.querySelector(".font-medium")!.textContent!, box: element.getBoundingClientRect() }))))
		.map(({ title, box: { left, right, top, bottom } }) => {
			const [from, to] = [Math.max(left, button.x), Math.min(right, button.x + button.width)];
			const [above, below] = [Math.max(top, button.y), Math.min(bottom, button.y + button.height)];
			return { title, room: Math.min(to - from, below - above), x: (from + to) / 2, y: (above + below) / 2 };
		})
		.sort((a, b) => b.room - a.room)[0]!;
	expect(shared.room).toBeGreaterThan(4);
	const { id } = fiveTeams.find(({ title }) => title === shared.title)!;
	expect(await doubleClickAt(page, shared.x, shared.y)).toBe("Focus team");
	await expect(page).toHaveURL(new RegExp(`/${id}$`));
});

test("a double-click on a Team list row opens it where the details cover the list @T0", async ({ page }) => {
	// Six full page loads.
	test.slow();
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId: "five", workers: fiveTeams });
	// At 960 the sidebar leaves Fleet less than it needs for both.
	for (const width of [390, 700, 960]) for (const { title, id } of [{ title: "Delta worker 1", id: "Delta-0" }, { title: "Echo worker 3", id: "Echo-2" }]) {
		await page.setViewportSize({ width, height: 800 });
		const row = (await listedBy(page, /^Team list/)).filter({ hasText: new RegExp(`^${title}`) });
		await row.scrollIntoViewIfNeeded();
		const box = (await row.boundingBox())!;
		expect(await doubleClickAt(page, box.x + 60, box.y + box.height / 2)).not.toMatch(new RegExp(`^${title}`));
		await expect(page).toHaveURL(new RegExp(`/${id}$`));
	}
});

test("a picked By status card keeps its height while the details take and give back their room @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId: "five", workers: fiveTeams });
	const cards = await listedBy(page, /^By status/);
	const details = page.getByRole("complementary", { name: "Session details" });
	const look = (card: Locator) => card.evaluate((element) => {
		const list = element.closest("ul")!;
		let window = list.parentElement!;
		while (getComputedStyle(window).overflowY !== "auto") window = window.parentElement!;
		const [cardBox, windowBox] = [element.getBoundingClientRect(), window.getBoundingClientRect()];
		return {
			top: cardBox.top,
			columns: getComputedStyle(list).gridTemplateColumns.split(" ").length,
			whole: cardBox.top >= windowBox.top - 0.5 && cardBox.bottom <= windowBox.bottom + 0.5,
			atAnEnd: window.scrollTop < 1 || window.scrollTop + window.clientHeight > window.scrollHeight - 1,
		};
	});
	const expectHeld = (before: Awaited<ReturnType<typeof look>>, after: Awaited<ReturnType<typeof look>>) => {
		expect(after.columns).not.toBe(before.columns);
		expect(after.whole).toBe(true);
		if (!after.atAnEnd) expect(Math.abs(after.top - before.top)).toBeLessThan(1);
		return Math.abs(after.top - before.top) < 1;
	};
	const kept: boolean[] = [];
	for (const [title, by, close] of [
		["Foxtrot team", "click", "button"],
		["Golf team", "Space", "Escape"],
		["Delta worker 3", "click", "card"],
		["Echo worker 1", "click", "button"],
		["Echo worker 2", "Space", "Escape"],
		["Hotel worker 3", "click", "button"],
	] as const) {
		const card = cards.filter({ hasText: new RegExp(`^${title}`) });
		const resting = await look(card);
		if (by === "click") await card.click();
		else await card.press("Space");
		await expect(details).toBeVisible();
		const beside = await look(card);
		kept.push(expectHeld(resting, beside));
		if (close === "button") await details.getByRole("button", { name: "Close details" }).click();
		else if (close === "Escape") await page.keyboard.press("Escape");
		else await card.click();
		await expect(details).toHaveCount(0);
		expectHeld(beside, await look(card));
	}
	expect(kept.filter(Boolean).length).toBeGreaterThan(2);
});

test("closing the menu or search keeps the status list in place, or on the worker once search redraws it @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 420 });
	await installFakeAgent(page, {
		workers: Array.from({ length: 80 }, (_, index) => ({ id: `listed-${index}`, title: `Listed worker ${index + 1}` })),
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	await tree.click({ button: "right", position: { x: 12, y: 12 } });
	await menu.getByRole("menuitem", { name: /^Group sessions/ }).click();
	await page.getByRole("menuitemradio", { name: /^By status/ }).click();
	await expect(menu).toHaveCount(0);
	const last = page.getByRole("listitem").getByRole("button").last();
	await last.scrollIntoViewIfNeeded();
	const scrolled = () => last.evaluate((element) => {
		let box = element.parentElement;
		while (box && box.scrollHeight <= box.clientHeight) box = box.parentElement;
		return box?.scrollTop ?? 0;
	});
	const before = await scrolled();
	expect(before).toBeGreaterThan(0);
	// Between the cards, not an entry.
	const bounds = (await last.boundingBox())!;
	await page.mouse.click(bounds.x - 6, bounds.y + bounds.height / 2, { button: "right" });
	await expect(menu).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(menu).toHaveCount(0);
	expect(await scrolled()).toBe(before);

	// Search shortens the list, which puts it back at its top; closing search goes back down to the worker.
	const entries = page.getByRole("region", { name: "Session fleet" }).getByRole("listitem");
	const worker = entries.getByRole("button", { name: /^Listed worker 80/ });
	const search = page.getByRole("searchbox", { name: "Search fleet" });
	await worker.focus();
	await page.keyboard.press("Shift+F10");
	await page.keyboard.press("ArrowDown");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(search).toBeFocused();
	await page.keyboard.type("listed-79");
	await expect(entries).toHaveCount(1);
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(worker).toBeFocused();
	await expect(worker).toBeInViewport({ ratio: 1 });

	// Search opened and closed without typing leaves a list the person scrolled where it is.
	await worker.hover();
	await page.mouse.wheel(0, -2000);
	await expect.poll(scrolled).toBe(0);
	await page.mouse.wheel(0, 60);
	await expect.poll(scrolled).toBe(60);
	await expect(worker).not.toBeInViewport();
	await page.keyboard.press("Shift+F10");
	await page.keyboard.press("ArrowDown");
	await expect(menu.getByRole("menuitem", { name: /^Search fleet/ })).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(search).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(worker).toBeFocused();
	expect(await scrolled()).toBe(60);
});

const waitingWorkers = Array.from({ length: 120 }, (_, index) => ({
	id: `asking-${index}`,
	title: `Asking worker ${index + 1}`,
	parentSessionId: "fake-proj-orchestrator",
	status: "needs_input",
	activity: "waiting_input" as const,
}));

for (const [scope, route] of [["the whole fleet", "/#/fleet"], ["one project", "/#/projects/fake-proj"]] as const) {
	test(`120 waiting workers keep readable names on ${scope}, top down and left to right @T0`, async ({ page }, testInfo) => {
		test.slow(); // 120 workers, both directions, and two window sizes.
		await page.setViewportSize({ width: 1280, height: 900 });
		await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
		await installFakeAgent(page, { workers: waitingWorkers });
		await page.goto(route);
		if (scope === "one project") await page.getByRole("button", { name: "Fleet", exact: true }).click();
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		const menu = page.getByRole("menu", { name: "Fleet options" });
		const openMenu = () => tree.click({ button: "right", position: { x: 4, y: 4 } });
		const chooseLayout = async (name: string) => {
			await openMenu();
			await menu.getByRole("menuitem", { name: /^Layout/ }).click();
			await page.getByRole("menuitemradio", { name }).click();
			await expect(menu).toHaveCount(0);
		};
		const workers = tree.getByRole("treeitem", { name: /^Asking worker \d+,/ });
		const first = workers.first();
		const readable = async () => {
			await expect(tree).not.toHaveAttribute("data-tiles");
			await expect(tree).toHaveAttribute("data-zoom", "1.000");
			await expect(first).toBeInViewport({ ratio: 1 });
			await expect(first.getByText(/^Asking worker \d+$/)).toBeVisible();
			const [room, card] = [(await tree.boundingBox())!, (await first.boundingBox())!];
			expect(card.x).toBeGreaterThanOrEqual(room.x);
			expect(card.x + card.width).toBeLessThanOrEqual(room.x + room.width);
			expect(card.y + card.height).toBeLessThanOrEqual(room.y + room.height - 56);
		};

		await openMenu();
		await menu.getByRole("menuitem", { name: /^Statuses/ }).click();
		await page.getByRole("menuitemradio", { name: /^Needs you/ }).click();
		await expect(workers).toHaveCount(120);
		// Size the window so the canvas itself is 960 by 720.
		const room = (await tree.boundingBox())!;
		await page.setViewportSize({ width: Math.round(1280 + 960 - room.width), height: Math.round(900 + 720 - room.height) });
		await expect.poll(async () => tree.evaluate((element) => [element.clientWidth, element.clientHeight])).toEqual([960, 720]);
		await readable();
		await page.screenshot({ path: testInfo.outputPath("fleet-120-down.png") });
		const manager = tree.getByRole("treeitem", { name: /^Project orchestrator,/ });
		// The same keys follow the same relationships whichever way the tree runs.
		const arrows = async () => {
			await first.focus();
			await page.keyboard.press("ArrowUp");
			await expect(manager).toBeFocused();
			await page.keyboard.press("ArrowDown");
			await expect(first).toBeFocused();
			await page.keyboard.press("ArrowRight");
			await expect(workers.nth(1)).toBeFocused();
			await expect(workers.nth(1)).toBeInViewport({ ratio: 1 });
			await page.keyboard.press("ArrowLeft");
			await expect(first).toBeFocused();
		};
		await arrows();

		// Turned from the keyboard while on a card the new framing leaves behind, without focusing anything after.
		const root = tree.getByRole("treeitem").first();
		const focused = tree.locator('[role="treeitem"]:focus');
		const turnFromRoot = async (name: string) => {
			await root.focus();
			await page.keyboard.press("Shift+F10");
			await menu.getByRole("menuitem", { name: /^Layout/ }).press("Enter");
			await page.getByRole("menuitemradio", { name }).press("Enter");
			await expect(menu).toHaveCount(0);
			await expect(focused).toBeInViewport({ ratio: 1 });
		};
		await turnFromRoot("Left to right");
		await readable();
		await page.screenshot({ path: testInfo.outputPath("fleet-120-right.png") });
		const [from, to] = [(await manager.boundingBox())!, (await first.boundingBox())!];
		expect(to.x).toBeGreaterThanOrEqual(from.x + from.width);
		await arrows();
		await turnFromRoot("Top down");
		await readable();
		await turnFromRoot("Left to right");
		await readable();
		await arrows();
		await page.keyboard.press("ArrowRight");
		await expect(workers.nth(1)).toBeFocused();

		// A pan by pointer, and the menu after it, leave the view where it was put.
		const before = await panOf(tree);
		await page.mouse.move(room.x + 900, room.y + 650);
		await page.mouse.down();
		await page.mouse.move(room.x + 700, room.y + 560, { steps: 4 });
		await page.mouse.up();
		await expect.poll(() => panOf(tree)).not.toEqual(before);
		const panned = await panOf(tree);
		// The drag started on empty map, so the card takes the keyboard again first.
		await workers.nth(1).focus();
		await page.keyboard.press("Shift+F10");
		await expect(menu).toBeVisible();
		await page.screenshot({ path: testInfo.outputPath("fleet-120-menu.png") });
		await page.keyboard.press("Escape");
		await expect(menu).toHaveCount(0);
		expect(await panOf(tree)).toEqual(panned);

		// Picking opens the panel beside the map and keeps the picked card in view.
		await workers.nth(1).press("Space");
		await expect(page.getByRole("complementary", { name: "Session details" })).toBeVisible();
		await expect(workers.nth(1)).toBeInViewport({ ratio: 1 });
		await expect(tree).not.toHaveAttribute("data-tiles");
		await page.keyboard.press("Escape");

		await page.getByRole("button", { name: "Fit to view" }).click();
		await expect(tree).toHaveAttribute("data-tiles", "");
		await page.setViewportSize({ width: 640, height: 900 });
		await expect(tree).toHaveAttribute("data-tiles", "");

		await chooseLayout("Top down");
		await readable();
		await openMenu();
		await menu.getByRole("menuitem", { name: /^Layout/ }).click();
		const submenu = page.getByRole("menu").filter({ has: page.getByRole("menuitemradio", { name: "Top down" }) });
		for (const surface of [menu, submenu]) {
			await expect.poll(async () => {
				const box = await surface.boundingBox();
				return box !== null && box.x >= 0 && box.y >= 0 && box.x + box.width <= 640 && box.y + box.height <= 900;
			}).toBe(true);
		}
		await page.screenshot({ path: testInfo.outputPath("fleet-120-narrow-menu.png") });
	});
}

test("a redrawn 120-worker map keeps the keyboard on a card in view @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 640, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeAgent(page, { workers: waitingWorkers });
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	const root = tree.getByRole("treeitem").first();
	const first = tree.getByRole("treeitem", { name: /^Asking worker 1,/ });
	// From the machine card, by keyboard alone, with nothing focused by hand afterwards.
	const choose = async (submenu: RegExp, name: RegExp | string) => {
		await root.focus();
		await page.keyboard.press("Shift+F10");
		await menu.getByRole("menuitem", { name: submenu }).press("Enter");
		await page.getByRole("menuitemradio", { name }).press("Enter");
		await expect(menu).toHaveCount(0);
	};
	const framed = async (shot: string) => {
		await expect(tree).toHaveAttribute("data-zoom", "1.000");
		await page.screenshot({ path: testInfo.outputPath(`${shot}.png`) });
		await expect(first).toBeFocused();
		await expect(first).toBeInViewport({ ratio: 1 });
	};
	await expect(root).toBeVisible();

	await choose(/^Statuses/, /^Needs you/);
	await framed("filter-down-narrow");

	await page.setViewportSize({ width: 1280, height: 900 });
	await choose(/^Statuses/, /^All/);
	await choose(/^Layout/, "Left to right");
	await choose(/^Statuses/, /^Needs you/);
	await framed("filter-right");

	// Search narrows the map, and closing it draws the whole list again.
	await root.focus();
	await page.keyboard.press("Shift+F10");
	await page.keyboard.press("Enter");
	const search = page.getByRole("searchbox", { name: "Search fleet" });
	await search.fill("Asking worker 120");
	await expect(tree.getByRole("treeitem", { name: /^Asking worker \d+,/ })).toHaveCount(1);
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await framed("search-closed");
});

test("an open five-worker tray stands to the right of its stack, left to right @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "light" });
	await installFakeAgent(page, {
		workers: Array.from({ length: 5 }, (_, index) => ({ id: `turned-${index}`, title: `Turned worker ${index + 1}`, parentSessionId: "fake-proj-orchestrator" })),
	});
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const stack = tree.getByRole("treeitem", { name: /^\d+ Working$/ });
	const member = tree.getByRole("treeitem", { name: /^Turned worker 1,/ });
	const openAndWalk = async () => {
		await expect(stack).toHaveAttribute("aria-expanded", "false");
		await stack.focus();
		await page.keyboard.press("ArrowDown");
		await expect(stack).toHaveAttribute("aria-expanded", "true");
		await page.keyboard.press("ArrowDown");
		await expect(member).toBeFocused();
		await page.keyboard.press("ArrowRight");
		await expect(tree.getByRole("treeitem", { name: /^Turned worker 2,/ })).toBeFocused();
		await page.keyboard.press("ArrowLeft");
		await expect(member).toBeFocused();
		await page.keyboard.press("ArrowUp");
		await expect(stack).toBeFocused();
	};
	await openAndWalk();
	await page.keyboard.press("Space");
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await page.getByRole("menuitem", { name: /^Layout/ }).click();
	await page.getByRole("menuitemradio", { name: "Left to right" }).click();
	await expect(page.getByRole("menu", { name: "Fleet options" })).toHaveCount(0);
	await openAndWalk();
	const tray = tree.locator(".fleet-canvas-tray");
	const [stackBox, trayBox, memberBox] = [(await stack.boundingBox())!, (await tray.boundingBox())!, (await member.boundingBox())!];
	expect(trayBox.x).toBeGreaterThanOrEqual(stackBox.x + stackBox.width);
	expect(memberBox.x).toBeGreaterThan(trayBox.x);
	await page.getByRole("button", { name: "Fit to view" }).click();
	for (let number = 1; number <= 5; number += 1) {
		// A scaled card can measure a rounding error under 1.
		await expect(tree.getByRole("treeitem", { name: new RegExp(`^Turned worker ${number},`) })).toBeInViewport({ ratio: 0.999 });
	}
	await page.screenshot({ path: testInfo.outputPath("fleet-tray-right.png") });
});

test("a placed card keeps its spot through arrival, layouts, filters and reload @T0", async ({ page }, testInfo) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	const under = { parentSessionId: "fake-proj-orchestrator" };
	const asking = { ...under, status: "needs_input", activity: "waiting_input" as const };
	await installFakeAgent(page, {
		workers: [
			{ id: "store-214", title: "Confirm tax rounding", ...asking },
			{ id: "store-216", title: "Fix checkout timeout", ...asking },
			{ id: "store-218", title: "Check payment retries", ...under },
		],
	});
	const openFleet = async () => {
		await page.goto("/#/projects/fake-proj");
		await page.getByRole("button", { name: "Fleet", exact: true }).click();
	};
	await openFleet();
	const url = page.url();
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	const panel = page.getByRole("complementary", { name: "Session details" });
	const notice = page.getByRole("region", { name: "Session fleet" }).getByRole("status");
	const card = (title: string) => tree.getByRole("treeitem", { name: new RegExp(`^${title},`) });
	const tax = card("Confirm tax rounding");
	const at = (locator: Locator) => locator.evaluate((element: HTMLElement) => ({ x: parseFloat(element.style.left), y: parseFloat(element.style.top) }));
	const everywhere = () => tree.getByRole("treeitem").evaluateAll((items) =>
		Object.fromEntries(items.map((item) => [item.getAttribute("title"), `${(item as HTMLElement).style.left} ${(item as HTMLElement).style.top}`])));
	const stored = () => page.evaluate(() => Object.fromEntries(Object.entries(localStorage).filter(([key]) => key.startsWith("ao.fleet.positions"))));
	const drag = async (locator: Locator, x: number, y: number) => {
		const box = (await locator.boundingBox())!;
		const [fromX, fromY] = [box.x + box.width / 2, box.y + box.height / 2];
		await page.mouse.move(fromX, fromY);
		await page.mouse.down();
		await page.mouse.move(fromX + x, fromY + y, { steps: 5 });
		return () => page.mouse.up();
	};
	const choose = async (submenu: RegExp, name: RegExp | string) => {
		await tree.click({ button: "right", position: { x: 4, y: 4 } });
		await menu.getByRole("menuitem", { name: submenu }).click();
		await page.getByRole("menuitemradio", { name }).click();
		await expect(menu).toHaveCount(0);
	};
	const undo = async () => {
		await tree.click({ button: "right", position: { x: 4, y: 4 } });
		await menu.getByRole("menuitem", { name: "Undo" }).click();
		await expect(menu).toHaveCount(0);
	};
	await expect(tax).toBeVisible();
	const automatic = await everywhere();
	const start = await at(tax);

	for (let step = 0; step < 3; step += 1) await page.getByRole("button", { name: "Zoom in" }).click();
	await expect(tree).toHaveAttribute("data-zoom", "1.500");
	await tax.focus();
	const view = await panOf(tree);
	const drop = await drag(tax, 18, 0);
	expect(await at(tax)).toEqual({ x: start.x + 12, y: start.y });
	await drop();
	await expect(notice).toHaveText("Moved in My layout. Right-click to undo.");
	expect(await everywhere()).toEqual({ ...automatic, "Confirm tax rounding": `${start.x + 12}px ${start.y}px` });
	expect(await panOf(tree)).toEqual(view);
	await expect(panel).toHaveCount(0);
	expect(page.url()).toBe(url);
	await expect(tax).toBeFocused();
	await tax.click();
	await expect(panel).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(panel).toHaveCount(0);

	await page.getByRole("button", { name: "Fit to view" }).click();
	const moved = await everywhere();
	await page.evaluate((worker) => window.__aoFakeAgent!.createWorker(worker), { id: "store-400", title: "Validate order totals", ...under });
	await expect(card("Validate order totals")).toBeVisible();
	expect(await everywhere()).toMatchObject(moved);
	await undo();
	await expect(notice).toHaveText("Previous position restored.");
	expect(await at(tax)).toEqual(start);

	await (await drag(tax, 230, 6))();
	await expect(notice).toHaveText("Space occupied. Card returned to its previous position.");
	await expect(notice).toBeVisible();
	expect(await at(tax)).toEqual(start);
	await page.screenshot({ path: testInfo.outputPath("fleet-occupied.png") });

	const carried = await drag(tax, -40, 150);
	await page.screenshot({ path: testInfo.outputPath("fleet-carrying.png") });
	await carried();
	await page.keyboard.press("Shift+ArrowDown");
	await page.keyboard.press("Shift+ArrowLeft");
	await expect(tax).toBeFocused();
	const mine = await everywhere();
	expect(await at(tax)).toEqual({ x: start.x - 52, y: start.y + 162 });
	await page.screenshot({ path: testInfo.outputPath("fleet-my-layout.png") });
	const saved = await stored();

	const beforePan = await panOf(tree);
	const room = (await tree.boundingBox())!;
	await page.mouse.move(room.x + 40, room.y + room.height - 120);
	await page.mouse.down();
	await page.mouse.move(room.x + 90, room.y + room.height - 90, { steps: 4 });
	await page.mouse.up();
	expect(await panOf(tree)).not.toEqual(beforePan);
	expect(await everywhere()).toEqual(mine);

	await choose(/^Statuses/, /^Needs you/);
	const narrowed = await everywhere();
	await (await drag(tax, -60, 120))();
	await expect(notice).toHaveText("Moved in this view only. Right-click to undo.");
	expect(await everywhere()).not.toEqual(narrowed);
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await expect(menu.getByText("Drag to rearrange this view only")).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("fleet-temporary-menu.png") });
	await page.keyboard.press("Escape");
	await page.getByRole("button", { name: "Clear Needs you filter" }).click();
	expect(await everywhere()).toEqual(mine);
	expect(await stored()).toEqual(saved);

	await choose(/^Layout/, "Left to right");
	expect(await everywhere()).not.toEqual(mine);
	await choose(/^Layout/, "My layout");
	expect(await everywhere()).toEqual(mine);

	await page.reload();
	await openFleet();
	await page.evaluate((worker) => window.__aoFakeAgent!.createWorker(worker), { id: "store-400", title: "Validate order totals", ...under });
	await expect(card("Validate order totals")).toBeVisible();
	await page.emulateMedia({ colorScheme: "light" });
	await page.setViewportSize({ width: 640, height: 900 });
	await choose(/^Layout/, "My layout");
	expect(await everywhere()).toEqual(mine);
	await tax.focus();
	await page.keyboard.press("Shift+ArrowDown");
	await expect(notice).toBeVisible();
	await expect(tax).toBeInViewport({ ratio: 1 });
	await page.screenshot({ path: testInfo.outputPath("fleet-my-layout-narrow.png") });

	await page.goto("/#/fleet");
	await expect(tax).toBeVisible();
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await menu.getByRole("menuitem", { name: /^Layout/ }).click();
	await expect(page.getByRole("menuitemradio", { name: "Left to right" })).toBeVisible();
	await expect(page.getByRole("menuitemradio", { name: "My layout" })).toHaveCount(0);
});

test("a card dragged right after a click moves without opening, and a double-click still opens it @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	const under = { parentSessionId: "fake-proj-orchestrator" };
	await installFakeAgent(page, { workers: [{ id: "store-214", title: "Confirm tax rounding", ...under }, { id: "store-216", title: "Fix checkout timeout", ...under }] });
	await page.goto("/#/projects/fake-proj");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	const url = page.url();
	const card = page.getByRole("tree", { name: "Session hierarchy" }).getByRole("treeitem", { name: /^Confirm tax rounding,/ });
	const top = () => card.evaluate((element: HTMLElement) => parseFloat(element.style.top));
	await expect(card).toBeVisible();
	await page.evaluate(() => {
		const fired: string[] = [];
		Object.assign(window, { firedClicks: fired });
		for (const type of ["click", "dblclick"]) window.addEventListener(type, (event) => fired.push(`${type} ${(event as MouseEvent).detail}`), true);
	});
	const fired = () => page.evaluate(() => (window as unknown as { firedClicks: string[] }).firedClicks);

	// The map draws once at its origin before it frames the cards; a click sent to that first place misses.
	await expect.poll(() => panOf(page.getByRole("tree", { name: "Session hierarchy" }))).not.toEqual({ x: "0px", y: "0px" });
	const start = await top();
	const box = (await card.boundingBox())!;
	const [x, y] = [box.x + box.width / 2, box.y + box.height / 2];
	await page.mouse.click(x, y);
	await expect(card).toHaveAttribute("aria-selected", "true");
	await page.mouse.down({ clickCount: 2 });
	await page.mouse.move(x, y + 90, { steps: 5 });
	await page.mouse.up({ clickCount: 2 });
	expect(await fired()).toEqual(["click 1", "click 2", "dblclick 2"]);
	await expect(page).toHaveURL(url);
	expect(await top()).toBe(start + 90);
	await expect(card).toHaveAttribute("aria-selected", "true");

	await card.click();
	await expect(card).toHaveAttribute("aria-selected", "false");
	await card.dblclick();
	await expect(page).toHaveURL(/store-214/);
});

for (const [when, startsOffline, quayWorkers] of [["answers last", false, 2], ["was offline and comes back, with one worker", true, 1]] as const) test(`two teams under one manager stand side by side when one is on a computer that ${when} @T0`, async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	const under = (parentSessionId: string) => ({ parentSessionId, status: "working", activity: "active" as const });
	await installFakeAgent(page, { projectId: "store", projectName: "store", orchestrator: { title: "Store lead" }, workers: [
		{ id: "yard", title: "Yard manager", ...under("store-orchestrator") },
		{ id: "apple", title: "Apple team", ...under("yard") },
		...[1, 2].map((index) => ({ id: `apple-${index}`, title: `Apple worker ${index}`, ...under("apple") })),
	] });
	await page.addInitScript((offline) => {
		localStorage.setItem("ao.remoteHosts", "true");
		const base = `${location.origin}/box`;
		const machine = { hostId: "build-box", label: "Build Mac", url: base, base };
		const comingBack = window as unknown as { ao: { remotes: Record<string, unknown> }; isOffline: boolean };
		comingBack.isOffline = offline;
		Object.assign(comingBack.ao.remotes, { list: async () => [machine], connect: async () => {
			if (comingBack.isOffline) throw new Error("Build Mac is offline");
			return machine;
		} });
	}, startsOffline);
	const now = new Date().toISOString();
	const remote = (id: string, displayName: string, parentSessionId: string, more = {}) => ({ id, mode: "chat", projectId: "store", displayName, kind: "worker", harness: "codex", status: "working", activity: { state: "active", lastActivityAt: now }, parentSessionId, isTerminated: false, createdAt: now, updatedAt: now, prs: [], ...more });
	const sessions = [remote("quay", "Quay team", "yard", { parentHostId: "h_local" }), ...[1, 2].slice(0, quayWorkers).map((index) => remote(`quay-${index}`, `Quay worker ${index}`, "quay"))];
	let answer = () => {};
	const answered = new Promise<void>((resolve) => { answer = resolve; });
	await page.route("http://127.0.0.1:8080/api/v1/identity", (route) => route.fulfill({ json: { hostId: "h_local" } }));
	await page.route("**/box/api/v1/**", async (route) => {
		const { pathname } = new URL(route.request().url());
		if (pathname.endsWith("/projects")) return route.fulfill({ json: { projects: [{ id: "store", name: "store", path: "/repos/store", kind: "single_repo" }] } });
		if (!pathname.endsWith("/sessions")) return route.fulfill({ status: 404, json: {} });
		await answered;
		return route.fulfill({ json: { sessions } });
	});

	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const card = (name: string) => tree.getByRole("treeitem", { name: new RegExp(`^${name},`) });
	const spots = () => tree.getByRole("treeitem").evaluateAll((cards) => cards.map((element) => {
		const { left, top } = (element as HTMLElement).style;
		return [element.getAttribute("aria-label")!.split(",")[0]!, left, top];
	}).sort());
	const expectSideBySide = async () => {
		const [apple, quay] = await Promise.all([card("Apple team").boundingBox(), card("Quay team").boundingBox()]);
		expect(quay!.y).toBeCloseTo(apple!.y, 0);
		expect(Math.abs(quay!.x - apple!.x)).toBeGreaterThan(apple!.width);
	};
	// This computer's team is drawn before the other computer has answered.
	await expect(card("Apple worker 2")).toBeVisible();
	await expect(card("Quay team")).toHaveCount(0);
	if (startsOffline) await expect(card("Build Mac")).toHaveAccessibleName(/offline/i);
	answer();
	await page.evaluate(() => { (window as unknown as { isOffline: boolean }).isOffline = false; });
	await expect(card(`Quay worker ${quayWorkers}`)).toBeVisible({ timeout: 15_000 });
	await expectSideBySide();

	const before = await spots();
	await tree.click({ button: "right", position: { x: 4, y: 4 } });
	await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Search/ }).click();
	const search = page.getByRole("searchbox");
	await search.fill("Apple");
	await expect(card("Quay team")).toHaveCount(0);
	await search.fill("");
	await expect(card(`Quay worker ${quayWorkers}`)).toBeVisible();
	expect(await spots()).toEqual(before);
});

test("Show in Fleet returns to the remote card with local duplicate present @T0", async ({ page }, testInfo) => {
	// Four full page loads and four trips through a chat.
	test.slow();
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	const worker = { id: "store-214", mode: "chat" as const, parentSessionId: "store-orchestrator" };
	await installFakeAgent(page, { projectId: "store", projectName: "store", orchestrator: { mode: "chat" }, workers: [{ ...worker, title: "Local tax rounding", status: "needs_input", activity: "waiting_input" }] });
	await page.addInitScript(() => {
		localStorage.setItem("ao.remoteHosts", "true");
		const base = `${location.origin}/box`;
		const machine = { hostId: "build-box", label: "Build Mac", url: base, base };
		const { ao } = window as unknown as { ao: { remotes: Record<string, unknown> } };
		Object.assign(ao.remotes, { list: async () => [machine], connect: async () => machine });
	});
	const now = new Date().toISOString();
	const remoteWorker = { ...worker, projectId: "store", displayName: "Confirm tax rounding", kind: "worker", harness: "codex", status: "needs_input", activity: { state: "waiting_input", lastActivityAt: now }, parentHostId: "h_local", isTerminated: false, createdAt: now, updatedAt: now, prs: [] };
	const sent: string[] = [];
	await page.route("http://127.0.0.1:8080/api/v1/identity", (route) => route.fulfill({ json: { hostId: "h_local" } }));
	await page.route("**/box/api/v1/**", (route) => {
		const { pathname } = new URL(route.request().url());
		if (pathname.endsWith("/projects")) return route.fulfill({ json: { projects: [{ id: "store", name: "store", path: "/repos/store", kind: "single_repo" }] } });
		if (pathname.endsWith("/sessions")) return route.fulfill({ json: { sessions: [remoteWorker] } });
		if (pathname.endsWith("/sessions/store-214")) return route.fulfill({ json: { session: remoteWorker } });
		return route.fulfill({ status: 404, json: {} });
	});
	await page.route("**/api/v1/sessions/*/conversation{,?*}", (route) => route.fulfill({ json: { conversationId: "tax", sessionId: "store-214", harness: "codex", mode: "chat", controller: "ready", latestSequence: 0, oldestSequence: 0, hasMoreBefore: false, turns: [], messages: [], activities: [], settings: {} } }));
	await page.route("**/api/v1/sessions/*/conversation/models", (route) => route.fulfill({ json: { models: [], selected: {} } }));
	await page.route("**/api/v1/sessions/*/conversation/skills", (route) => route.fulfill({ json: { skills: [] } }));
	page.on("request", (request) => { if (request.method() === "POST" && /\/conversation\/(turns|messages)/.test(request.url())) sent.push(request.url()); });

	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const remote = tree.getByRole("treeitem", { name: /^Confirm tax rounding,/ });
	const local = tree.getByRole("treeitem", { name: /^Local tax rounding,/ });
	const needsYou = page.getByRole("button", { name: "Clear Needs you filter" });
	const chooseFromMap = async (submenu: RegExp, name: RegExp | string) => {
		await tree.click({ button: "right", position: { x: 4, y: 4 } });
		await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: submenu }).click();
		await page.getByRole("menuitemradio", { name }).click();
		await expect(page.getByRole("menu")).toHaveCount(0);
	};
	const showInFleet = async (hint: string, screenshot?: string) => {
		await expect(page).toHaveURL(/#\/host\/build-box\/project\/store\/session\/store-214$/);
		await page.getByRole("button", { name: "Add", exact: true }).click();
		const row = page.getByRole("menuitem", { name: new RegExp(`^Show in Fleet\\s*${hint}$`) });
		await expect(row).toBeVisible();
		if (screenshot) await page.screenshot({ path: testInfo.outputPath(screenshot) });
		await row.click();
	};
	const expectReturned = async () => {
		await expect(remote).toBeFocused();
		await expect(remote).toBeInViewport({ ratio: 1 });
		await expect(remote).toHaveAttribute("aria-selected", "true");
		await expect(local).toHaveAttribute("aria-selected", "false");
	};

	await page.goto("/#/projects/store");
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	await remote.focus();
	await page.keyboard.press("Shift+ArrowDown");
	const placed = await remote.evaluate((element: HTMLElement) => element.style.cssText);
	await chooseFromMap(/^Statuses/, /^Needs you/);
	await remote.dblclick();
	await expect(page).toHaveURL(/store-214$/);
	Object.assign(remoteWorker, { status: "working", activity: { state: "active", lastActivityAt: now } });
	await page.evaluate(() => window.__aoFakeAgent!.setStatus("store-214", "needs_input", "waiting_input"));
	await showInFleet("Clear Needs you to show this session", "show-in-fleet-menu.png");
	await expect(page).toHaveURL(/#\/projects\/store$/);
	await expectReturned();
	await expect(needsYou).toHaveCount(0);
	expect(await remote.evaluate((element: HTMLElement) => element.style.cssText)).toBe(placed);
	await page.screenshot({ path: testInfo.outputPath("show-in-fleet-returned.png") });

	Object.assign(remoteWorker, { status: "needs_input", activity: { state: "waiting_input", lastActivityAt: now } });
	await page.goto("/#/fleet");
	await page.reload();
	await expect(remote).toBeVisible();
	await chooseFromMap(/^Statuses/, /^Needs you/);
	await remote.dblclick();
	await showInFleet("Find this session on the map");
	await expect(page).toHaveURL(/#\/fleet$/);
	await expectReturned();
	await expect(needsYou).toBeVisible();

	await page.goto("/#/host/build-box/project/store/session/store-214");
	await page.reload();
	await showInFleet("Find this session on the map");
	await expect(page).toHaveURL(/#\/fleet$/);
	await expectReturned();
	await expect(needsYou).toHaveCount(0);

	Object.assign(remoteWorker, { status: "terminated", isTerminated: true });
	await page.goto("/#/host/build-box/project/store/session/store-214");
	await page.reload();
	await showInFleet("Find this session on the map", "show-in-fleet-ended-menu.png");
	await expect(page).toHaveURL(/#\/fleet$/);
	await expectReturned();
	expect(sent).toEqual([]);
});

test.describe("Needs you while another machine's waiting worker cannot be read", () => {
	type Machines = { list: "ok" | "fails"; connect: "ok" | "refused" };
	const machines = (page: Page, next: Partial<Machines>) => page.evaluate((change) => {
		Object.assign((window as unknown as { machines: Machines }).machines, change);
		window.dispatchEvent(new Event("ao:remote-hosts-changed"));
	}, next);

	test.beforeEach(async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
		await installFakeAgent(page, { projectId: "store", projectName: "store", orchestrator: { mode: "chat" }, workers: [{ id: "store-216", mode: "chat", parentSessionId: "store-orchestrator", title: "Fix checkout timeout", status: "working", activity: "active" }] });
		const now = new Date().toISOString();
		const waiting = { id: "store-214", mode: "chat", parentSessionId: "store-orchestrator", projectId: "store", displayName: "Confirm tax rounding", kind: "worker", harness: "codex", status: "needs_input", activity: { state: "waiting_input", lastActivityAt: now }, parentHostId: "h_local", isTerminated: false, createdAt: now, updatedAt: now, prs: [] };
		await page.route("http://127.0.0.1:8080/api/v1/identity", (route) => route.fulfill({ json: { hostId: "h_local" } }));
		await page.route("**/box/api/v1/**", (route) => {
			const { pathname } = new URL(route.request().url());
			if (pathname.endsWith("/projects")) return route.fulfill({ json: { projects: [{ id: "store", name: "store", path: "/repos/store", kind: "single_repo" }] } });
			if (pathname.endsWith("/sessions")) return route.fulfill({ json: { sessions: [waiting] } });
			return route.fulfill({ status: 404, json: {} });
		});
	});

	const start = (page: Page, first: Machines) => page.addInitScript((state) => {
		localStorage.setItem("ao.remoteHosts", "true");
		const base = `${location.origin}/box`;
		const machine = { hostId: "build-box", label: "Build Mac", url: base, base };
		const { ao } = window as unknown as { ao: { remotes: Record<string, unknown> } };
		Object.assign(window, { machines: state });
		Object.assign(ao.remotes, {
			list: async () => {
				if (state.list === "fails") throw new Error("Error invoking remote method 'remotes:list': SyntaxError: Unexpected end of JSON input");
				return [machine];
			},
			connect: async () => {
				if (state.connect === "refused") throw new Error(`Error invoking remote method 'remotes:connect': Error: host ${base} is unauthorized`);
				return machine;
			},
		});
	}, first);
	const tree = (page: Page) => page.getByRole("tree", { name: "Session hierarchy" });
	const waitingWorker = (page: Page) => tree(page).getByRole("treeitem", { name: /^Confirm tax rounding,/ });
	const openNeedsYou = async (page: Page, place: "Fleet page" | "project tab") => {
		await page.goto(place === "Fleet page" ? "/#/fleet" : "/#/projects/store");
		if (place === "project tab") await page.getByRole("button", { name: "Fleet", exact: true }).click();
		await expect(tree(page).getByRole("treeitem", { name: /^Fix checkout timeout,/ })).toBeVisible();
		await tree(page).click({ button: "right", position: { x: 4, y: 4 } });
		await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Statuses/ }).click();
		await page.getByRole("menuitemradio", { name: /^Needs you/ }).click();
		await expect(page.getByRole("menu")).toHaveCount(0);
	};
	const expectNoAllClear = async (page: Page, warning: string) => {
		const fleet = page.getByRole("region", { name: "Session fleet" });
		await expect(fleet.getByText(warning, { exact: true })).toBeVisible();
		await expect(fleet.getByRole("heading", { name: "No sessions here" })).toBeVisible();
		await expect(fleet.getByText(/Nothing needs you|is working|Confirm tax rounding/)).toHaveCount(0);
	};

	for (const place of ["Fleet page", "project tab"] as const) {
		test(`the ${place} says the saved machines could not be read, until they are @T0`, async ({ page }, testInfo) => {
			await start(page, { list: "fails", connect: "ok" });
			await openNeedsYou(page, place);
			await expectNoAllClear(page, "Could not load saved hosts.");
			await page.screenshot({ path: testInfo.outputPath("machine-list-failed.png") });
			await machines(page, { list: "ok" });
			await expect(waitingWorker(page)).toBeVisible();
		});

		test(`the ${place} names a machine that starts refusing access, until it is let in @T0`, async ({ page }, testInfo) => {
			await start(page, { list: "ok", connect: "ok" });
			await openNeedsYou(page, place);
			await expect(waitingWorker(page)).toBeVisible();
			await machines(page, { connect: "refused" });
			await expectNoAllClear(page, "Build Mac · Access rejected");
			await page.screenshot({ path: testInfo.outputPath("machine-refused.png") });
			await machines(page, { connect: "ok" });
			await expect(waitingWorker(page)).toBeVisible();
		});
	}
});

/** One project with five teams side by side, one of them under a closed manager. */
async function openTeams(page: Page, testInfo: TestInfo, { accounts = "Accounts team", install = installFakeAgent } = {}) {
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "light" });
	await install(page, { projectId: "store", projectName: "Storefront" });
	await page.addInitScript((accounts) => {
		const started = (day: number) => ({ createdAt: `2026-12-${day}T09:00:00Z`, updatedAt: `2026-12-${day}T09:00:00Z` });
		const session = (id: string, title: string, parentSessionId: string | undefined, more: Record<string, unknown> = {}) => ({
			id, title, parentSessionId, workspaceId: "store", workspaceName: "Storefront", provider: "codex", kind: "worker", mode: "chat", status: "working", prs: [], ...started(24), ...more,
		});
		const team = (id: string, title: string, workers: readonly string[], more: Record<string, unknown> = {}) => [
			session(id, title, "store-26", more),
			...workers.map((worker, index) => session(`${id}-${index}`, worker, id)),
		];
		const closed = { status: "terminated", isTerminated: true };
		const sessions: Record<string, unknown>[] = [
			session("store-5", "store-5", undefined, { kind: "orchestrator", ...started(20), ...closed }),
			session("store-26", "store-26", undefined, { kind: "orchestrator" }),
			...team("release", "Checkout release", ["Confirm tax rounding", "Check payment retries"], { parentSessionId: "store-5" }),
			...team("receipts", "Receipts team", ["Update receipt copy", "Rebuild invoice PDF"], closed),
			...team("search", "Search team", ["Rank exact matches", "Index new products"]),
			...team("accounts", accounts, ["Shorten the sign-up form", "Merge duplicate accounts"]),
			...team("mobile", "Mobile team", ["Fix the cart badge", "Load pictures sooner"]),
		];
		const controller = window.__aoFakeAgent!;
		const { snapshot } = controller;
		controller.snapshot = () => snapshot().map((project) => ({ ...(project as object), sessions: structuredClone(sessions) }));
		Object.assign(window, { giveManager: (id: string, managerSessionId: string | null, tell: boolean) => {
			const item = sessions.find((each) => each.id === id)!;
			const previous = item.managerSessionId ?? null;
			Object.assign(item, { managerSessionId: managerSessionId ?? undefined });
			if (tell) controller.emitCdc("session_updated", { sessionId: id });
			return previous;
		}, changeSession: (id: string, change: Record<string, unknown>) => {
			const item = sessions.find((each) => each.id === id);
			if (item) Object.assign(item, change);
			else sessions.push(session(id, id, undefined, change));
			controller.emitCdc(item ? "session_updated" : "session_created", { sessionId: id });
		} });
	}, accounts);
	await page.goto("/#/fleet");
	const tree = page.getByRole("tree", { name: "Session hierarchy" });
	const card = (title: string) => tree.locator(`[role="treeitem"][title="${title}"]`);
	const panel = page.getByRole("complementary", { name: "Session details" });
	const picture = async (name: string) => {
		// At the window's edge, so that no card is drawn as pointed at.
		await page.mouse.move(2, 798);
		for (const colorScheme of ["light", "dark"] as const) {
			await page.emulateMedia({ reducedMotion: "reduce", colorScheme });
			await expect(page.locator("html")).toHaveAttribute("data-theme", colorScheme);
			await page.screenshot({ path: testInfo.outputPath(`${name}-${colorScheme}.png`) });
		}
	};

	const titles = () => tree.getByRole("treeitem").evaluateAll((cards) => cards.map((element) => element.getAttribute("title")));
	const overlaps = () => tree.getByRole("treeitem").evaluateAll((cards) => {
		const boxes = cards.map((element) => element.getBoundingClientRect());
		return boxes.some((a, index) => boxes.slice(index + 1).some((b) => a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom));
	});
	return { tree, card, panel, picture, titles, overlaps };
}

/** Changes a manager as the service stores it; the page hears of it when told to. */
const giveManager = (page: Page, id: string, manager: string | null, tell: boolean) => page.evaluate(([id, manager, tell]) =>
	(window as unknown as { giveManager: (id: string, manager: string | null, tell: boolean) => string | null }).giveManager(id, manager, tell), [id, manager, tell] as const);

/** The service's answer to Change manager. */
const storeManagers = (page: Page) => page.route("http://127.0.0.1:8080/api/v1/sessions/*/manager", async (route) => {
	const { managerSessionId } = route.request().postDataJSON() as { managerSessionId: string | null };
	const id = new URL(route.request().url()).pathname.split("/").at(-2)!;
	await route.fulfill({ json: { managerSessionId, previousManagerSessionId: await giveManager(page, id, managerSessionId, false) } });
});

/** Changes a session as the service stores it, or starts it, and tells the page. */
const changeSession = (page: Page, id: string, change: Record<string, unknown>) => page.evaluate(([id, change]) =>
	(window as unknown as { changeSession: (id: string, change: Record<string, unknown>) => void }).changeSession(id, change), [id, change] as const);

/** A service that starts a task for a manager, as long as that manager is open. */
async function startsForManagers(page: Page, isClosed: (id: string) => boolean) {
	const early: (string | undefined)[] = [];
	const starts: Record<string, unknown>[] = [];
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const { pathname } = new URL(route.request().url());
		const path = pathname.replace("/api/v1", "");
		const body = () => route.request().postDataJSON() as Record<string, unknown>;
		if (path === "/coordination/capabilities") return route.fulfill({ json: { capabilities: ["spawn-manager"] } });
		if (path === "/access/check") return route.fulfill({ json: { allowed: true } });
		if (path === "/settings") return route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"] } });
		if (path === "/agents/chat/permission-modes") return route.fulfill({ json: { agents: [{ agent: "codex", modes: ["default", "accept-edits", "auto", "bypass-permissions"] }] } });
		if (path.startsWith("/agents/readiness")) return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex")] } });
		if (path === "/agents/codex/models") return route.fulfill({ json: { agent: "codex", selectionMode: "catalog", models: [{ id: "default", label: "Default", isDefault: true }], allowCustom: false } });
		if (path === "/projects/store") return route.fulfill({ json: { status: "ok", project: { id: "store", agent: "codex", config: { worker: { agent: "codex" } } } } });
		if (path === "/projects/store/tasks/prepare") return route.fulfill({ json: { taskPreparation: "prepared-1" } });
		if (path === "/sessions/prepared-1/attachments") return route.fulfill({ json: { paths: [".ao/attachments/totals.txt"] } });
		if (/^\/sessions\/[^/]+\/workspace\/paths$/.test(path)) return route.fulfill({ json: { paths: [], truncated: false } });
		if (path.endsWith("/agent") && route.request().method() === "PUT") {
			early.push(body().managerSessionId as string | undefined);
			return route.fulfill({ status: 204 });
		}
		if (path === "/orchestrators/delegate") {
			const start = body();
			starts.push(start);
			const manager = start.managerSessionId as string | undefined;
			if (manager && isClosed(manager)) return route.fulfill({ status: 409, json: { error: "conflict", code: "MANAGER_CLOSED", message: `Session ${manager} is closed. Name an open manager.` } });
			const workerId = `started-${starts.length}`;
			await changeSession(page, workerId, { title: String(start.brief).split("\n")[0], managerSessionId: manager });
			return route.fulfill({ status: 202, json: { ok: true, workerId } });
		}
		if (path.endsWith("/conversation")) {
			const at = "2026-12-24T09:00:00Z";
			return route.fulfill({ json: {
				conversationId: "started", sessionId: path.split("/")[2], harness: "codex", mode: "chat", controller: "ready", latestSequence: 1, oldestSequence: 1, hasMoreBefore: false,
				turns: [{ id: "t1", state: "completed", requestedAt: at, startedAt: at, completedAt: "2026-12-24T09:00:04Z" }],
				messages: [{ kind: "message", id: "m1", turnId: "t1", sequence: 1, revision: 0, role: "user", origin: "human", text: String(starts.at(-1)?.brief), streaming: false, createdAt: at }],
				activities: [], settings: {},
			} });
		}
		return route.fulfill({ json: { status: "ok" } });
	});
	return { early, starts };
}

test("Archive session in a card's menu archives it once confirmed, and the keyboard stays on the map @T0", async ({ page }, testInfo) => {
	const archived: string[] = [];
	let refuses = true;
	await page.route("http://127.0.0.1:8080/api/v1/sessions/*/kill", async (route) => {
		if (refuses) return route.fulfill({ status: 500, json: { code: "INTERNAL", message: "The service is shutting down." } });
		const id = new URL(route.request().url()).pathname.split("/").at(-2)!;
		archived.push(id);
		await changeSession(page, id, { status: "terminated", isTerminated: true });
		await route.fulfill({ json: {} });
	});
	const { tree, card } = await openTeams(page, testInfo);
	const worker = card("Confirm tax rounding");
	const question = page.getByRole("dialog", { name: "Are you sure you want to archive this session?" });
	const ask = async () => {
		await worker.click({ button: "right" });
		await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: "Archive session" }).click();
		await expect(question).toBeVisible();
	};

	await ask();
	await page.keyboard.press("Escape");
	await expect(question).toHaveCount(0);
	await expect(worker).toBeFocused();
	expect(archived).toEqual([]);

	const confirm = question.getByRole("button", { name: "Confirm, archive session" });
	await ask();
	await confirm.click();
	await expect(page.getByText("Could not archive Confirm tax rounding")).toBeVisible();
	await expect(page.getByText("The service is shutting down.")).toBeVisible();
	await expect(worker).toBeVisible();

	refuses = false;
	// Archive is this worker's first item, where Enter used to open search: pressing it again changes nothing.
	await worker.focus();
	await page.keyboard.press("Shift+F10");
	await expect(page.getByRole("menuitem", { name: "Archive session" })).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(question.getByRole("button", { name: "Cancel" })).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(question).toHaveCount(0);
	await expect(worker).toBeFocused();
	expect(archived).toEqual([]);

	await ask();
	await confirm.click();
	await expect(worker).toHaveCount(0);
	expect(archived).toEqual(["release-0"]);
	await expect.poll(() => tree.evaluate((map) => map.contains(document.activeElement))).toBe(true);
	await expect(card("Check payment retries")).toBeVisible();
});

test("New task for this manager starts a worker in that team, and says so when the manager has closed @T0", async ({ page }, testInfo) => {
	const closed = new Set<string>();
	const { early, starts } = await startsForManagers(page, (id) => closed.has(id));
	const { tree, card, panel, picture, titles, overlaps } = await openTeams(page, testInfo);
	const menu = page.getByRole("menu", { name: "Fleet options" });
	const entry = menu.getByRole("menuitem", { name: "New task for this manager" });
	const chip = page.getByRole("button", { name: /^Manager: .*\. Clear manager$/ });
	const task = page.getByRole("combobox", { name: "Message the agent" });
	const sendButton = page.getByRole("button", { name: "Send message", exact: true });
	const width = (value: number) => page.setViewportSize({ width: value, height: 800 });
	const pictures = async (name: string) => {
		for (const value of [700, 1280]) {
			await width(value);
			await picture(`${name}-${value}`);
		}
	};

	for (const value of [700, 1280]) {
		await width(value);
		await card("Checkout release").click({ button: "right" });
		await expect(entry).toBeVisible();
		await picture(`start-for-manager-menu-${value}`);
		await page.keyboard.press("Escape");
		await expect(menu).toHaveCount(0);
	}
	for (const title of ["Confirm tax rounding", "store-26"]) {
		await card(title).click({ button: "right" });
		await expect(menu).toBeVisible();
		await expect(entry).toHaveCount(0);
		await page.keyboard.press("Escape");
		await expect(menu).toHaveCount(0);
	}

	// By keyboard, for a manager that closes while New task is open.
	await card("Checkout release").focus();
	await page.keyboard.press("Shift+F10");
	await expect(entry).toBeVisible();
	await page.keyboard.press("ArrowDown");
	// The menu moves the keyboard a moment after the key.
	await expect(entry).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(chip).toHaveAccessibleName("Manager: Checkout release. Clear manager");
	await expect.poll(() => early).toEqual(["release"]);
	await pictures("start-for-manager-chip");
	await page.getByRole("button", { name: "Goal", exact: true }).click();
	await page.getByRole("textbox", { name: "Goal" }).fill("Totals match the receipt");
	await page.getByRole("combobox", { name: "Time limit" }).click();
	await page.getByRole("option", { name: "2 hours" }).click();
	await page.locator('input[type="file"]').first().setInputFiles({ name: "totals.txt", mimeType: "text/plain", buffer: Buffer.from("12.50") });
	await task.fill("Round the cart total");
	closed.add("release");
	await changeSession(page, "release", { status: "terminated", isTerminated: true });
	await expect(chip).toBeVisible();
	await sendButton.click();
	await expect(page.getByText("Checkout release is closed. Clear the manager to start this task without one.")).toHaveCount(1);
	await expect(page.getByText("Name an open manager")).toHaveCount(0);
	await expect(chip).toBeEnabled();
	await expect(task).toContainText("Round the cart total");
	await expect(page.getByRole("textbox", { name: "Goal" })).toHaveValue("Totals match the receipt");
	await expect(page.getByText("totals.txt", { exact: true }).first()).toBeVisible();
	await pictures("start-for-manager-refused");

	// Without a manager it starts, on the same prepared workspace.
	await chip.click();
	await expect(chip).toHaveCount(0);
	await expect(task).toContainText("Round the cart total");
	await expect.poll(() => early.at(-1)).toBeUndefined();
	await expect(sendButton).toBeEnabled();
	await sendButton.click();
	await expect(page).toHaveURL(/started-2/);
	expect(starts).toHaveLength(2);
	expect(starts[0]).toMatchObject({ managerSessionId: "release", taskPreparation: "prepared-1", goal: "Totals match the receipt", timeboxSeconds: 7200 });
	expect(starts[1]).toMatchObject({ taskPreparation: "prepared-1", goal: "Totals match the receipt", timeboxSeconds: 7200 });
	expect(starts[1]).not.toHaveProperty("managerSessionId");
	expect(starts[0]!.brief).toContain("Round the cart total");
	expect(starts[0]!.brief).toContain(".ao/attachments/totals.txt");
	expect(starts[1]!.brief).toBe(starts[0]!.brief);

	// For an open manager, and back to Fleet from the sidebar.
	const fleet = page.getByRole("button", { name: "Session fleet", exact: true });
	await fleet.click();
	await card("Search team").click({ button: "right" });
	await entry.click();
	await task.fill("Rank new products first");
	await expect(sendButton).toBeEnabled();
	await sendButton.click();
	await expect(page).toHaveURL(/started-3/);
	expect(starts[2]).toMatchObject({ managerSessionId: "search" });
	await fleet.click();
	await expect(card("Rank new products first")).toHaveCount(1);
	const all = await titles();
	expect(all.slice(all.indexOf("Search team"), all.indexOf("Search team") + 4)).toEqual(["Search team", "Rank exact matches", "Index new products", "Rank new products first"]);
	await card("Rank new products first").click();
	await expect(panel.getByText("Reports to Search team", { exact: true })).toBeVisible();
	await expect(tree).toBeVisible();
	expect(await overlaps()).toBe(false);
	await pictures("start-for-manager-back");
});

for (const folder of [undefined, "Invoices and refunds"]) test(`a long manager name with quotes breaks no line in New task${folder ? ", beside a sidebar folder" : ""} @T0`, async ({ page }, testInfo) => {
	const name = 'The "print & <export>" team that also looks after invoices, receipts and refunds';
	expect(name).toHaveLength(80);
	const { starts } = await startsForManagers(page, () => true);
	if (folder) await showNewSidebar(page);
	const { picture } = await openTeams(page, testInfo);
	await changeSession(page, "search", { title: name });
	await expect(page.locator(`[role="treeitem"][title='${name}']`)).toHaveCount(1);
	await page.locator(`[role="treeitem"][title='${name}']`).click({ button: "right" });
	await page.getByRole("menuitem", { name: "New task for this manager" }).click();
	const chip = page.getByRole("button", { name: `Manager: ${name}. Clear manager`, exact: true });
	const task = page.getByRole("combobox", { name: "Message the agent" });
	if (folder) await startInNewFolder(page, folder);
	await task.fill("Rank new products first");
	await expect(page.getByRole("button", { name: "Send message", exact: true })).toBeEnabled();
	await page.getByRole("button", { name: "Send message", exact: true }).click();
	const sentence = page.getByText(`${name} is closed. Clear the manager to start this task without one.`, { exact: true });
	await expect(sentence).toBeVisible();
	expect(starts).toHaveLength(1);
	const project = page.getByRole("button", { name: "Project: Storefront" });
	const folderPicker = page.getByRole("button", { name: `Folder: ${folder}`, exact: true });
	await expect(folderPicker).toHaveCount(folder ? 1 : 0);
	for (const width of [700, 1280]) {
		await page.setViewportSize({ width, height: 800 });
		// Measured only once the sidebar has stopped sliding.
		const measure = async () => Promise.all([chip, sentence, folder ? folderPicker : project].map((each) => each.boundingBox()));
		let last = await measure();
		await expect.poll(async () => {
			const before = JSON.stringify(last);
			last = await measure();
			return JSON.stringify(last) === before;
		}, { intervals: [150] }).toBe(true);
		const [box, line, beside] = last;
		if (folder) expect(await folderPicker.getByText(folder, { exact: true }).evaluate((label) => label.scrollWidth <= label.clientWidth)).toBe(true);
		expect(box!.height).toBeLessThanOrEqual(24);
		expect(Math.abs(box!.y + box!.height / 2 - (beside!.y + beside!.height / 2))).toBeLessThanOrEqual(2);
		expect(box!.x).toBeGreaterThanOrEqual(beside!.x + beside!.width);
		for (const each of [box!, line!]) expect(each.x + each.width).toBeLessThanOrEqual(width);
		expect(await sentence.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
		// The last thing in the row under the box, which the others would push out.
		await expect(page.getByRole("button", { name: "Phone connected" })).toBeVisible();
		expect(await chip.evaluate((element) => {
			const row = element.closest(".chat-composer-tray")!;
			return row.scrollWidth - row.clientWidth;
		})).toBe(0);
		await picture(`start-for-manager-long-name${folder ? "-folder" : ""}-${width}`);
	}
});

test("a long folder name leaves room for Phone connected in New task with and without a manager @T0", async ({ page }, testInfo) => {
	const folder = "Invoices".repeat(10);
	const manager = "Accounts".repeat(10);
	await startsForManagers(page, () => false);
	await showNewSidebar(page);
	const { card } = await openTeams(page, testInfo, { accounts: manager });
	await card(manager).click({ button: "right" });
	await page.getByRole("menuitem", { name: "New task for this manager" }).click();
	await startInNewFolder(page, folder);

	const chip = page.getByRole("button", { name: `Manager: ${manager}. Clear manager`, exact: true });
	const picker = page.getByRole("button", { name: `Folder: ${folder}`, exact: true });
	const label = picker.getByText(folder, { exact: true });
	const phone = page.getByRole("button", { name: "Phone connected" });
	for (const withManager of [true, false]) {
		if (!withManager) await chip.click();
		await expect(chip).toHaveCount(withManager ? 1 : 0);
		for (const width of [700, 1280]) {
			await page.setViewportSize({ width, height: 800 });
			await expect(phone).toBeInViewport({ ratio: 1 });
			await expect(label).toHaveCSS("text-overflow", "ellipsis");
			expect(await label.evaluate((name) => name.clientWidth > 0 && name.scrollWidth > name.clientWidth)).toBe(true);
			expect(await phone.evaluate((button) => {
				const row = button.closest(".chat-composer-tray")!;
				return row.scrollWidth === row.clientWidth && button.getBoundingClientRect().right <= row.getBoundingClientRect().right;
			})).toBe(true);
		}
	}
});

test("Fleet draws each session under its manager and says who gets a closed manager's reports @T0", async ({ page }, testInfo) => {
	const { tree, card, panel, picture, titles, overlaps } = await openTeams(page, testInfo);
	// The old orchestrator has left the map; the team it started stands under the current one.
	await expect(card("Checkout release")).toHaveAttribute("aria-level", "4");
	await expect(card("store-5")).toHaveCount(0);
	// Without the ID, which does not fit; the spoken label has it.
	const goTo = card("Receipts team").getByText("Reports go to Orchestrator", { exact: true });
	const isWhole = () => goTo.evaluate((line) => line.scrollWidth <= line.clientWidth);
	await expect(goTo).toBeVisible();
	expect(await isWhole()).toBe(true);
	await expect(card("Receipts team")).toHaveAccessibleName(/, Reports go to Orchestrator · store-26/);
	await picture("closed-manager-map-1280");
	await expect(tree.getByRole("treeitem")).toHaveCount(18);
	expect(await overlaps()).toBe(false);

	for (const [name, title, lines] of [
		["old-orchestrator", "Checkout release", ["Reports to Orchestrator · store-26", "Spawned by Orchestrator · store-5 · Archived"]],
		["closed-manager", "Update receipt copy", ["Reports to Orchestrator · store-26", "Spawned by Receipts team · Archived"]],
	] as const) {
		await page.setViewportSize({ width: 1280, height: 800 });
		await card(title).click();
		for (const line of lines) await expect(panel.getByText(line, { exact: true })).toBeVisible();
		for (const width of [1280, 700]) {
			await page.setViewportSize({ width, height: 800 });
			await expect(panel).toHaveCSS("position", width === 700 ? "absolute" : "static");
			await picture(`${name}-${width}`);
		}
		await page.keyboard.press("Escape");
		await expect(panel).toHaveCount(0);
		expect(await isWhole()).toBe(true);
		await picture(`${name}-map-700`);
	}

	// A manager changed elsewhere is drawn without a click, at the end of the new team.
	await giveManager(page, "search-0", "mobile", true);
	await expect.poll(async () => (await titles()).slice(-4)).toEqual(["Mobile team", "Fix the cart badge", "Load pictures sooner", "Rank exact matches"]);
});

test("Change manager works from Team list, tells two managers with one name apart, and moves no card in My layout @T0", async ({ page }, testInfo) => {
	await page.route("http://127.0.0.1:8080/api/v1/access/check", (route) => route.fulfill({ json: { allowed: true } }));
	await storeManagers(page);
	const { tree, card, panel, picture } = await openTeams(page, testInfo, { accounts: "Search team" });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	const picker = page.getByRole("dialog", { name: "Change manager" });
	const open = async (on: Locator) => {
		await on.click({ button: "right" });
		await menu.getByRole("menuitem", { name: "Change manager" }).click();
		await expect(picker.getByRole("combobox", { name: "Search fleet" })).toBeFocused();
	};
	const groupAs = async (from: Locator, name: string) => {
		await from.click({ button: "right", position: { x: 4, y: 4 } });
		await menu.getByRole("menuitem", { name: /^Group sessions/ }).click();
		await page.getByRole("menuitemradio", { name }).click();
		await expect(menu).toHaveCount(0);
	};
	await expect(card("Confirm tax rounding")).toBeVisible();
	const resting = (await tree.getAttribute("data-zoom"))!;

	// Two managers have one name, so the list adds their IDs, and the choice goes to the right one.
	await open(card("Confirm tax rounding"));
	await expect(picker.getByRole("option", { name: /^Search team/ })).toHaveText([/Manager · Working · search$/, /Manager · Working · accounts$/]);
	await picture("change-manager-same-name-1280");
	await page.keyboard.press("Escape");

	// From Team list, which stays open.
	await groupAs(tree, "Team list");
	const row = (title: string) => page.locator("button[aria-pressed]").filter({ hasText: new RegExp(`^${title}`) });
	await open(row("Confirm tax rounding"));
	await picture("change-manager-in-team-list-1280");
	await picker.getByRole("option", { name: /^Search team.*accounts$/ }).click();
	await expect(page.getByText("Moved to Search team")).toBeVisible();
	await expect(row("Confirm tax rounding")).toBeFocused();
	await expect(row("Confirm tax rounding")).toHaveAttribute("aria-pressed", "true");
	await expect(panel.getByText(/^Reports to Search team/)).toBeVisible();
	const rows = await page.locator("button[aria-pressed]").evaluateAll((items) => items.map((item) => item.textContent ?? ""));
	const at = (title: string) => rows.findIndex((text) => text.startsWith(title));
	expect(at("Confirm tax rounding")).toBe(at("Merge duplicate accounts") + 1);
	await picture("change-manager-in-team-list-moved-1280");
	await page.getByRole("button", { name: "Undo" }).click();
	await expect(panel.getByText("Reports to Checkout release", { exact: true })).toBeVisible();

	// In My layout the person has placed the cards: only the line goes to the new manager.
	await groupAs(page.getByRole("region", { name: "Session fleet" }), "By manager");
	// Escape needs the keyboard back on the map, and a card moved before the wider map has settled keeps the wrong zoom.
	await expect(card("Confirm tax rounding")).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(panel).toHaveCount(0);
	await expect(tree).toHaveAttribute("data-zoom", resting);
	await card("Check payment retries").focus();
	await page.keyboard.press("Shift+ArrowDown");
	const places = () => tree.getByRole("treeitem").evaluateAll((items) =>
		Object.fromEntries(items.map((item) => [item.getAttribute("aria-label")?.split(",")[0], `${(item as HTMLElement).style.left} ${(item as HTMLElement).style.top}`])));
	const placed = await places();
	await open(card("Confirm tax rounding"));
	await picker.getByRole("option", { name: /^Mobile team/ }).click();
	await expect(page.getByText("Moved to Mobile team")).toBeVisible();
	await expect(panel.getByText("Reports to Mobile team", { exact: true })).toBeVisible();
	expect(await places()).toEqual(placed);
	await picture("change-manager-my-layout-1280");
});

for (const list of ["Team list", "By status"]) test(`after Change manager from ${list} the worker stays selected and in view, and Back returns to its new team @T0`, async ({ page }, testInfo) => {
	await page.route("http://127.0.0.1:8080/api/v1/access/check", (route) => route.fulfill({ json: { allowed: true } }));
	await storeManagers(page);
	const { tree, panel } = await openTeams(page, testInfo);
	// Low enough that the list has to scroll.
	await page.setViewportSize({ width: 1280, height: 420 });
	const menu = page.getByRole("menu", { name: "Fleet options" });
	const row = (title: string) => page.locator("button[aria-pressed]").filter({ hasText: new RegExp(`^${title}`) });
	const worker = row("Confirm tax rounding");
	const choose = async (from: Locator, submenu: RegExp, choice: RegExp) => {
		await from.click({ button: "right", position: { x: 4, y: 4 } });
		await menu.getByRole("menuitem", { name: submenu }).click();
		await page.getByRole("menuitemradio", { name: choice }).click();
		await expect(menu).toHaveCount(0);
	};
	const moveToMobileTeam = async () => {
		await worker.click({ button: "right" });
		await menu.getByRole("menuitem", { name: "Change manager" }).click();
		await page.getByRole("dialog", { name: "Change manager" }).getByRole("option", { name: /^Mobile team/ }).click();
	};
	const expectUnder = async (manager: string) => {
		await expect(panel.getByText(`Reports to ${manager}`, { exact: true })).toBeVisible();
		await expect(worker).toHaveAttribute("aria-pressed", "true");
		await expect(worker).toBeFocused();
		await expect(worker).toBeInViewport({ ratio: 1 });
	};
	await choose(tree, /^Group sessions/, new RegExp(`^${list}`));

	await moveToMobileTeam();
	await expectUnder("Mobile team");
	await page.getByRole("button", { name: "Undo" }).click();
	await expectUnder("Checkout release");
	await moveToMobileTeam();
	await expectUnder("Mobile team");

	await choose(worker, /^Focus a team/, /^Mobile team/);
	const expectOnlyMobileTeam = async () => {
		await expect(page.getByRole("button", { name: "All teams" })).toBeVisible();
		await expect(row("Load pictures sooner")).toHaveCount(1);
		for (const other of ["Check payment retries", "Rank exact matches"]) await expect(row(other)).toHaveCount(0);
	};
	await expectOnlyMobileTeam();
	await worker.dblclick();
	await expect(page).toHaveURL(/sessions\/release-0/);
	// Until it has left, Back only shows the same page again.
	await expect(worker).toHaveCount(0);
	await page.goBack();
	await expectOnlyMobileTeam();
	await expectUnder("Mobile team");
	await page.screenshot({ path: testInfo.outputPath("back-in-the-new-team.png") });
});
