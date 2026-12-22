import { expect, test } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";
import { openInspector } from "./support/open-inspector";

test("the inspector confirms which turn to stop", async ({ page }) => {
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { workers: [{ id: "worker-stop", title: "Review changes", branch: "feature/review", provider: "codex", mode: "tui", activity: "active" }] });
	await page.route("**/api/v1/**", async (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path === "/api/v1/agents/readiness" || path === "/api/v1/agents/readiness/ensure") return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex", { canStopTurn: true })] } });
		return route.continue();
	});
	await page.goto("/#/projects/fake-proj/sessions/worker-stop");
	const inspector = await openInspector(page);
	await expect(inspector.locator("p").filter({ hasText: "Only Review changes · worker-stop on feature/review." })).toBeVisible();
	await inspector.getByRole("button", { name: "Stop turn…" }).click();
	const dialog = page.getByRole("dialog", { name: "Stop the current turn for Review changes · worker-stop?" });
	await expect(dialog.getByText("Files and conversation stay. Descendant shutdown is unconfirmed.")).toBeVisible();
	await dialog.getByRole("button", { name: "Cancel" }).click();
	await expect(dialog).toHaveCount(0);
	await expect(inspector.getByRole("button", { name: "Stop turn…" })).toBeEnabled();
	await inspector.getByRole("button", { name: "Stop turn…" }).click();
	await dialog.getByRole("button", { name: "Stop turn" }).click();
	await expect(dialog).toHaveCount(0);
	await expect(inspector.getByRole("button", { name: "Stop requested" })).toBeDisabled();
});


test("long turn details keep both actions visible and restore focus", async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.emulateMedia({ reducedMotion: "reduce" });
	const title = "Review".repeat(250);
	const branch = "feature/" + "branch".repeat(18);
	await installFakeAgent(page, { workers: [{ id: "worker-long", title, branch, provider: "codex", mode: "tui", activity: "active" }] });
	await page.addInitScript(() => {
		const agent = window.__aoFakeAgent!;
		const snapshot = agent.snapshot;
		agent.snapshot = () => {
			const workspaces = snapshot() as Array<{ sessions: Array<{ id: string; goal?: string }> }>;
			for (const workspace of workspaces) for (const session of workspace.sessions) {
				if (session.id === "worker-long") session.goal = "Long goal ".repeat(100);
			}
			return workspaces;
		};
	});
	await page.route("**/api/v1/**", async (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path === "/api/v1/agents/readiness" || path === "/api/v1/agents/readiness/ensure") return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex", { canStopTurn: true })] } });
		return route.continue();
	});
	await page.goto("/#/projects/fake-proj/sessions/worker-long");
	const inspector = await openInspector(page);
	const stop = inspector.getByRole("button", { name: "Stop turn…" });
	await stop.click();
	const dialog = page.getByRole("dialog");
	const cancel = dialog.getByRole("button", { name: "Cancel" });
	const confirm = dialog.getByRole("button", { name: "Stop turn" });
	await expect(cancel).toBeFocused();
	const header = dialog.locator('[data-slot="dialog-header"]');
	await expect.poll(() => header.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true);
	await page.keyboard.press("Shift+Tab");
	await expect(header).toBeFocused();
	const scrollBefore = await header.evaluate((element) => element.scrollTop);
	await page.keyboard.press("PageDown");
	await expect.poll(() => header.evaluate((element) => element.scrollTop)).toBeGreaterThan(scrollBefore);
	await expect(cancel).toBeInViewport();
	await expect(confirm).toBeInViewport();
	const goal = dialog.getByText("Long goal ".repeat(100).trim(), { exact: true });
	await expect(goal).toHaveCSS("-webkit-line-clamp", "3");
	await expect.poll(() => goal.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true);
	await expect(dialog.getByText(branch, { exact: true })).toBeVisible();
	await cancel.click();
	await expect(stop).toBeFocused();
});
