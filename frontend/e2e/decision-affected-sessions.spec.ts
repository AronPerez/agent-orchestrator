import { expect, test } from "@playwright/test";
import type { WorkspaceSummary } from "../src/renderer/types/workspace";
import de from "../src/renderer/i18n/de.json";
import en from "../src/renderer/i18n/en.json";
import es from "../src/renderer/i18n/es.json";
import fr from "../src/renderer/i18n/fr.json";
import ja from "../src/renderer/i18n/ja.json";
import ko from "../src/renderer/i18n/ko.json";
import ptBR from "../src/renderer/i18n/pt-BR.json";
import ru from "../src/renderer/i18n/ru.json";
import tr from "../src/renderer/i18n/tr.json";
import zhCN from "../src/renderer/i18n/zh-CN.json";
import { askedBy, openAnswering } from "./support/decisions-answering";
import { panel } from "./support/decisions-queue";
import { openSession, question } from "./support/session-open-questions";

test("a decision shows its affected sessions without moving the choices @P0", async ({ page }) => {
	const [call] = askedBy(["Which format should the report use?"]);
	Object.assign(call!, {
		context: "The report is ready.\nThe team needs a format.\nBoth choices can be delivered today.",
		options: [{ label: "Use a table", consequence: "It fits on one page." }, { label: "Use a chart", consequence: "It needs a legend." }],
		ownerSessionId: "owner-1", ownerSessionName: "Robin",
	});
	await openAnswering(page, [call!], { theme: "light", width: 1280 });
	const decision = panel(page);
	await decision.evaluate((element) => {
		Object.assign((element as HTMLElement).style, { width: "390px", minWidth: "390px", maxWidth: "390px", flex: "0 0 390px" });
	});
	await page.evaluate(() => {
		const fake = window.__aoFakeAgent!;
		fake.createWorker({ id: "owner-1", title: "Robin" });
		fake.createWorker({ id: "waiter-1", title: "Rowan" });
	});
	const choices = decision.getByRole("list", { name: "Options" });
	await expect(choices).toBeVisible();
	await expect(decision.getByText("2 sessions affected")).toHaveCount(0);
	const firstChoice = choices.getByRole("listitem").first();
	const before = await firstChoice.boundingBox();
	await page.evaluate(() => {
		const fake = window.__aoFakeAgent!;
		const snapshot = fake.snapshot;
		fake.snapshot = () => {
			const workspaces = snapshot() as WorkspaceSummary[];
			const waiter = workspaces.flatMap((workspace) => workspace.sessions).find((session) => session.id === "waiter-1");
			if (waiter) waiter.waitingOn = { sessionId: "owner-1", reportId: "report-1", note: "Waiting for the format", since: "2026-12-20T16:00:00Z" };
			return workspaces;
		};
		fake.setStatus("waiter-1", "working");
	});
	await expect(decision.getByText("2 sessions affected")).toBeVisible();
	const after = await firstChoice.boundingBox();
	const count = await decision.getByText("2 sessions affected").boundingBox();
	expect(Math.abs(after!.y - before!.y)).toBeLessThan(1);
	expect(count!.y + count!.height).toBeLessThanOrEqual(after!.y);
	await decision.getByRole("button", { name: /Robin session/ }).click();
	await expect(decision.getByText("Robin · owner-1")).toBeVisible();
	await expect(decision.getByText("Rowan · waiter-1")).toBeVisible();
	await expect(decision.getByText("Waiting for the format")).toBeVisible();
	await decision.getByRole("button", { name: "Review Use a chart" }).click();
	await decision.getByRole("button", { name: /^Send/ }).click();
	await expect(decision.getByRole("region", { name: "Answer saved" })).toBeVisible();
	await expect(decision.getByText("2 sessions affected")).toHaveCount(0);
	await expect(decision.getByText("Rowan · waiter-1")).toHaveCount(0);
});


