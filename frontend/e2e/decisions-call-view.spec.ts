import { expect, test, type Page } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";
import type { FakeAgentController } from "./support/fake-bridge";

// What the call view leaves out, cuts or adds, and when the Needs you list
// moves by itself. Each test fails if its behaviour is taken out.

const openButton = (page: Page, title: string) => queue(page).getByRole("button", { name: `Open ${title}`, exact: true });
const review = (page: Page) => panel(page).getByRole("region", { name: "Review your answer" });
const place = (page: Page) => queue(page).evaluate((list) => list.parentElement!.scrollTop);
/** Lets a resize be observed and painted, for checks that nothing moved. */
const settle = (page: Page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));

async function openCall(page: Page, title: string) {
	await openButton(page, title).click();
	await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText(title);
}

test("decisions: only a request from another machine says its answer waits for a sync @P0", async ({ page }) => {
	const [local, remote] = waitingCalls(["Asked here", "Asked elsewhere"]);
	await openQueue(page, [local!, { ...remote!, hostId: "h_other", machineLabel: "Other computer" }]);
	const syncLine = panel(page).getByText(/Answers reach it when it syncs/);
	// The line on the other machine's request shows that the sync status has loaded.
	await openCall(page, "Asked elsewhere");
	await expect(syncLine).toBeVisible();
	await openCall(page, "Asked here");
	await expect(panel(page).getByRole("definition").filter({ hasText: "This computer" })).toBeVisible();
	await expect(syncLine).toHaveCount(0);
});

test("decisions: an optional note can be hidden and a required one cannot @P0", async ({ page }) => {
	const [call] = waitingCalls(["How should the sample continue?"]);
	await openQueue(page, [{ ...call!, reference: "plan-first", options: [
		{ label: "Keep the draft", consequence: "Try the sample layout." },
		{ label: "Approve with changes", consequence: "Apply the requested edits." },
	] }]);
	await openCall(page, "How should the sample continue?");
	const hide = review(page).getByRole("button", { name: "Hide note" });
	await panel(page).getByRole("button", { name: "Review Keep the draft" }).click();
	await review(page).getByRole("button", { name: "Add a note (optional)" }).click();
	await expect(hide).toBeVisible();
	await review(page).getByRole("button", { name: "Back to choices" }).click();
	await panel(page).getByRole("button", { name: "Something else" }).click();
	await expect(review(page).getByRole("textbox", { name: "What should the session do instead? (required)" })).toBeVisible();
	await expect(hide).toHaveCount(0);
	await review(page).getByRole("button", { name: "Back to choices" }).click();
	await panel(page).getByRole("button", { name: "Review Approve with changes" }).click();
	const requiredNote = review(page).getByRole("textbox", { name: "Note for the session" });
	await expect(requiredNote).toBeVisible();
	await expect(requiredNote).toHaveAttribute("required", "");
	await expect(requiredNote).toHaveValue("");
	await expect(hide).toHaveCount(0);
});

test("decisions: a long context is cut to three lines until Details opens it @P0", async ({ page }) => {
	const [call] = waitingCalls(["Which empty state?"]);
	const context = "The empty state is ready and the suggestions need a second query. ".repeat(12).trim();
	await openQueue(page, [{ ...call!, context }]);
	await openCall(page, "Which empty state?");
	const details = panel(page).getByRole("button", { name: "Details", exact: true });
	const text = panel(page).getByRole("paragraph").filter({ hasText: context });
	/** Lines in sight: what the box around the text shows of it. */
	const lines = () => text.evaluate((element) => Math.round(element.parentElement!.clientHeight / parseFloat(getComputedStyle(element).lineHeight)));
	await expect(details).toHaveAttribute("aria-expanded", "false");
	expect(await lines()).toBe(3);
	await details.click();
	await expect.poll(lines).toBeGreaterThan(3);
});

test("decisions: the review names the machine when the details are folded away @P0", async ({ page }) => {
	await openQueue(page, waitingCalls(["Which empty state?"]), { width: 390 });
	await openCall(page, "Which empty state?");
	await expect(panel(page).getByRole("region", { name: "Request details" })).toBeHidden();
	await panel(page).getByRole("button", { name: "Review Keep the empty state, recommended" }).click();
	await expect(review(page).getByText(/^Machine\s*This computer$/)).toBeVisible();
});

test("decisions: a waiting request shows its place in the queue instead of its state @P0", async ({ page }) => {
	await openQueue(page, waitingCalls(["First question", "Second question"]));
	await openCall(page, "First question");
	const state = panel(page).getByText("Needs you", { exact: true });
	await expect(panel(page).getByText("1/2", { exact: true })).toBeVisible();
	await expect(state).toHaveCount(0);
	// Beside the board there is no counter, so the same request does show its state.
	await page.goto("/#/decisions?call=Q1");
	await expect(state).toBeVisible();
	await expect(panel(page).getByText("1/2", { exact: true })).toHaveCount(0);
});

test("decisions: a request that arrives while you scroll does not pull the open row back @P0", async ({ page }) => {
	const all = waitingCalls(Array.from({ length: 121 }, (_, index) => `Question Q${index + 1}`));
	const calls = all.slice(0, 120);
	await openQueue(page, calls);
	await openCall(page, "Question Q120");
	await expect(openButton(page, "Question Q120")).toBeInViewport({ ratio: 1 });
	await queue(page).evaluate((list) => { list.parentElement!.scrollTop = 0; });
	await settle(page);
	const size = () => queue(page).evaluate((list) => ({ width: list.clientWidth, height: list.clientHeight }));
	const before = await size();

	// One more row makes the list taller, and no narrower.
	calls.push(all[120]!);
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_updated", { callId: "Q121" }));
	await expect(queue(page).getByRole("listitem")).toHaveCount(121);
	await settle(page);
	const after = await size();
	expect(after.width).toBe(before.width);
	expect(after.height).toBeGreaterThan(before.height);
	expect(await place(page)).toBe(0);
});

test("decisions: closing returns the list to where it was opened from, after a resize and a scroll @P0", async ({ page }) => {
	await openQueue(page, waitingCalls(Array.from({ length: 120 }, (_, index) => `Question Q${index + 1}`)));
	const row = openButton(page, "Question Q60");
	// In the middle of the view, so showing the row again is not enough to land on the same place.
	await row.evaluate((button) => button.scrollIntoView({ block: "center" }));
	const before = await place(page);
	expect(before).toBeGreaterThan(0);
	await openCall(page, "Question Q60");
	await expect(row).toBeInViewport({ ratio: 1 });

	await queue(page).evaluate((list) => { list.parentElement!.scrollTop = 0; });
	await expect(row).not.toBeInViewport();
	await page.setViewportSize({ width: 1200, height: 900 });
	// The new width brings the open row back; its place must not replace the first one.
	await expect(row).toBeInViewport({ ratio: 1 });
	expect(await place(page)).not.toBe(before);
	await page.setViewportSize({ width: 1440, height: 900 });
	await panel(page).getByRole("button", { name: "Close decision" }).click();
	await expect(row).toBeFocused();
	await expect.poll(() => place(page)).toBe(before);
});
