import { expect, test } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";

test("stopped goal time disappears and returns when restored @T0", async ({ page }, testInfo) => {
	await page.clock.setFixedTime(new Date("2026-11-20T15:00:00Z"));
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
	await installFakeAgent(page, { workers: [{ id: "goal-worker", title: "Finish work", status: "working" }] });
	await page.goto("/#/projects/fake-proj");
	await page.evaluate(() => {
		const fake = window.__aoFakeAgent!;
		const snapshot = fake.snapshot;
		fake.snapshot = () => {
			const workspaces = snapshot() as Array<{ sessions: Array<Record<string, unknown>> }>;
			const session = workspaces.flatMap((workspace) => workspace.sessions).find((item) => item.id === "goal-worker");
			if (session) Object.assign(session, {
				goal: "Complete the work", timeboxDeadlineAt: "2026-11-20T15:45:00Z", isTerminated: session.status === "merged",
			});
			return workspaces;
		};
		fake.setStatus("goal-worker", "working", "active");
	});
	const card = page.locator('[data-testid="board-session-card"][data-session-id="goal-worker"]');
	await expect(card.getByText("45m left")).toBeVisible();
	await card.click();
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	const inspector = page.locator("#inspector");
	await expect(inspector.getByText("Complete the work")).toBeVisible();
	await expect(inspector.getByText("45m left")).toBeVisible();
	await page.evaluate(() => window.__aoFakeAgent!.setStatus("goal-worker", "merged", "exited"));
	await expect(inspector.getByText("45m left")).toHaveCount(0);
	await expect(inspector.getByText("Complete the work")).toBeVisible();
	await page.screenshot({ path: testInfo.outputPath("inspector-stopped-dark.png") });
	await page.evaluate(() => { window.location.hash = "#/projects/fake-proj"; });
	await page.getByRole("button", { name: "Fleet", exact: true }).click();
	await page.getByRole("region", { name: "Session fleet" }).getByRole("treeitem").first().press("Shift+F10");
	await page.getByRole("menuitemcheckbox", { name: "Show archived", exact: true }).click();
	await page.getByRole("treeitem", { name: /^Finish work, Worker/ }).click();
	const details = page.getByRole("group", { name: "Selected session" });
	await expect(details.getByText("Complete the work")).toBeVisible();
	await expect(details.getByText("45m left")).toHaveCount(0);
	await page.screenshot({ path: testInfo.outputPath("fleet-stopped-dark.png") });
	await page.emulateMedia({ colorScheme: "light" });
	await page.screenshot({ path: testInfo.outputPath("fleet-stopped-light.png") });
	await page.setViewportSize({ width: 640, height: 900 });
	await page.screenshot({ path: testInfo.outputPath("fleet-stopped-narrow.png") });
	await page.evaluate(() => window.__aoFakeAgent!.setStatus("goal-worker", "idle", "idle"));
	await expect(details.getByText("45m left")).toBeVisible();
});
