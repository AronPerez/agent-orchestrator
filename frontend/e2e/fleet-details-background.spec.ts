import { expect, test, type Locator, type Page } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";

test.use({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" });

async function openDetails(page: Page, theme: "dark" | "light", width: number) {
	await page.setViewportSize({ width, height: 700 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await installFakeAgent(page, {
		platform: "MacIntel",
		projectId: "marigold-tools",
		projectName: "Marigold tools",
		workers: [
			{ id: "seed-columns", title: "Arrange seed planner columns", branch: "fix/seed-columns" },
			{ id: "watering-list", title: "Tidy the watering checklist", branch: "fix/watering-list" },
			{ id: "harvest-summary", title: "Polish the harvest summary", branch: "fix/harvest-summary" },
		],
	});
	await page.addInitScript((theme) => {
		localStorage.setItem("ao.theme", theme);
		localStorage.setItem("ao.windowTranslucency", "true");
	}, theme);
	await page.goto("/#/fleet");
	await expect(page.locator("html")).toHaveCSS("color-scheme", theme);
	await expect(page.locator("html")).toHaveAttribute("data-window-translucent", "true");
	await page.getByRole("treeitem", { name: /^Arrange seed planner columns,/ }).click();
	const panel = page.getByRole("complementary", { name: "Session details" });
	await expect(panel).toBeVisible();
	await expect(panel.getByRole("button", { name: "Open session", exact: true })).toBeVisible();
	return panel;
}

async function readPaint(panel: Locator) {
	return panel.evaluate((element) => {
		const style = getComputedStyle(element);
		const context = document.createElement("canvas").getContext("2d")!;
		context.fillStyle = style.backgroundColor;
		context.fillRect(0, 0, 1, 1);
		return {
			background: style.backgroundColor,
			pageColor: style.getPropertyValue("--color-bg-primary").trim(),
			solidColor: style.getPropertyValue("--solid-bg-primary").trim(),
			alpha: context.getImageData(0, 0, 1, 1).data[3],
		};
	});
}

for (const theme of ["dark", "light"] as const) {
	test(`@P0 Fleet details cover the narrow canvas with an opaque background: ${theme}`, async ({ page }, testInfo) => {
		const panel = await openDetails(page, theme, 900);
		expect(await panel.evaluate((element) => element.parentElement!.clientWidth)).toBeLessThan(720);
		await expect(panel).toHaveCSS("position", "absolute");
		await page.screenshot({ path: testInfo.outputPath(`fleet-details-${theme}-narrow.png`), animations: "disabled", fullPage: true });
		const paint = await readPaint(panel);
		expect(paint.alpha, JSON.stringify(paint)).toBe(255);
	});
}

test("@P0 Fleet details keep the wide dark canvas background unchanged", async ({ page }, testInfo) => {
	const panel = await openDetails(page, "dark", 1400);
	expect(await panel.evaluate((element) => element.parentElement!.clientWidth)).toBeGreaterThan(720);
	await expect(panel).toHaveCSS("position", "static");
	await expect(panel).toHaveCSS("width", "340px");
	await page.screenshot({ path: testInfo.outputPath("fleet-details-dark-wide.png"), animations: "disabled", fullPage: true });
	const paint = await readPaint(panel);
	expect(paint.pageColor).toBe("transparent");
	expect(paint.alpha, JSON.stringify(paint)).toBe(0);
});

/** What the screen shows at a point, where a see-through window's own tint counts too. */
async function pixel(page: Page, x: number, y: number) {
	const png = (await page.screenshot({ clip: { x, y, width: 1, height: 1 } })).toString("base64");
	return page.evaluate(async (png) => {
		const image = new Image();
		image.src = `data:image/png;base64,${png}`;
		await image.decode();
		const context = document.createElement("canvas").getContext("2d")!;
		context.drawImage(image, 0, 0);
		return [...context.getImageData(0, 0, 1, 1).data].slice(0, 3);
	}, png);
}

for (const theme of ["dark", "light"] as const) for (const translucent of [true, false]) {
	test(`Team list's held manager row and narrow details have the list's colour: ${theme}, ${translucent ? "translucent" : "solid"} window @T0`, async ({ page }) => {
		// Low enough that a team scrolls under its manager.
		await page.setViewportSize({ width: 1280, height: 280 });
		await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
		await installFakeAgent(page, {
			platform: "MacIntel",
			projectId: "marigold-tools",
			projectName: "Marigold tools",
			workers: ["Garden", "Kitchen"].flatMap((name) => [
				{ id: name, title: `${name} manager`, parentSessionId: "marigold-tools-orchestrator" },
				...[1, 2, 3, 4].map((index) => ({ id: `${name}-${index}`, title: `${name} worker ${index}`, parentSessionId: name })),
			]),
		});
		await page.addInitScript(([theme, translucent]) => {
			localStorage.setItem("ao.theme", theme!);
			localStorage.setItem("ao.windowTranslucency", translucent!);
		}, [theme, String(translucent)]);
		await page.goto("/#/fleet");
		await expect(page.locator("html")).toHaveCSS("color-scheme", theme);
		await expect(page.locator("html[data-window-translucent=true]")).toHaveCount(translucent ? 1 : 0);
		const tree = page.getByRole("tree", { name: "Session hierarchy" });
		await expect(tree.getByRole("treeitem", { name: /^Garden manager/ })).toBeVisible();
		await tree.click({ button: "right", position: { x: 12, y: 12 } });
		await page.getByRole("menu", { name: "Fleet options" }).getByRole("menuitem", { name: /^Group sessions/ }).click();
		await page.getByRole("menuitemradio", { name: "Team list" }).click();

		const row = (name: string) => page.locator("button[aria-pressed]").filter({ hasText: new RegExp(`^${name}`) });
		// No opaque colour follows a see-through window's material exactly, so a step or two apart is the same.
		const furthest = (one: number[], other: number[]) => Math.max(...one.map((part, index) => Math.abs(part - other[index]!)));
		await row("Kitchen worker 4").focus();
		const held = page.locator("h3").filter({ has: row("Kitchen manager") });
		await expect.poll(async () => (await readPaint(held)).alpha).toBe(255);
		const box = (await row("Kitchen manager").boundingBox())!;
		const list = await pixel(page, box.x - 6, box.y + 20);
		expect(furthest(await pixel(page, box.x + box.width - 10, box.y + 20), list)).toBeLessThanOrEqual(3);

		await page.setViewportSize({ width: 700, height: 480 });
		await row("Kitchen worker 2").click();
		const panel = page.getByRole("complementary", { name: "Session details" });
		await expect(panel).toHaveCSS("position", "absolute");
		expect((await readPaint(panel)).alpha).toBe(255);
		const cover = (await panel.boundingBox())!;
		expect(furthest(await pixel(page, cover.x + 4, cover.y + cover.height - 20), list)).toBeLessThanOrEqual(3);
	});
}
