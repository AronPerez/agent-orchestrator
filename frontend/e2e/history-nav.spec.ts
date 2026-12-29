import { expect, test } from "@playwright/test";
import { installFakeAgent, installFakeBridge } from "./support/fake-bridge";

test.use({
	userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36",
});

test("titlebar arrows traverse home history and discard forward entries on push @T0", async ({ page }) => {
	await installFakeAgent(page, { platform: "MacIntel", projectId: "history-project", projectName: "History project" });
	await page.goto("/");
	const nav = page.locator('[data-slot="titlebar-nav"]');
	const back = nav.getByRole("button", { name: "Go back", exact: true });
	const forward = nav.getByRole("button", { name: "Go forward", exact: true });
	await expect(back).toBeVisible();
	await expect(forward).toBeVisible();
	await expect(back).toBeDisabled();
	await expect(forward).toBeDisabled();

	await page.locator('[data-sidebar="menu-button"]').filter({ hasText: "History project" }).first().click();
	await expect(page).toHaveURL(/projects\/history-project(\/sessions\/history-project-orchestrator)?$/);
	await expect(forward).toBeDisabled();
	await expect(back).toBeEnabled();

	await back.focus();
	await expect(back).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(page).not.toHaveURL(/projects\/history-project/);
	await expect(back).toBeDisabled();
	await expect(forward).toBeEnabled();
	await forward.click();
	await expect(page).toHaveURL(/projects\/history-project(\/sessions\/history-project-orchestrator)?$/);
	await expect(forward).toBeDisabled();

	await back.click();
	await expect(forward).toBeEnabled();
	await page.getByRole("button", { name: "Automations", exact: true }).click();
	await expect(page).toHaveURL(/automations$/);
	await expect(forward).toBeDisabled();
});

test("Back from a session returns to the view and the worker it was opened from @T0", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeBridge(page);
	const boardTab = page.getByRole("button", { name: "Board", exact: true });
	const fleetTab = page.getByRole("button", { name: "Fleet", exact: true }).and(page.locator("[aria-pressed]"));
	const back = page.getByRole("button", { name: "Go back", exact: true });
	const worker = page.getByRole("treeitem", { name: /^Resolve reviewer feedback on terminal polish, Worker/ });
	// The address changes before the session has loaded; until then the page is still the one being left.
	const expectInSession = async () => {
		await expect(page).toHaveURL(/\/sessions\//);
		await expect(page.getByTestId(/^(board|fleet-page)$/)).toHaveCount(0);
	};
	const expectPicked = async () => {
		await expect(worker).toHaveAttribute("aria-selected", "true");
		await expect(worker).toBeFocused();
		await expect(worker).toBeInViewport({ ratio: 1 });
	};

	await page.goto("/#/projects/ao-demo");
	const projectUrl = page.url();
	await fleetTab.click();
	await worker.dblclick();
	await expectInSession();
	await back.click();
	await expect(page).toHaveURL(projectUrl);
	await expect(fleetTab).toHaveAttribute("aria-pressed", "true");
	await expectPicked();

	await page.getByRole("group", { name: "Selected session" }).getByRole("button", { name: "Reply" }).click();
	await expectInSession();
	await page.goBack();
	await expect(page).toHaveURL(projectUrl);
	await expectPicked();

	await worker.dblclick();
	await expectInSession();
	await page.getByRole("button", { name: "Toggle ao-demo sessions", exact: true }).hover();
	await page.getByRole("button", { name: "Open ao-demo board", exact: true }).click();
	await expect(page).toHaveURL(projectUrl);
	await expect(boardTab).toHaveAttribute("aria-pressed", "true");

	await page.getByTestId("board").getByText("Resolve reviewer feedback on terminal polish", { exact: true }).click();
	await expectInSession();
	await back.click();
	await expect(page).toHaveURL(projectUrl);
	await expect(boardTab).toHaveAttribute("aria-pressed", "true");

	await page.goto("/#/fleet");
	await worker.dblclick();
	await expectInSession();
	await back.click();
	await expect(page).toHaveURL(/#\/fleet$/);
	await expectPicked();
});
