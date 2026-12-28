import { expect, test, type Page } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "reading-list";
const sessionId = "reading-list-worker";
const at = "2026-03-04T10:00:00Z";
const goal = "Check keyboard navigation in the list.";
const swarm = {
	id: "sw1", projectId, clientMessageId: "ao-task-1", recipientSessionId: sessionId, sentToSessionId: sessionId,
	goal, requestedAt: at, endedAt: at, state: "done", workers: [],
};

/** Opens the app on a page, with one swarm recorded. */
async function openApp(page: Page, path: string) {
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [{ id: sessionId, provider: "codex", title: "Long titles", mode: "chat" }] });
	await page.route("**/api/v1/swarms**", async (route) => {
		const { pathname } = new URL(route.request().url());
		await route.fulfill({ json: pathname === "/api/v1/swarms" ? { swarms: [swarm], total: 1 } : { swarm } });
	});
	await page.goto(path);
	await expect(page.getByRole("button", { name: /^Search/ }).first()).toBeVisible({ timeout: 15_000 });
}

/** From Search on a page, the recorded swarm's page. */
async function openFromSearch(page: Page, path: string) {
	await openApp(page, path);
	await page.keyboard.press("ControlOrMeta+k");
	await expect(page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) })).toBeVisible();
	await page.keyboard.type("keyboard");
	await page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) }).click();
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await expect(page.getByRole("dialog")).toHaveCount(0);
}

const places = [
	["Home", "/#/"],
	["New task", `/#/new?project=${projectId}`],
	["a project's page", `/#/projects/${projectId}`],
	["a session chat", `/#/projects/${projectId}/sessions/${sessionId}`],
] as const;
const ways = [
	["a press on its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Search", exact: true }).click()],
	["Enter on its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Search", exact: true }).press("Enter")],
	["Escape", (page: Page) => page.keyboard.press("Escape")],
] as const;

for (const [place, path] of places) {
	for (const [way, goBack] of ways) {
		test(`renderer: ${way} on a swarm's page returns to Search on ${place}, with its words @P0`, async ({ page }) => {
			await openFromSearch(page, path);

			await goBack(page);

			await expect(page).toHaveURL((url) => url.hash === path.slice(1));
			const words = page.getByRole("dialog").getByRole("combobox");
			await expect(words).toHaveValue("keyboard");
			// The page under Search mounts after it opens and must not close it again.
			await page.waitForTimeout(600);
			await expect(words).toHaveValue("keyboard");
			await expect(words).toBeFocused();
		});
	}
}

test("renderer: closing that Search on Home gives the message box the caret, by key or by a press outside @P0", async ({ page }) => {
	await openFromSearch(page, "/#/");
	const back = page.getByRole("main").getByRole("button", { name: "Search", exact: true });
	const box = page.getByRole("combobox", { name: "Message the agent" });
	const search = page.getByRole("dialog");

	await back.click();
	await expect(search.getByRole("combobox")).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(box).toBeFocused();

	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("keyboard");
	await search.getByRole("option", { name: new RegExp(goal) }).click();
	await back.click();
	await expect(search.getByRole("combobox")).toBeFocused();
	await page.mouse.click(5, 300);
	await expect(search).toHaveCount(0);
});

for (const [way, goBack] of [
	["its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Home", exact: true }).click()],
	["Escape", (page: Page) => page.keyboard.press("Escape")],
] as const) {
	test(`renderer: ${way} on a swarm's page opened from Home gives its row the caret again @P0`, async ({ page }) => {
		await openApp(page, "/#/");
		const row = page.getByRole("main").getByRole("button", { name: new RegExp(goal) });
		await row.click();
		await expect(page.getByRole("heading", { name: goal })).toBeVisible();

		await goBack(page);

		await expect(row).toBeFocused();
		// The message box mounts beside the row and must not take the caret from it.
		await page.waitForTimeout(600);
		await expect(row).toBeFocused();
	});
}
