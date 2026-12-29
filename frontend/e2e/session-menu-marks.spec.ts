import { expect, test, type Locator } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";

/** The colour a theme token has here. */
const tokenColor = (at: Locator, token: string) => at.evaluate((element, name) => {
	const reference = document.createElement("span");
	reference.style.color = `var(${name})`;
	element.append(reference);
	const color = getComputedStyle(reference).color;
	reference.remove();
	return color;
}, token);

for (const theme of ["light", "dark"] as const) {
	test(`only a failed start's alert is red in the + menu in ${theme} mode @T0`, async ({ page }) => {
		await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
		await installFakeAgent(page, {
			projectId,
			workers: [
				{ id: "open", title: "Show upload progress", status: "idle", activity: "idle" },
				{ id: "failed", title: "Start the importer", mode: "chat", status: "idle", activity: "idle", provisionState: "failed" },
				{ id: "checks", title: "Fix the export", mode: "chat", status: "ci_failed", activity: "idle" },
				{ id: "question", title: "Pick a name", mode: "chat", status: "needs_input", activity: "waiting_input" },
			],
		});
		await page.addInitScript((value) => localStorage.setItem("ao.theme", value), theme);
		await page.goto(`/#/projects/${projectId}/sessions/open`);
		await page.locator("#terminal").getByRole("button", { name: "New tab" }).click();

		const expectMarks = async (menu: Locator) => {
			const mark = (title: string, marker: string) => menu.getByRole("menuitem", { name: title }).locator(`[data-session-marker="${marker}"]`);
			const failed = mark("Start the importer", "attention");
			await expect(failed).toBeVisible();
			const red = await tokenColor(menu, "--color-destructive");
			const grey = await tokenColor(menu, "--color-muted-foreground");
			expect(red).not.toBe(grey);
			await expect(failed).toHaveCSS("color", red);
			await expect(mark("Fix the export", "attention")).toHaveCSS("color", grey);
			await expect(mark("Pick a name", "input")).toHaveCSS("color", grey);
			// The row under the pointer gives its icons the text colour.
			await failed.hover();
			await expect(menu.getByRole("menuitem", { name: "Start the importer" })).toBeFocused();
			await expect(failed).toHaveCSS("color", red);
		};
		await expectMarks(page.getByTestId("center-tab-menu"));
		await page.getByRole("menuitem", { name: "More sessions" }).hover();
		await expectMarks(page.getByTestId("center-sessions-menu"));
	});
}
