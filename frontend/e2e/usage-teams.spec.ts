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
