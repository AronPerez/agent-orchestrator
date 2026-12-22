import { expect, test, type Locator, type Page } from "@playwright/test";
import { DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY, DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY } from "../src/renderer/lib/decision-needs-list";
import { askedBy, changeCall, openAnswering } from "./support/decisions-answering";
import { panel, queue } from "./support/decisions-queue";

// What the Needs you call view shows once an answer is saved: one card in place
// of the choices, with the progress counter still in sight.

const card = (page: Page) => panel(page).getByRole("region", { name: "Answer saved" });
const choices = (page: Page) => panel(page).getByRole("list", { name: "Options" });
const below = async (upper: Locator, lower: Locator) => {
	const [top, bottom] = [await upper.boundingBox(), await lower.boundingBox()];
	return bottom!.y >= top!.y + top!.height;
};

/** Sends an answer and stops the clock inside the moment its card shows. */
async function send(page: Page, choice: string, note?: string) {
	await panel(page).getByRole("button", { name: choice, exact: true }).click();
	if (note) await panel(page).getByRole("textbox").fill(note);
	await page.clock.pauseAt(await page.evaluate(() => Date.now() + 5_000));
	await panel(page).getByRole("button", { name: /^Send/ }).click();
	await expect(async () => {
		await page.clock.runFor(20);
		await expect(card(page)).toBeVisible({ timeout: 250 });
	}).toPass();
}

/** Lets the card's moment pass, then the page's own time run again. */
async function letCardPass(page: Page) {
	await page.clock.runFor(1100);
	await page.clock.resume();
}

test("decisions: a saved answer is one card beside its counter, and the next question follows @P0", async ({ page }) => {
	await openAnswering(page, askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]));
	await send(page, "Review After ten minutes");
	await expect(card(page)).toHaveText(/^Answer saved\s*After ten minutes\s*Delivery to Quill on Workbench is pending\.$/);
	await expect(card(page).getByRole("heading", { name: "Answer saved" })).toBeFocused();
	await expect(choices(page)).toHaveCount(0);
	const counter = panel(page).getByText("1/2", { exact: true });
	await expect(counter).toBeInViewport({ ratio: 1 });
	expect(await below(counter, card(page))).toBe(true);
	for (const name of ["Change answer", "Record the outcome yourself"]) {
		expect(await below(card(page), panel(page).getByRole("button", { name }))).toBe(true);
	}

	await letCardPass(page);
	await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("When should the dome close for wind?");
	await expect(card(page)).toHaveCount(0);
	await expect(panel(page).getByText("2/2", { exact: true })).toBeVisible();
	await send(page, "Something else", "Only after midnight");
	await expect(card(page)).toHaveText(/^Answer saved\s*Only after midnight\s*Delivery to Quill on Workbench is pending\.$/);
	await expect(panel(page).getByText("2/2", { exact: true })).toBeVisible();
	await letCardPass(page);
	await expect(page.getByRole("heading", { level: 2, name: "Nothing needs you" })).toBeVisible();
});

test("decisions: the saved card follows its answer until the outcome is recorded @P0", async ({ page }) => {
	const calls = askedBy(["When should the dome close for rain?"]);
	await openAnswering(page, calls);
	await panel(page).getByRole("button", { name: "Keep open" }).click();
	await panel(page).getByRole("button", { name: "Review After ten minutes" }).click();
	await panel(page).getByRole("button", { name: "Send to Quill" }).click();
	await expect(card(page)).toContainText("Delivery to Quill on Workbench is pending.");
	await changeCall(page, calls[0]!, { delivery: "sent", deliveredToName: "Quill" });
	await expect(card(page)).toHaveText(/^Answer saved\s*After ten minutes\s*Sent to Quill$/);

	await panel(page).getByRole("button", { name: "Change answer" }).click();
	await expect(card(page)).toHaveCount(0);
	await panel(page).getByRole("button", { name: "Choose: At the first alert" }).click();
	await expect(card(page)).toHaveText(/^Answer saved\s*At the first alert\s*Delivery to Quill on Workbench is pending\.$/);

	await panel(page).getByRole("button", { name: "Record the outcome yourself" }).click();
	await panel(page).getByRole("textbox", { name: "What happened" }).fill("The dome closed on time");
	await panel(page).getByRole("button", { name: "Record outcome" }).click();
	const outcome = panel(page).getByRole("region", { name: "Outcome" });
	await expect(outcome).toContainText("The dome closed on time");
	expect(await below(card(page), outcome)).toBe(true);
	await expect(choices(page)).toHaveCount(0);
	await expect(panel(page).getByText("1/1", { exact: true })).toBeVisible();
});

