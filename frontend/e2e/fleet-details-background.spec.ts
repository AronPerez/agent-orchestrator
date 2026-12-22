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
