import { expect, test, type Page } from "@playwright/test";
import type { components } from "../src/api/schema";
import { installFakeAgent } from "./support/fake-bridge";

// A narrow window shows the list or the open details, never both, so an action
// that fails in the details has to say so there.

type Automation = components["schemas"]["AutomationResponse"];

const NAME = "Sample nightly check";
const RUN_REFUSED = "Sample refusal: the last run is still closing.";
const PAUSE_REFUSED = "Sample refusal: the schedule could not be saved.";

const item: Automation = {
	id: "auto_sample", projectId: "sample-project", displayName: NAME, prompt: "Check the sample pages.\n".repeat(4),
	enabled: true, kind: "worker", trigger: "schedule", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0", timezone: "UTC",
	nextRunAt: "2030-01-01T09:00:00Z", createdAt: "2026-01-01T09:00:00Z", updatedAt: "2026-01-01T09:00:00Z",
	templateId: "custom", useCase: "other", continueSession: false,
};

const runs: components["schemas"]["AutomationRunResponse"][] = Array.from({ length: 5 }, (_, index) => ({
	id: `run_${index}`, automationId: item.id, status: "completed", attemptCount: 1,
	scheduledFor: "2026-01-01T09:00:00Z", createdAt: "2026-01-01T09:00:00Z", updatedAt: "2026-01-01T09:00:00Z",
}));

const details = (page: Page) => page.getByRole("complementary", { name: NAME });

async function openDetails(page: Page, size: { width: number; height: number }) {
	await page.setViewportSize(size);
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId: "sample-project", projectName: "Sample project", workers: [] });
	await page.route(/\/api\/v1\/automations(\/|\?|$)/, (route) => {
		const method = route.request().method();
		const path = new URL(route.request().url()).pathname;
		if (path.endsWith("/run")) return route.fulfill({ status: 409, json: { error: "conflict", code: "AUTOMATION_RUN_IN_PROGRESS", message: RUN_REFUSED } });
		if (method === "PATCH") return route.fulfill({ status: 500, json: { error: "internal", code: "INTERNAL", message: PAUSE_REFUSED } });
		if (path.endsWith("/runs")) return route.fulfill({ json: { runs } });
		return route.fulfill({ json: { automations: [item] } });
	});
	await page.goto("/#/automations");
	await page.getByRole("button", { name: new RegExp(NAME) }).click();
	await expect(details(page)).toBeVisible();
}

for (const [action, press, message] of [
	["Run now", (page: Page) => details(page).getByRole("button", { name: `Run ${NAME} now` }).click(), RUN_REFUSED],
	["pause", (page: Page) => details(page).getByRole("switch", { name: `Disable ${NAME}` }).click(), PAUSE_REFUSED],
] as const) {
	test(`a failed ${action} says why in a narrow window, once in a wide one @P1`, async ({ page }) => {
		await openDetails(page, { width: 620, height: 900 });
		await press(page);
		await expect(details(page).getByRole("alert")).toHaveText(message);
		await expect(page.getByRole("alert")).toHaveCount(1);

		// Wide again, the list is back beside the details and says it there alone.
		await page.setViewportSize({ width: 1440, height: 900 });
		await expect(page.getByRole("alert")).toHaveText(message);
		await expect(details(page).getByRole("alert")).toHaveCount(0);
	});
}

test("the line is in view when the narrow details are scrolled a little @P2", async ({ page }) => {
	await openDetails(page, { width: 620, height: 420 });
	await expect(details(page).getByRole("listitem")).toHaveCount(runs.length);
	const pause = details(page).getByRole("switch", { name: `Disable ${NAME}` });
	const scrolled = await pause.evaluate((button) => {
		let pane = button.parentElement!;
		while (getComputedStyle(pane).overflowY !== "auto") pane = pane.parentElement!;
		pane.scrollTop = 40;
		return pane.scrollTop;
	});
	expect(scrolled).toBe(40);
	await expect(pause).toBeInViewport();
	await pause.click();
	await expect(details(page).getByRole("alert")).toBeInViewport({ ratio: 1 });
});
