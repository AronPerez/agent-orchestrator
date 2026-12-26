import { expect, test, type Page } from "@playwright/test";
import { openSession, question } from "./support/session-open-questions";

const API = "http://127.0.0.1:8080/api/v1";
const home = "paperkite-orchestrator";
const first = question("dec_schedule", "Which milestone comes first?", { ownerSessionId: home, raisedAt: "2026-12-20T16:40:00.000Z" });
const second = question("dec_scope", "Should the scope include reports?", { ownerSessionId: home, raisedAt: "2026-12-20T16:41:00.000Z" });

async function openBotPanel(page: Page, developerMode: boolean, size = { height: 900, width: 1280 }) {
	await openSession(page, { calls: [second, first] }, { height: size.height, width: size.width, identity: { name: "Coordinator", color: "blue", nameSet: true, setUp: true }, orchestrator: { mode: "chat", title: "Coordinator", status: "idle", activity: "idle" }, parentSessionId: home });
	await page.addInitScript((developer) => {
		localStorage.setItem("ao.developerMode", String(developer));
	}, developerMode);
	await page.route(`${API}/settings`, (route) => route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"], orchestratorMode: "v2" } }));
	await page.route(`${API}/projects/paperkite/orchestrator/ensure-chat`, (route) => route.fulfill({ json: { state: "ready", session: { id: home } } }));
	await page.route(`${API}/projects/paperkite/repos`, (route) => route.fulfill({ json: { repos: [{ name: "workspace", relativePath: ".", origin: "project", sourcePath: "/repos/workspace" }] } }));
	await page.route(`${API}/projects/paperkite/routines`, (route) => route.fulfill({ json: { routines: Array.from({ length: 6 }, (_, i) => ({ id: `routine-${i}`, name: `Routine ${i}`, instruction: "Check progress", catchUp: "next", missedCount: 0, onlyIfChanged: false, paused: false, runAs: "worker", schedule: "0 9 * * *", scheduleText: "Every day at 9:00 AM", nextRunAt: "2026-12-21T15:00:00.000Z" })) } }));
	await page.route(`${API}/sessions/${home}/**`, (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path.endsWith("/conversation")) return route.fulfill({ json: { conversationId: "conversation-home", sessionId: home, harness: "codex", mode: "chat", controller: "ready", latestSequence: 1, oldestSequence: 1, hasMoreBefore: false, turns: [], messages: [{ kind: "message", id: "m1", turnId: "t1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Coordinate the work.", streaming: false, createdAt: "2026-12-20T16:40:00.000Z" }], activities: [], settings: {} } });
		if (path.endsWith("/conversation/models")) return route.fulfill({ json: { models: [], selected: {} } });
		if (path.endsWith("/conversation/skills")) return route.fulfill({ json: { skills: [] } });
		if (path.endsWith("/workspace/files")) return route.fulfill({ json: { files: [], truncated: false } });
		return route.fulfill({ status: 404, json: { error: { code: "NOT_FOUND", message: "not found" } } });
	});
	await page.goto("/#/orchestrators/paperkite?panel=true");
	await page.reload();
}

for (const developerMode of [false, true]) {
	test(`orchestrator questions stay above busy details with developer mode ${developerMode} @P0`, async ({ page }) => {
		await openBotPanel(page, developerMode);
		const panel = page.locator("[data-bot-panel]");
		const needs = panel.getByRole("region", { name: "Needs you" });
		await expect(needs.getByRole("listitem").locator("p")).toHaveText([first.title, second.title]);
		await expect(page.getByText(first.title, { exact: true })).toHaveCount(1);
		await expect(needs.getByRole("button", { name: "Open decision" }).first()).toBeInViewport({ ratio: 1 });
		await expect(panel.getByRole("region", { name: "Routines", exact: true })).toBeVisible();
		const order = await panel.locator("input, section").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("aria-label")));
		expect(order.indexOf("Name")).toBeLessThan(order.indexOf("Needs you"));
		expect(order.indexOf("Needs you")).toBeLessThan(order.indexOf("Routines"));
	});
}

test("a panel filling a narrow window hides the orchestrator's chat behind it @P1", async ({ page }) => {
	await openBotPanel(page, false, { height: 844, width: 390 });
	const chat = page.locator(".session-split > [data-panel]:first-child");
	await expect(page.getByTestId("panel-inspector")).toBeVisible();
	await expect(chat.getByRole("heading", { name: "Coordinator" })).toBeHidden();
	await expect(chat.getByText("Coordinate the work.")).toBeHidden();

	await page.getByRole("button", { name: "Orchestrator details" }).click();
	await expect(chat.getByRole("heading", { name: "Coordinator" })).toBeVisible();
	await expect(chat.getByText("Coordinate the work.")).toBeVisible();
});