for (const width of [1440, 390]) {
	test(`decisions: a question kept open waits for Continue, then the next one opens at ${width}px @P0`, async ({ page }) => {
		await openAnswering(page, askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]), { width });
		const goOn = panel(page).getByRole("button", { name: "Continue", exact: true });
		const answerKeptOpen = async () => {
			await panel(page).getByRole("button", { name: "Keep open" }).click();
			await expect(goOn).toHaveCount(0);
			await panel(page).getByRole("button", { name: "Review After ten minutes" }).click();
			await panel(page).getByRole("button", { name: "Send to Quill" }).click();
			await expect(card(page)).toBeVisible();
		};
		await answerKeptOpen();
		// Longer than an answer that was not kept open stays on its card.
		await page.waitForTimeout(1500);
		await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("When should the dome close for rain?");
		await expect(goOn).toBeInViewport({ ratio: 1 });
		expect(await below(card(page), goOn)).toBe(true);
		const [cardBox, button] = [await card(page).boundingBox(), await goOn.boundingBox()];
		expect(Math.abs(cardBox!.x + cardBox!.width - (button!.x + button!.width))).toBeLessThanOrEqual(1);

		await page.keyboard.press("Tab");
		await page.keyboard.press("Tab");
		await expect(goOn).toBeFocused();
		await page.keyboard.press("Enter");
		const next = panel(page).getByRole("heading", { level: 2, name: "When should the dome close for wind?" });
		await expect(next).toBeFocused();
		await expect(panel(page).getByText("2/2", { exact: true })).toBeVisible();
		await expect(goOn).toHaveCount(0);

		await answerKeptOpen();
		await goOn.click();
		await expect(page.getByRole("heading", { level: 2, name: "Nothing needs you" })).toBeFocused();
	});
}

// In a narrow window Continue appears where Send was, so the second half of a double click lands on it.
for (const width of [390, 1440]) for (const [delay, then] of [[0, "click"], [150, "keyboard"], [300, "click"]] as const) {
	test(`decisions: a double click on Send leaves the saved card up, ${delay} ms after Continue shows at ${width}px @P0`, async ({ page }) => {
		await openAnswering(page, askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]), { width });
		let answers = 0;
		page.on("request", (request) => { if (request.url().endsWith("/answer")) answers += 1; });
		await panel(page).getByRole("button", { name: "Keep open" }).click();
		await panel(page).getByRole("button", { name: "Review After ten minutes" }).click();
		await panel(page).getByRole("button", { name: "Send to Quill" }).hover();
		const goOn = panel(page).getByRole("button", { name: "Continue", exact: true });
		await page.mouse.down({ clickCount: 1 });
		await page.mouse.up({ clickCount: 1 });
		await expect(goOn).toBeVisible();
		await page.waitForTimeout(delay);
		await page.mouse.down({ clickCount: 2 });
		await page.mouse.up({ clickCount: 2 });
		await page.waitForTimeout(300);
		await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("When should the dome close for rain?");
		await expect(card(page)).toBeVisible();
		expect(answers).toBe(1);

		if (then === "click") await goOn.click();
		else await goOn.press("Enter");
		await expect(panel(page).getByRole("heading", { level: 2, name: "When should the dome close for wind?" })).toBeFocused();
		expect(answers).toBe(1);
	});
}

/** The calls each answer request was for, in the order they went out. */
function answersSent(page: Page) {
	const sent: string[] = [];
	page.on("request", (request) => {
		const id = /\/decisions\/([^/]+)\/answer$/.exec(new URL(request.url()).pathname)?.[1];
		if (id) sent.push(id);
	});
	return sent;
}

/** One press at the pointer. `clickCount` is what a browser counts: 2 for the second half of a double click. */
async function press(page: Page, clickCount: 1 | 2) {
	await page.mouse.down({ clickCount });
	await page.mouse.up({ clickCount });
}

