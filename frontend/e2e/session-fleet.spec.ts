import { expect, test } from "@playwright/test";
import { installFakeAgent, installFakeBridge } from "./support/fake-bridge";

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
	// The project's own search field narrows its Fleet tab: the match stays with the cards that lead to it.
	const rowCount = await page.getByRole("tree", { name: "Session hierarchy" }).getByRole("treeitem").count();
	await page.getByRole("searchbox", { name: "Search through board" }).fill("reviewer feedback");
	await expect(page.getByRole("tree", { name: "Session hierarchy" }).getByRole("treeitem")).toHaveCount(4);
	await expect(page.getByRole("treeitem", { name: /^Build screenshot-ready dashboard data, Manager/ })).toBeVisible();
	await expect(details.getByText(/CI:/)).toBeVisible();
	// A state button narrows it further, and a second press lets go.
	const working = page.getByRole("group", { name: "Show one state" }).getByRole("button", { name: /^Working/ });
	await working.click();
	await expect(page.getByText("No sessions match.")).toBeVisible();
	await working.click();
	await page.getByRole("searchbox", { name: "Search through board" }).fill("");
	await expect(page.getByRole("tree", { name: "Session hierarchy" }).getByRole("treeitem")).toHaveCount(rowCount);
	await expect(page.getByRole("searchbox", { name: "Search fleet" })).toHaveCount(0);
	await page.setViewportSize({ width: 640, height: 900 });
	await page.emulateMedia({ colorScheme: "light" });
	await expect(page.getByRole("button", { name: "Open session" })).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("fleet-narrow.png"), fullPage: true });
	await page.getByRole("button", { name: "Open session" }).click();
	await expect(page).toHaveURL(/sessions\/demo-needs-input/);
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
