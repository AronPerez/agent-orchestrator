import { expect, test } from "@playwright/test";
import { openInspector } from "./support/open-inspector";
import { installSessionGoals, listGoal, shortLinesGoal } from "./support/session-goals";

test("session goal preserves lines and can be read from the keyboard @T0", async ({ page }) => {
	await installSessionGoals(page);
	await page.goto("/#/projects/fake-proj/sessions/goal-list");
	const inspector = await openInspector(page);
	const goal = inspector.getByText("One Two Three Four Five Six", { exact: true });
	await expect(goal).toHaveText(listGoal, { useInnerText: false });
	const lineCount = () => goal.evaluate((element) => Math.round(element.clientHeight / parseFloat(getComputedStyle(element).lineHeight)));
	expect(await lineCount()).toBe(3);
	const more = inspector.getByRole("button", { name: "Show more" });
	await more.focus();
	await page.keyboard.press("Enter");
	await expect(inspector.getByRole("button", { name: "Show less" })).toBeFocused();
	expect(await lineCount()).toBe(7);
	await page.keyboard.press("Space");
	expect(await lineCount()).toBe(3);
	await inspector.getByRole("button", { name: "Show more" }).click();
	await page.goto("/#/projects/fake-proj/sessions/goal-short-lines");
	await openInspector(page);
	await expect(inspector.getByText(shortLinesGoal, { exact: true })).toBeVisible();
	await page.goto("/#/projects/fake-proj/sessions/goal-list");
	await expect(goal).toBeVisible();
	await expect(inspector.getByRole("button", { name: "Show more" })).toHaveAttribute("aria-expanded", "false");

	await page.goto("/#/projects/fake-proj/sessions/goal-short");
	await openInspector(page);
	await expect(inspector.getByText("Check the notes.")).toBeVisible();
	await expect(inspector.getByRole("button", { name: "Show more" })).toHaveCount(0);
	await page.goto("/#/projects/fake-proj/sessions/goal-short-lines");
	await expect(inspector.getByText(shortLinesGoal, { exact: true })).toBeVisible();
	await expect(inspector.getByRole("button", { name: "Show more" })).toBeVisible();
	await page.goto("/#/projects/fake-proj/sessions/goal-word");
	await openInspector(page);
	await expect(inspector.getByText("x".repeat(1000))).toBeVisible();
	await expect.poll(() => inspector.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
});