async function doubleClickHere(page: Page, gap: number) {
	await press(page, 1);
	await page.waitForTimeout(gap);
	await press(page, 2);
}

/** Leaves the second question's review open, then answers the first one, kept open: its card shows Continue. */
async function answerBeforeAnOpenReview(page: Page, width: number) {
	const calls = askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]);
	await openAnswering(page, calls, { width });
	const sent = answersSent(page);
	const button = (name: string) => panel(page).getByRole("button", { name, exact: true });
	await button("Close decision").click();
	await page.getByRole("button", { name: "Open When should the dome close for wind?", exact: true }).click();
	await button("Keep open").click();
	await button("Review After ten minutes").click();
	await expect(button("Send to Quill")).toBeVisible();
	await button("Close decision").click();
	await page.getByRole("button", { name: "Open When should the dome close for rain?", exact: true }).click();
	await button("Keep open").click();
	await button("Review After ten minutes").click();
	await button("Send to Quill").click();
	await expect(button("Continue")).toBeVisible();
	const secondIsUnanswered = async () => {
		await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("When should the dome close for wind?");
		await expect(button("Send to Quill")).toBeVisible();
		expect(sent).toEqual(["Q1"]);
		expect(calls[1]!.state).toBe("needs_you");
	};
	return { sent, goOn: button("Continue"), sendButton: button("Send to Quill"), secondIsUnanswered };
}

// A review left open puts its Send where Continue was, so the second half of a double click lands on it.
for (const width of [390, 900, 1440]) for (const edge of ["middle", "top"] as const) {
	test(`decisions: a double click on the ${edge} of Continue does not answer the next question at ${width}px @P0`, async ({ page }) => {
		const { sent, goOn, sendButton, secondIsUnanswered } = await answerBeforeAnOpenReview(page, width);
		const box = (await goOn.boundingBox())!;
		// Past the time in which a press here would still count as part of the click on Send.
		await page.waitForTimeout(800);
		await page.mouse.move(box.x + box.width / 2, box.y + (edge === "top" ? 5 : box.height / 2));
		await doubleClickHere(page, 140);
		await page.waitForTimeout(400);
		await secondIsUnanswered();
		await sendButton.click();
		await expect(card(page)).toBeVisible();
		expect(sent).toEqual(["Q1", "Q2"]);
	});
}

// The list beside the request moves the card and its buttons about, and hidden it must not take the focus.
for (const [list, key, value, listWidth] of [
	["hidden", DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY, "1", 48],
	["at its narrowest", DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY, "280", 280],
	["at its widest", DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY, "4000", undefined],
] as const) {
	test(`decisions: with the list ${list}, Continue goes to the next question and then to the empty list @P0`, async ({ page }) => {
		await page.addInitScript(([name, saved]) => localStorage.setItem(name!, saved!), [key, value]);
		const { sent, goOn, sendButton, secondIsUnanswered } = await answerBeforeAnOpenReview(page, 1440);
		const split = page.locator("[data-decision-needs-container]");
		const expectList = async () => {
			const [pane, whole] = [await split.locator("> main").boundingBox(), await split.boundingBox()];
			expect(Math.abs(pane!.width - (listWidth ?? whole!.width * 0.55))).toBeLessThanOrEqual(1);
		};
		await expectList();
		await expect(goOn).toBeInViewport({ ratio: 1 });
		const box = (await goOn.boundingBox())!;
		await page.waitForTimeout(800);
		await page.mouse.move(box.x + box.width / 2, box.y + 5);
		await press(page, 1);
		await expect(panel(page).getByRole("heading", { level: 2, name: "When should the dome close for wind?" })).toBeFocused();
		await press(page, 2);
		await page.waitForTimeout(400);
		await secondIsUnanswered();
		await expectList();

		await sendButton.click();
		await goOn.click();
		await expect(page.getByRole("heading", { level: 2, name: "Nothing needs you" })).toBeFocused();
		expect(sent).toEqual(["Q1", "Q2"]);
	});
}