test("the session panel puts the count beside Open decision", async ({ page }) => {
	const call = question("dec_format", "Which format should the report use?");
	const inspector = await openSession(page, { calls: [call] });
	const open = inspector.getByRole("button", { name: "Open decision" });
	await expect(open).toBeVisible();
	await expect(inspector.getByText("2 sessions affected")).toHaveCount(0);
	await page.evaluate(() => {
		const fake = window.__aoFakeAgent!;
		const snapshot = fake.snapshot;
		fake.snapshot = () => {
			const workspaces = snapshot() as WorkspaceSummary[];
			const waiter = workspaces.flatMap((workspace) => workspace.sessions).find((session) => session.id === "moss");
			if (waiter) waiter.waitingOn = { sessionId: "wren", reportId: "report-2", note: "Waiting for the format", since: "2026-12-20T16:00:00Z" };
			return workspaces;
		};
		fake.setStatus("moss", "working");
	});
	const count = inspector.getByText("2 sessions affected");
	await expect(count).toBeVisible();
	const [buttonBox, countBox] = await Promise.all([open.boundingBox(), count.boundingBox()]);
	expect(countBox!.x).toBeGreaterThanOrEqual(buttonBox!.x + buttonBox!.width);
	expect(countBox!.y).toBeLessThan(buttonBox!.y + buttonBox!.height);
});

test("localized count strings fit below a long context at wide and narrow widths", async ({ page }) => {
	const [call] = askedBy(["Which format should the report use?"]);
	Object.assign(call!, {
		context: `${"The report needs a format before the team can finish. ".repeat(9)}The final note.`,
		ownerSessionId: "owner-1", ownerSessionName: "Robin",
	});
	await openAnswering(page, [call!], { theme: "light", width: 1280 });
	await page.evaluate(() => {
		const fake = window.__aoFakeAgent!;
		fake.createWorker({ id: "owner-1", title: "Robin" });
		fake.createWorker({ id: "waiter-1", title: "Rowan" });
		const snapshot = fake.snapshot;
		fake.snapshot = () => {
			const workspaces = snapshot() as WorkspaceSummary[];
			const waiter = workspaces.flatMap((workspace) => workspace.sessions).find((session) => session.id === "waiter-1");
			if (waiter) waiter.waitingOn = { sessionId: "owner-1", reportId: "report-1", note: "Waiting for the format", since: "2026-12-20T16:00:00Z" };
			return workspaces;
		};
		fake.setStatus("waiter-1", "working");
	});
	const decision = panel(page);
	const originalCount = decision.getByText("2 sessions affected");
	await expect(originalCount).toBeVisible();
	await originalCount.evaluate((element) => element.setAttribute("data-test-affected-count", ""));
	const count = decision.locator("[data-test-affected-count]");
	const toggle = decision.getByRole("button", { name: "Details", exact: true });
	await expect(toggle).toBeVisible();
	const firstChoice = decision.getByRole("list", { name: "Options" }).getByRole("listitem").first();
	const catalogs: Array<[string, Record<string, string | string[]>]> = [
		["de", de], ["en", en], ["es", es], ["fr", fr], ["ja", ja],
		["ko", ko], ["pt-BR", ptBR], ["ru", ru], ["tr", tr], ["zh-CN", zhCN],
	];
	for (const width of [1280, 390]) {
		await page.setViewportSize({ width, height: 900 });
		for (const [locale, catalog] of catalogs) {
			for (const number of [2, 5]) {
				const plural = new Intl.PluralRules(locale).select(number);
				const template = catalog[`decisions.sessionsAffected_${plural}`] ?? catalog["decisions.sessionsAffected_other"];
				if (typeof template !== "string") throw new Error(`Missing affected-session translation for ${locale}`);
				const text = template.replace("{{count}}", String(number));
				await count.evaluate((element, value) => { element.textContent = value; }, text);
				const [panelBox, toggleBox, countBox, choiceBox] = await Promise.all([decision.boundingBox(), toggle.boundingBox(), count.boundingBox(), firstChoice.boundingBox()]);
				expect(countBox!.y, `${locale} ${number} at ${width}px`).toBeGreaterThanOrEqual(toggleBox!.y + toggleBox!.height);
				expect(countBox!.y + countBox!.height, `${locale} ${number} at ${width}px`).toBeLessThanOrEqual(choiceBox!.y);
				expect(countBox!.x, `${locale} ${number} at ${width}px`).toBeGreaterThanOrEqual(panelBox!.x);
				expect(countBox!.x + countBox!.width, `${locale} ${number} at ${width}px`).toBeLessThanOrEqual(panelBox!.x + panelBox!.width);
				expect(await count.evaluate((element) => getComputedStyle(element).whiteSpace)).toBe("nowrap");
			}
		}
	}
});
