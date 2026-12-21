import { expect, test } from "@playwright/test";
import { openNewTask } from "./support/new-task-goal";

const NEEDS_LIMIT = "Add a time limit, or clear the goal.";

test("a new task sends the goal and time limit picked under it @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page);
	await task.click();
	await page.keyboard.type("Add a size filter");
	await expect(goalButton).toHaveAttribute("aria-expanded", "false");
	await expect(limit).toBeHidden();

	await goalButton.click();
	await expect(goal).toBeFocused();
	await expect(limit).toBeDisabled();
	await page.keyboard.type("Ship the size filter");
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(page.getByRole("alert")).toHaveText(NEEDS_LIMIT);
	await expect(sendButton).toBeDisabled();

	// Escape closes only the list, not the page.
	await limit.click();
	await expect(page.getByRole("listbox")).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(page.getByRole("listbox")).toBeHidden();
	await expect(goal).toHaveValue("Ship the size filter");

	await limit.click();
	await page.getByRole("option", { name: "2 hours" }).click();
	await expect(page.getByRole("alert")).toBeHidden();
	// A press on the label or the goal keeps the caret there, not in the task.
	await goal.click();
	await expect(goal).toBeFocused();
	await sendButton.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests).toHaveLength(1);
	expect(requests[0]).toMatchObject({ brief: "Add a size filter", goal: "Ship the size filter", timeboxSeconds: 7200 });

	// The address changes before the session's page is drawn; leave only once it is.
	await expect(page.getByText("Next message you send will be queued")).toBeVisible();
	await page.goto("/#/new?project=storefront");
	await expect(goalButton).toBeVisible();
	await expect(goal).toBeHidden();
});

test("a refused task comes back with its goal and time limit @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page, {
		refusal: { code: "INVALID_WORKER_CONTRACT", message: "goal and timeboxSeconds are not supported" },
	});
	await task.click();
	await page.keyboard.type("Add a size filter");
	await goalButton.click();
	await page.keyboard.type("Ship the size filter");
	await limit.click();
	await page.getByRole("option", { name: "30 minutes" }).click();
	await sendButton.click();

	await expect(page.getByRole("alert")).toContainText("goal and timeboxSeconds are not supported");
	await expect(task).toHaveText("Add a size filter");
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toHaveText("30 minutes");
	await page.reload();
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toHaveText("30 minutes");

	await sendButton.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests.map(({ goal: sent, timeboxSeconds }) => ({ sent, timeboxSeconds }))).toEqual([
		{ sent: "Ship the size filter", timeboxSeconds: 1800 },
		{ sent: "Ship the size filter", timeboxSeconds: 1800 },
	]);
});

test("a start that got no answer is retried with the same goal, time limit and request @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page, { loseFirstAnswer: true });
	await task.click();
	await page.keyboard.type("Add a size filter");
	await goalButton.click();
	await page.keyboard.type("Ship the size filter");
	await limit.click();
	await page.getByRole("option", { name: "1 hour" }).click();
	await sendButton.click();

	// It may have started, so the pair can be read but no longer changed.
	const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
	await expect(retry).toBeEnabled();
	await expect(goal).toBeDisabled();
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toBeDisabled();
	await expect(limit).toHaveText("1 hour");

	await retry.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests).toHaveLength(2);
	expect(requests[1]).toEqual(requests[0]);
	expect(requests[1]).toMatchObject({ goal: "Ship the size filter", timeboxSeconds: 3600 });
});

test("the goal and time limit fit a 640 px window without sideways scroll @T0", async ({ page }) => {
	await page.setViewportSize({ width: 640, height: 720 });
	const { goalButton, goal, limit } = await openNewTask(page);
	await goalButton.click();
	await page.keyboard.type("Ship the size filter with every size the storefront lists today");
	for (const field of [goal, limit]) {
		const box = (await field.boundingBox())!;
		expect(box.x).toBeGreaterThanOrEqual(0);
		expect(box.x + box.width).toBeLessThanOrEqual(640);
	}
	const overflowing = await goal.evaluate((field) => {
		const out: string[] = [];
		for (let element: HTMLElement | null = field.parentElement; element; element = element.parentElement) {
			if (element.scrollWidth > element.clientWidth + 1 && getComputedStyle(element).overflowX !== "visible") out.push(element.className);
		}
		return out;
	});
	expect(overflowing).toEqual([]);
});
