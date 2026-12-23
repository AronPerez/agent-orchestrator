import { expect, test } from "@playwright/test";
import { PAPER_SIZE } from "./support/session-open-questions";
import { openWaitingSession, waitNote } from "./support/session-waiting-on";

test("the question precedes the session being waited for @P0", async ({ page }) => {
	const inspector = await openWaitingSession(page, "known");
	await expect(inspector.getByTestId("inspector-section").locator("[data-inspector-section-label]")).toHaveText(["Needs you", "Waiting for Moss · moss", "Branch"]);
	await expect(inspector.getByText(PAPER_SIZE)).toBeVisible();
	await expect(inspector.getByText(waitNote)).toBeVisible();
	await expect(inspector.getByText("Session ended")).toHaveCount(0);
});

test("an archived awaited session stays visible as ended @P0", async ({ page }) => {
	const inspector = await openWaitingSession(page, "ended");
	await expect(inspector.getByRole("button", { name: "Waiting for Moss · moss" })).toBeVisible();
	await expect(inspector.getByText("Session ended")).toBeVisible();
	await expect(inspector.getByText(waitNote)).toBeVisible();
});

test("an unknown awaited session is shown by id @P0", async ({ page }) => {
	const inspector = await openWaitingSession(page, "unknown");
	await expect(inspector.getByRole("button", { name: "Waiting for missing-worker" })).toBeVisible();
	await expect(inspector.getByText(waitNote)).toBeVisible();
	await expect(inspector.getByText("Session ended")).toHaveCount(0);
});
