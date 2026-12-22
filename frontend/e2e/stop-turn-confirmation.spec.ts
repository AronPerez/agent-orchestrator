import { expect, test } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";
import { openInspector } from "./support/open-inspector";

test("the inspector confirms which turn to stop", async ({ page }) => {
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { workers: [{ id: "worker-stop", title: "Review changes", branch: "feature/review", provider: "codex", mode: "tui", activity: "active" }] });
	let stops = 0;
	await page.route("**/api/v1/**", async (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path === "/api/v1/agents/readiness" || path === "/api/v1/agents/readiness/ensure") return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex", { canStopTurn: true })] } });
		if (path === "/api/v1/sessions/worker-stop/stop-turn") { stops++; return route.fulfill({ json: {} }); }
		return route.continue();
	});
	await page.goto("/#/projects/fake-proj/sessions/worker-stop");
	const inspector = await openInspector(page);
	await expect(inspector.getByText("Only Review changes on feature/review.")).toBeVisible();
	await inspector.getByRole("button", { name: "Stop turn…" }).click();
	const dialog = page.getByRole("dialog", { name: "Stop the current turn for Review changes?" });
	await expect(dialog.getByText("Files and conversation stay. Descendant shutdown is unconfirmed.")).toBeVisible();
	expect(stops).toBe(0);
	await dialog.getByRole("button", { name: "Cancel" }).click();
	expect(stops).toBe(0);
	await inspector.getByRole("button", { name: "Stop turn…" }).click();
	await dialog.getByRole("button", { name: "Stop turn" }).click();
	await expect.poll(() => stops).toBe(1);
	await expect(inspector.getByRole("button", { name: "Stop requested" })).toBeDisabled();
});