for (const key of ["Enter", "Space"]) {
	test(`decisions: ${key} presses Continue, then Send in the review that was left open @P0`, async ({ page }) => {
		const { sent, goOn, sendButton, secondIsUnanswered } = await answerBeforeAnOpenReview(page, 390);
		await goOn.press(key);
		await page.waitForTimeout(400);
		await secondIsUnanswered();
		await sendButton.press(key);
		await expect(card(page)).toBeVisible();
		expect(sent).toEqual(["Q1", "Q2"]);
	});
}

for (const how of ["a click", "Enter", "Space", "a double click"]) {
	test(`decisions: ${how} on Send sends the answer once @P0`, async ({ page }) => {
		await openAnswering(page, askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]));
		const sent = answersSent(page);
		await panel(page).getByRole("button", { name: "Keep open" }).click();
		await panel(page).getByRole("button", { name: "Review After ten minutes" }).click();
		const sendButton = panel(page).getByRole("button", { name: "Send to Quill" });
		if (how === "a click") await sendButton.click();
		else if (how === "a double click") {
			await sendButton.hover();
			// A press right after the click on Review would count as part of it.
			await page.waitForTimeout(800);
			await doubleClickHere(page, 60);
		} else await sendButton.press(how);
		await expect(card(page)).toBeVisible();
		await page.waitForTimeout(300);
		expect(sent).toEqual(["Q1"]);
	});
}

test("decisions: Continue stays in place and works when the outcome arrives first @P0", async ({ page }) => {
	const calls = askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]);
	await openAnswering(page, calls);
	await panel(page).getByRole("button", { name: "Keep open" }).click();
	await panel(page).getByRole("button", { name: "Review After ten minutes" }).click();
	await panel(page).getByRole("button", { name: "Send to Quill" }).click();
	const goOn = panel(page).getByRole("button", { name: "Continue", exact: true });
	await goOn.focus();
	const fromCard = async () => {
		const [cardBox, button] = [await card(page).boundingBox(), await goOn.boundingBox()];
		return { x: button!.x - cardBox!.x, y: button!.y - cardBox!.y - cardBox!.height };
	};
	const before = await fromCard();
	await changeCall(page, calls[0]!, { state: "done", stateLabel: "Done", outcome: "The dome closed on time", outcomeAt: "2026-12-20T16:45:00.000Z" });
	const outcome = panel(page).getByRole("region", { name: "Outcome" });
	await expect(outcome).toContainText("The dome closed on time");
	expect(await fromCard()).toEqual(before);
	expect(await below(goOn, outcome)).toBe(true);
	await expect(goOn).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(panel(page).getByRole("heading", { level: 2, name: "When should the dome close for wind?" })).toBeFocused();
});

test("decisions: a long answer and note wrap inside the saved card on a narrow window @P0", async ({ page }) => {
	const [call] = askedBy(["When should the dome close for rain?"]);
	const label = "AtTheFirstAlertOnEveryDomeAndInAnySeason".repeat(3);
	await openAnswering(page, [{ ...call!, options: [{ label, consequence: "Some clear nights end early." }, call!.options[1]!] }], { width: 390 });
	await panel(page).getByRole("button", { name: `Review ${label}` }).click();
	await panel(page).getByRole("button", { name: "Add a note (optional)" }).click();
	await panel(page).getByRole("textbox").fill("NoSpacesInThisNote".repeat(8));
	await panel(page).getByRole("button", { name: "Send to Quill" }).click();
	await expect(card(page)).toBeVisible();
	expect(await card(page).evaluate((element) => [...element.querySelectorAll("*")].every((child) => child.scrollWidth <= element.clientWidth))).toBe(true);
	await expect(panel(page).getByText("1/1", { exact: true })).toBeInViewport({ ratio: 1 });
});

test("decisions: beside the board an answered request keeps its options and receipt @P0", async ({ page }) => {
	await openAnswering(page, askedBy(["When should the dome close for rain?", "When should the dome close for wind?"]));
	await send(page, "Review After ten minutes");
	await page.clock.resume();
	await expect(queue(page)).toBeVisible();
	await page.goto("/#/decisions?call=Q1");
	await expect(choices(page).getByText("Chosen", { exact: true })).toBeVisible();
	await expect(panel(page).getByText("Not delivered yet")).toBeVisible();
	await expect(card(page)).toHaveCount(0);
});
