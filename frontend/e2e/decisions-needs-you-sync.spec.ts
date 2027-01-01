import { expect, test, type Page } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";
import type { FakeAgentController } from "./support/fake-bridge";

const api = "http://127.0.0.1:8080/api/v1/decision-sync/status";
const peer = (label: string, state: string, lastSuccessAt?: string) => ({
	hostId: label, label, direction: "outbound", state, inSync: false, clockAheadMs: 0, lastSuccessAt,
});
const status = (peers: ReturnType<typeof peer>[]) => ({ hostId: "local", machineLabel: "This computer", peers, origins: [], conflicts: [] });
const silent = [peer("Birch workstation", "unreachable", "2026-12-20T13:42:00.000Z"), peer("Willow tablet", "unreachable")];

async function openWithStatus(page: Page, calls: ReturnType<typeof waitingCalls>, peers = silent) {
	await openQueue(page, calls);
	let requests = 0;
	await page.route(api, (route) => { requests++; return route.fulfill({ json: status(peers) }); });
	await page.reload();
	await expect.poll(() => requests).toBeGreaterThan(0);
}

test("decisions: unreachable machines appear above waiting and empty lists, then disappear @P0", async ({ page }) => {
	await openWithStatus(page, waitingCalls(["Which route should we take?"]));
	const line = page.getByText("Birch workstation is not answering; last synced 3 hours ago · Willow tablet is not answering", { exact: true });
	await expect(line).toBeVisible();
	await expect(line).toHaveClass(/text-status-in-review-text/);
	expect(await line.evaluate((el) => el.compareDocumentPosition(document.querySelector('[aria-label="Calls that need you"]')!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBeTruthy();
	await page.unroute(api);
	let failures = 0;
	await page.route(api, async (route) => { await route.fulfill({ status: 500, json: { error: "unavailable" } }); failures++; });
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_sync_updated", {}));
	await expect.poll(() => failures).toBeGreaterThanOrEqual(4);
	await page.waitForTimeout(250);
	await expect(line).toBeVisible();
	await page.getByRole("tab", { name: "List", exact: true }).click();
	await expect(page.getByTestId("decision-sync-footer")).toHaveText("Birch workstation is not answering; last synced 3 hours ago · Willow tablet is not answering");
	await page.getByRole("tab", { name: /Needs you/ }).click();
	await page.unroute(api);
	let recovered = 0;
	await page.route(api, (route) => { recovered++; return route.fulfill({ json: status([peer("Birch workstation", "linked_in_sync", "2026-12-20T16:42:00.000Z"), peer("Willow tablet", "linked_in_sync")]) }); });
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_sync_updated", {}));
	await expect.poll(() => recovered).toBeGreaterThan(0);
	await expect(line).toHaveCount(0);

	await openWithStatus(page, []);
	await expect(line).toBeVisible();
	await expect(page.getByRole("heading", { name: /nothing needs you/i })).toBeVisible();
});

test("decisions: a silent machine does not disturb list scroll restoration", async ({ page }) => {
	await openWithStatus(page, waitingCalls(Array.from({ length: 40 }, (_, index) => `Route question ${index + 1}`)));
	const button = queue(page).getByRole("button", { name: "Open Route question 20", exact: true });
	await expect(page.getByText(/Birch workstation is not answering/)).toBeVisible();
	await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
	const place = () => queue(page).evaluate((list) => list.parentElement!.scrollTop);
	const before = await place();
	expect(before).toBeGreaterThan(0);
	await button.click();
	await expect(button).toBeInViewport({ ratio: 1 });
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(button).toBeFocused();
	await expect.poll(place).toBe(before);
});

test("decisions: other sync states, loading and failed reads do not show the notice", async ({ page }) => {
	await openWithStatus(page, waitingCalls(["Which route should we take?"]), [
		peer("Birch workstation", "revoked"), peer("Willow tablet", "linked_in_sync"),
	]);
	await expect(queue(page)).toBeVisible();
	await expect(page.getByText(/Birch workstation/)).toHaveCount(0);
	await expect(page.getByText(/Willow tablet/)).toHaveCount(0);
	await page.unroute(api);
	let release!: () => void;
	let failed = 0;
	const pending = new Promise<void>((resolve) => { release = resolve; });
	await page.route(api, async (route) => { await pending; await route.fulfill({ status: 500, json: { error: "unavailable" } }); failed++; });
	await page.reload();
	await expect(queue(page)).toBeVisible();
	await expect(page.getByText(/is not answering/)).toHaveCount(0);
	release();
	await expect.poll(() => failed).toBeGreaterThan(0);
	await expect(page.getByText(/is not answering/)).toHaveCount(0);
});
