import { expect, test } from "@playwright/test";
import { askedBy, openAnswering } from "./support/decisions-answering";
import { panel } from "./support/decisions-queue";

for (const freshness of ["current", "outdated", "unknown"] as const) {
	test(`shows the ${freshness} result at narrow width`, async ({ page }) => {
		const [call] = askedBy(["Accept the report?"]);
		call!.options = [{ label: "Accept result", consequence: "Accepting this result won't merge it." }, { label: "Request changes", consequence: "" }];
		call!.result = { sessionId: "K62", sessionName: "Quill", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abcdef1" }], currentRepositories: freshness === "outdated" ? [{ name: "__root__", commit: "1234567" }] : undefined, freshness };
		await openAnswering(page, [call!], { width: 390 });
		const decision = panel(page);
		await expect(decision.getByText("Reviewed head")).toBeVisible();
		await expect(decision.getByText("abcdef1")).toBeVisible();
		const accept = decision.getByRole("button", { name: "Review Accept result" });
		if (freshness === "outdated") {
			await expect(accept).toBeDisabled();
			await expect(accept).toHaveAccessibleDescription(/Current.*1234567/);
		} else await expect(accept).toBeEnabled();
		await expect(decision.getByRole("button", { name: "Review Request changes" })).toBeEnabled();
		if (freshness === "unknown") await expect(decision.getByText("Unknown", { exact: true })).toBeVisible();
	});
}

for (const [reason, message] of [["changed", "The result changed after you accepted it."], ["not_seen", "You accepted this on a computer that could not show the result."]] as const) {
	test(`explains a returned result: ${reason}`, async ({ page }) => {
		const [call] = askedBy(["Accept the report?"]);
		Object.assign(call!, { delivery: "outdated", resultOutdatedReason: reason, standingEntryId: "answer-1", choice: "option", option: 1, chosenLabel: "Accept result", options: [{ label: "Accept result", consequence: "Accepting this result won't merge it." }, { label: "Request changes", consequence: "" }], result: { sessionId: "K62", sessionName: "Quill", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abcdef1" }], freshness: "current" } });
		await openAnswering(page, [call!], { width: 390 });
		await expect(panel(page).getByText(message)).toBeVisible();
		await expect(panel(page).getByText("Answered: Accept result")).toBeVisible();
		await expect(panel(page).getByRole("button", { name: "Review Accept result" })).toBeEnabled();
	});
}

test("shows German result labels at narrow width", async ({ page }) => {
	const [call] = askedBy(["Accept the report?"]);
	call!.result = { sessionId: "K62", sessionName: "Quill", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abcdef1" }], freshness: "unknown" };
	await openAnswering(page, [call!], { width: 390 });
	await page.evaluate(async () => {
		const load = new Function("return import('/src/renderer/i18n/instance.ts')") as () => Promise<{ appI18n: { changeLanguage: (locale: string) => Promise<unknown> } }>;
		await (await load()).appI18n.changeLanguage("de");
	});
	const decision = page.getByRole("complementary", { name: "Entscheidung" });
	await expect(decision.getByText("Geprüfter Stand")).toBeVisible();
	await expect(decision.getByText("Aktuell", { exact: true })).toBeVisible();
});

test("a refused acceptance refreshes the result and keeps the note", async ({ page }) => {
	const [call] = askedBy(["Accept the report?"]);
	call!.options = [{ label: "Accept result", consequence: "Accepting this result won't merge it." }, { label: "Request changes", consequence: "" }];
	call!.result = { sessionId: "K62", sessionName: "Quill", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abcdef1" }], freshness: "current" };
	await openAnswering(page, [call!], { width: 390 });
	await page.route("**/api/v1/decisions/Q1/answer", async (route) => {
		call!.result = { ...call!.result!, freshness: "outdated", currentRepositories: [{ name: "__root__", commit: "1234567" }] };
		await route.fulfill({ status: 409, json: { error: "conflict", code: "DECISION_RESULT_OUTDATED", message: "Result changed." } });
	});
	const decision = panel(page);
	await decision.getByRole("button", { name: "Review Accept result" }).click();
	await decision.getByRole("button", { name: "Add a note (optional)" }).click();
	await decision.getByLabel("Note for the session (optional)").fill("Check the report");
	await decision.getByRole("button", { name: /^Send/ }).click();
	await expect(decision.getByRole("alert")).toContainText("Save failed");
	await expect(decision.getByRole("button", { name: "Review Accept result" })).toBeDisabled();
	await decision.getByRole("button", { name: "Review Request changes" }).click();
	await expect(decision.getByLabel("Note for the session (optional)")).toHaveValue("Check the report");
});
