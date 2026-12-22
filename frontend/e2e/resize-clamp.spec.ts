import { expect, test, type Page } from "@playwright/test";
import { openInspector } from "./support/open-inspector";

// Dragging a panel edge must clamp at the panel's minimum width — never
// auto-collapse. Collapse belongs to the explicit controls only (⌘B / topbar
// buttons). The clamp lives in useResizable (sidebar + inspector).

test("@P0 sidebar content width stays fixed when opening a project and returning home", async ({ page }) => {
	await page.goto("/");
	const project = page.locator('[data-sidebar="menu-button"]').filter({ hasText: "ao-demo" }).first();
	await expect(project).toBeVisible();
	const content = page.locator('[data-slot="sidebar-inner"]');
	const width = await content.evaluate((el) => el.getBoundingClientRect().width);

	await project.click();
	await expect(page).toHaveURL(/projects\/ao-demo/);
	expect(await content.evaluate((el) => el.getBoundingClientRect().width)).toBe(width);

	await page.goBack();
	await expect(page).not.toHaveURL(/projects\//);
	expect(await content.evaluate((el) => el.getBoundingClientRect().width)).toBe(width);
});

async function dragPointer(page: Page, from: { x: number; y: number }, to: { x: number; y: number }) {
	await page.mouse.move(from.x, from.y);
	await page.mouse.down();
	// Multiple steps so rrp/useResizable see a realistic pointermove stream.
	await page.mouse.move(to.x, to.y, { steps: 8 });
	await page.mouse.up();
}

test("sidebar drag stops at its minimum width instead of collapsing @T0", async ({ page }) => {
	await page.goto("/");

	const sidebar = page.locator('[data-slot="sidebar"]');
	await expect(sidebar).toHaveAttribute("data-state", "expanded");

	// On macOS and Linux the floor keeps the title bar navigation clear of the
	// center panel (see measureSidebarMinWidth in Sidebar.tsx) and is never below
	// 200px, so wait until the navigation has a width before dragging.
	const nav = page.locator('[data-slot="titlebar-nav"]');
	await expect(nav).toBeVisible();
	const handle = page.getByTestId("resize-handle");
	const readWidth = () =>
		page.evaluate(() =>
			Number.parseFloat(
				document.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')?.style.getPropertyValue("--ao-sidebar-w") ?? "",
			),
		);
	const dragHandle = async (toX: (handleX: number) => number) => {
		const box = await handle.boundingBox();
		if (!box) throw new Error("sidebar resize handle not visible");
		const x = box.x + box.width / 2;
		const y = box.y + box.height / 2;
		await dragPointer(page, { x, y }, { x: toX(x), y });
	};

	// Widen first, so that reaching the floor always takes a drag that works.
	const initial = await readWidth();
	await dragHandle((x) => x + 60);
	const widened = await readWidth();
	expect(widened).toBeGreaterThan(initial);

	// Drag far past the floor, all the way to the window edge. It must clamp
	// (never collapse), and dragging into the edge again must land on the same
	// floor.
	await dragHandle(() => 0);
	await expect(sidebar).toHaveAttribute("data-state", "expanded");
	const floor = await readWidth();
	expect(floor).toBeGreaterThanOrEqual(200);
	expect(floor).toBeLessThanOrEqual(initial);
	// The painted sidebar follows, with the navigation still inside its edge.
	const panel = page.locator('[data-slot="sidebar-container"]');
	await expect.poll(async () => (await panel.boundingBox())?.width).toBeCloseTo(floor, 0);
	const panelBox = await panel.boundingBox();
	const navBox = await nav.boundingBox();
	if (!panelBox || !navBox) throw new Error("sidebar or title bar navigation not visible after drag");
	expect(navBox.x + navBox.width).toBeLessThan(panelBox.x + panelBox.width);
	await dragHandle(() => 0);
	await expect(sidebar).toHaveAttribute("data-state", "expanded");
	expect(await readWidth()).toBe(floor);

	// The explicit toggle still collapses, and the floor is the width that was
	// stored.
	await nav.getByRole("button", { name: "Collapse sidebar", exact: true }).focus();
	await page.keyboard.press("ControlOrMeta+b");
	await expect(sidebar).toHaveAttribute("data-state", "collapsed");
	expect(await page.evaluate(() => window.localStorage.getItem("ao-sidebar-w"))).toBe(String(floor));
});

test("inspector drag stops at minSize instead of collapsing; buttons still toggle", async ({ page }) => {
	// A worker session from the dev:web mock dataset (lib/mock-data.ts).
	await page.goto("/#/projects/ao-demo/sessions/demo-working");

	const inspector = await openInspector(page);

	const handle = page.getByTestId("inspector-resize-handle");
	const handleBox = await handle.boundingBox();
	const groupBox = await page.locator("#session-workspace").boundingBox();
	if (!handleBox || !groupBox) throw new Error("session split not visible");
	const y = handleBox.y + handleBox.height / 2;

	// Drag the handle all the way to the right edge: the rail must clamp at
	// its minimum width, not snap away.
	await dragPointer(
		page,
		{ x: handleBox.x + handleBox.width / 2, y },
		{ x: groupBox.x + groupBox.width - 2, y },
	);

	await expect(inspector).toBeVisible();
	const inspectorBox = await inspector.boundingBox();
	if (!inspectorBox) throw new Error("inspector hidden after drag");
	expect(inspectorBox.width).toBeGreaterThanOrEqual(340);

	// The explicit control still collapses…
	await page.getByRole("button", { name: "Close inspector panel" }).click();
	await expect(inspector).toBeHidden();

	// …and the explicit control reopens it.
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(inspector).toBeVisible();

	// Reopened rail must again refuse to drag-collapse.
	const reopenedHandleBox = await handle.boundingBox();
	if (!reopenedHandleBox) throw new Error("handle not visible after reopen");
	await dragPointer(
		page,
		{ x: reopenedHandleBox.x + reopenedHandleBox.width / 2, y },
		{ x: groupBox.x + groupBox.width - 2, y },
	);
	await expect(inspector).toBeVisible();
});
