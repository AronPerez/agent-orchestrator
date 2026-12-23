import { expect, test } from "@playwright/test";
import { breakdown, openUsageBySession, rows, type UsageSession } from "./support/usage-teams";

test.use({ timezoneId: "UTC", locale: "en-US" });

const PROJECTS = { storefront: "storefront" };
const SESSIONS: UsageSession[] = [
	{ id: "lead", title: "Checkout lead", project: "storefront", orchestrator: true },
	{ id: "form", title: "Payment form", project: "storefront", parent: "lead", reported: { "2026-12-20": { cents: 36, tokens: 9_800 } } },
	{ id: "copy", title: "Receipt copy", project: "storefront", parent: "lead" },
	{ id: "search", title: "Search filters", project: "storefront", reported: { "2026-12-19": { cents: 12, tokens: 4_300 } } },
];

// Renderer evidence with made-up data, not proof of real cost reports.
test("Usage puts an orchestrator's sessions under one row, and opens one @T0", async ({ page }) => {
	await openUsageBySession(page, SESSIONS, PROJECTS);

	await expect(rows(page)).toHaveCount(5);
	const team = rows(page).nth(0);
	await expect(team).toContainText("Checkout lead · storefront");
	await expect(team).toContainText("1 of 3 sessions reported");
	await expect(team.getByRole("cell")).toHaveText(["1", /./, "$0.36", "Partial · not a bill", "9.8K"]);
	await expect(rows(page).nth(1).getByRole("cell")).toHaveText(["", /Checkout lead\s*Not reported/, "—", "—", "—"]);
	await expect(rows(page).nth(2).getByRole("cell")).toHaveText(["", "Payment form", "$0.36", "75.0%", "9.8K"]);
	await expect(rows(page).nth(3).getByRole("cell")).toHaveText(["", /Receipt copy\s*Not reported/, "—", "—", "—"]);
	await expect(rows(page).nth(4).getByRole("cell")).toHaveText(["2", /Search filters\s*storefront/, "$0.12", "25.0%", "4.3K"]);

	const left = (index: number) => rows(page).nth(index).getByRole("button").evaluate((element) => element.getBoundingClientRect().left);
	expect(await left(2)).toBeGreaterThan(await left(4));

	await rows(page).nth(3).getByRole("button").click();
	await expect(page).toHaveURL(/projects\/storefront\/sessions\/copy/);
});

test("Usage's team rows fit a 640 px window without sideways scrolling @T0", async ({ page }) => {
	await openUsageBySession(page, SESSIONS, PROJECTS, { width: 640 });
	await expect(rows(page)).toHaveCount(5);
	await expect(breakdown(page).getByText("1 of 3 sessions reported")).toBeVisible();
	const sideways = await page.evaluate(() => {
		const viewport = document.querySelector("main [data-radix-scroll-area-viewport]")!;
		return [document.documentElement, viewport].map((element) => element.scrollWidth - element.clientWidth);
	});
	expect(sideways).toEqual([0, 0]);
});

const LONG_NAME = "Rework the checkout receipt so long order notes wrap on narrow label printers";
const LONG_ID = "lantern-warehouse-123456";
const LEAD_ID = "lantern-warehouse-654321";
const TWINS: UsageSession[] = [
	{ id: LEAD_ID, title: LONG_NAME, project: "storefront", orchestrator: true },
	{ id: "tidepool-31", title: "Labels", project: "storefront", parent: LEAD_ID, reported: { "2026-12-20": { cents: 36, tokens: 9_800 } } },
	{ id: "tidepool-32", title: "Labels", project: "storefront", parent: LEAD_ID },
	{ id: "lantern-warehouse-222222", title: "Labels", project: "storefront", parent: LEAD_ID },
	{ id: "replaced-7", title: LONG_NAME, project: "storefront", orchestrator: true },
	{ id: "stock", title: "Stock count", project: "storefront", parent: "replaced-7", reported: { "2026-12-20": { cents: 20, tokens: 5_000 } } },
	{ id: LONG_ID, title: LONG_NAME, project: "storefront", reported: { "2026-12-19": { cents: 12, tokens: 4_300 } } },
	{ id: "tidepool-8", title: "QA", project: "storefront", reported: { "2026-12-19": { cents: 2, tokens: 400 } } },
	{ id: "tidepool-9", title: "QA", project: "storefront", reported: { "2026-12-19": { cents: 1, tokens: 300 } } },
];
const NEED_ID = [LEAD_ID, "tidepool-31", "tidepool-32", "lantern-warehouse-222222", "replaced-7", LONG_ID, "tidepool-8", "tidepool-9"];

for (const width of [1280, 640]) {
	test(`Usage keeps the ID's number beside a repeated name at ${width} px @T0`, async ({ page }) => {
		expect(LONG_ID).toHaveLength(24);
		await openUsageBySession(page, TWINS, PROJECTS, { width });
		await expect(rows(page)).toHaveCount(11);

		const spoken = breakdown(page).locator("span.sr-only").filter({ hasText: /^ · / });
		await expect(spoken).toHaveCount(NEED_ID.length);
		for (const id of NEED_ID) {
			const label = spoken.filter({ hasText: new RegExp(`· ${id}$`) }).locator("..");
			const sizes = await label.evaluate((element) => {
				const parts = [...element.querySelectorAll("span:not(.sr-only)")].filter((part) => !part.firstElementChild);
				const [name, , front, number] = parts;
				const note = [...element.closest("td")!.querySelectorAll("span")].find((part) => part.textContent === "Not reported");
				const cell = element.closest("td")!.getBoundingClientRect();
				const box = (part: Element) => part.getBoundingClientRect();
				const whole = (part: Element) => part.scrollWidth <= part.clientWidth && box(part).left >= cell.left && box(part).right <= cell.right;
				return {
					numberWhole: whole(number!),
					numberClear: !note || box(note).left >= box(number!).right,
					frontWhole: whole(front!),
					nameStarts: name!.clientWidth >= Math.min(name!.scrollWidth, 24),
					noteShows: !note || (note.clientWidth > 0 && box(note).right <= cell.right),
					sameLine: Math.abs(box(number!).top - box(name!).top) < 2,
				};
			});
			expect.soft(sizes, id).toEqual({ numberWhole: true, numberClear: true, frontWhole: width === 1280 ? true : expect.any(Boolean), nameStarts: true, noteShows: true, sameLine: true });
			const button = breakdown(page).getByRole("button").filter({ has: label });
			if (await button.count()) await expect.soft(button).toHaveAccessibleName(new RegExp(` · ${id}(?![0-9])`));
		}
		const sideways = await page.evaluate(() => {
			const viewport = document.querySelector("main [data-radix-scroll-area-viewport]")!;
			return [document.documentElement, viewport].map((element) => element.scrollWidth - element.clientWidth);
		});
		expect(sideways).toEqual([0, 0]);
	});
}
