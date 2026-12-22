import { expect, test, type Locator, type Page } from "@playwright/test";
import { PAPER_SIZE, WITHOUT_PHOTOS, openSession, question } from "./support/session-open-questions";

const sections = (inspector: Locator) => inspector.getByTestId("inspector-section").locator("[data-inspector-section-label]");
const openButtons = (inspector: Locator) => inspector.getByRole("button", { name: "Open decision" });
const ledgerChanged = (page: Page, callId: string) => page.evaluate((id) => window.__aoFakeAgent!.emitCdc("decision_updated", { callId: id }), callId);

test("a session's open question shows first in its panel and opens in Decisions @P0", async ({ page }) => {
	const inspector = await openSession(page, { calls: [question("dec_paper", PAPER_SIZE)] });
	await expect(inspector.getByText(PAPER_SIZE)).toBeVisible();
	await expect(sections(inspector)).toHaveText(["Needs you", "Branch"]);

	const open = openButtons(inspector);
	await expect(open).toHaveAccessibleDescription(PAPER_SIZE);
	await inspector.getByRole("button", { name: "Needs you" }).focus();
	await page.keyboard.press("Tab");
	await expect(open).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(page).toHaveURL(/view=needs&call=dec_paper|call=dec_paper&view=needs/);
	await expect(page.getByRole("complementary", { name: "Decision" }).getByRole("heading", { level: 2 })).toHaveText(PAPER_SIZE);
});

test("several questions show longest waiting first with quieter buttons, and the last one left turns dark @P0", async ({ page }) => {
	const photos = question("dec_photos", WITHOUT_PHOTOS, { raisedAt: "2026-12-20T16:41:00.000Z" });
	const ledger = { calls: [photos, question("dec_paper", PAPER_SIZE)] };
	const inspector = await openSession(page, ledger);
	await expect(inspector.getByRole("listitem").locator("p")).toHaveText([PAPER_SIZE, WITHOUT_PHOTOS]);
	const colours = () => openButtons(inspector).evaluateAll((buttons) => buttons.map((button) => getComputedStyle(button).backgroundColor));
	const [quiet, alsoQuiet] = await colours();
	expect(alsoQuiet).toBe(quiet);

	const [first, second] = await inspector.getByRole("listitem").all();
	const ownButton = await openButtons(first!).boundingBox();
	const ownText = await first!.locator("p").boundingBox();
	const nextText = await second!.locator("p").boundingBox();
	expect(ownButton!.y - (ownText!.y + ownText!.height)).toBeLessThan(nextText!.y - (ownButton!.y + ownButton!.height));

	ledger.calls = [photos];
	await ledgerChanged(page, "dec_paper");
	await expect(openButtons(inspector)).toHaveCount(1);
	await expect.poll(async () => (await colours())[0]).not.toBe(quiet);
	await openButtons(inspector).click();
	await expect(page).toHaveURL(/call=dec_photos/);
});

test("a very long question wraps in the narrowest panel without scrolling sideways @P0", async ({ page }) => {
	const long = `Should ${"recipe-export-without-a-single-break-".repeat(4)} keep the wide margins, ${"even when a recipe runs over several pages, ".repeat(6)}or not?`;
	const inspector = await openSession(page, { calls: [question("dec_long", long)] }, { width: 960 });
	await expect.poll(async () => (await inspector.boundingBox())!.width).toBeLessThan(301);
	const text = inspector.getByText(long);
	await expect(text).toBeVisible();
	expect(await text.evaluate((element) => {
		const overflowing: string[] = [];
		for (let node: HTMLElement | null = element as HTMLElement; node && node.id !== "inspector"; node = node.parentElement) {
			if (node.scrollWidth > node.clientWidth) overflowing.push(node.outerHTML.slice(0, 80));
		}
		return overflowing;
	})).toEqual([]);
	expect(await text.evaluate((element) => element.scrollHeight <= element.clientHeight)).toBe(true);
	await expect(openButtons(inspector)).toBeInViewport({ ratio: 1 });
});

test("nothing is added without a question, while the board loads, or when it cannot be read", async ({ page }) => {
	let release = () => {};
	const ledger = { calls: [question("dec_paper", PAPER_SIZE)], failed: false, held: new Promise<void>((resolve) => { release = resolve; }) };
	const inspector = await openSession(page, ledger);
	await expect(sections(inspector)).toHaveText(["Branch"]);
	release();
	await expect(sections(inspector)).toHaveText(["Needs you", "Branch"]);

	ledger.failed = true;
	await ledgerChanged(page, "dec_paper");
	await expect(sections(inspector)).toHaveText(["Branch"]);

	ledger.failed = false;
	ledger.calls = [];
	await ledgerChanged(page, "dec_paper");
	await expect(page.getByRole("button", { name: "Decisions", exact: true })).toBeVisible();
	await expect(sections(inspector)).toHaveText(["Branch"]);
});

test("a question answered elsewhere leaves the panel without a reload", async ({ page }) => {
	const ledger = { calls: [question("dec_paper", PAPER_SIZE), question("dec_photos", WITHOUT_PHOTOS)] };
	const inspector = await openSession(page, ledger);
	await expect(openButtons(inspector)).toHaveCount(2);
	ledger.calls = [question("dec_paper", PAPER_SIZE), question("dec_photos", WITHOUT_PHOTOS, { state: "in_progress", stateLabel: "In progress" })];
	await ledgerChanged(page, "dec_photos");
	await expect(openButtons(inspector)).toHaveCount(1);
	await expect(inspector.getByText(WITHOUT_PHOTOS)).toHaveCount(0);
});

test("a question belongs to the session that asked it, on its own computer", async ({ page }) => {
	const calls = [
		question("dec_elsewhere", "Asked on another computer?", { hostId: "h_other", machineLabel: "Another computer" }),
		question("dec_moss", "Asked by Moss?", { ownerSessionId: "moss", ownerSessionName: "Moss" }),
		question("dec_manager", "Asked by the orchestrator?", { ownerSessionId: "paperkite-orchestrator", ownerSessionName: "Project orchestrator" }),
		question("dec_auto", "Decided for you?", { state: "decided", stateLabel: "Decided for you" }),
		question("dec_paper", PAPER_SIZE),
	];
	const inspector = await openSession(page, { calls });
	await expect(inspector.getByRole("listitem").locator("p")).toHaveText([PAPER_SIZE]);
});
