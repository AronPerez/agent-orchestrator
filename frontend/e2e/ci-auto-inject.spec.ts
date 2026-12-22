import { expect, test, type Page } from "@playwright/test";
import type { components } from "../src/api/schema";
import { installFakeAgent } from "./support/fake-bridge";
import { openInspector } from "./support/open-inspector";

test("CI policy switch appears only once a pull request exists @T0", async ({ page }) => {
	await page.goto("/#/projects/ao-demo/sessions/demo-working");

	const inspector = await openInspector(page);
	const toggle = inspector.getByRole("switch", { name: "Automatically fix CI failures" });
	await expect(inspector.getByRole("button", { name: "Branch", exact: true })).toBeVisible();
	await expect(toggle).toHaveCount(0);
	await expect(inspector.getByText("No pull request opened yet.")).toHaveCount(0);

	await page.goto("/#/projects/ao-demo/sessions/demo-ready");
	await expect(page.getByRole("tab", { name: /Merge README screenshot asset update/ })).toBeVisible();
	await openInspector(page);
	await expect(toggle).toBeVisible();
	await expect(toggle).toBeChecked();

	await toggle.click();
	await expect(toggle).not.toBeChecked();
});

const sessionId = "ci-not-injected";
const url = "https://github.com/acme/demo/pull/324";

async function installFailingPR(page: Page) {
	const updatedAt = "2026-12-01T12:00:00Z";
	const check = { name: "renderer smoke", status: "failed", url: "https://github.com/acme/demo/actions/runs/1/job/1" } as const;
	const pr = {
		url,
		htmlUrl: url,
		number: 324,
		title: "Update the sample widget",
		state: "open",
		provider: "github",
		repo: "acme/demo",
		author: "octocat",
		sourceBranch: "demo/flake",
		targetBranch: "main",
		headSha: "preview-324",
		additions: 1,
		deletions: 1,
		changedFiles: 1,
		ci: { state: "failing", autoInjectCI: false, failingChecks: [{ ...check, conclusion: "failure" }], checks: [check] },
		review: { decision: "none", hasUnresolvedHumanComments: false, unresolvedBy: [] },
		mergeability: { state: "blocked", reasons: [], prUrl: url },
		labels: [],
		requestedReviewers: [],
		commits: [],
		commitCount: 0,
		updatedAt,
	} satisfies components["schemas"]["SessionPRSummary"];
	const fact = { url, number: 324, state: "open", ci: "failing", review: "none", mergeability: "blocked", reviewComments: false, updatedAt } as const;

	await installFakeAgent(page, { workers: [{ id: sessionId, title: pr.title, status: "ci_failed", activity: "idle", autoInjectCI: false, prs: [fact] }] });
	await page.route(`http://127.0.0.1:8080/api/v1/sessions/${sessionId}/pr`, (route) =>
		route.fulfill({ json: { sessionId, prs: [pr], linkedPrs: [] } satisfies components["schemas"]["ListSessionPRsResponse"] }),
	);
}

test("failing PR card links to checks with CI injection disabled @T0", async ({ page }) => {
	await installFailingPR(page);
	await page.goto(`/#/projects/fake-proj/sessions/${sessionId}`);

	const inspector = await openInspector(page);
	const toggle = inspector.getByRole("switch", { name: "Automatically fix CI failures" });
	await expect(toggle).toBeVisible();
	await expect(toggle).not.toBeChecked();
	await expect(inspector.getByRole("link", { name: "Checks failing" })).toHaveAttribute("href", `${url}/checks`);
});

test("failing PR developer view shows failing checks with CI injection disabled @T0", async ({ page }) => {
	await installFailingPR(page);
	await page.addInitScript(() => {
		window.localStorage.setItem("ao.developerMode", "true");
		window.localStorage.setItem("ao.prView", "true");
	});
	await page.goto(`/#/projects/fake-proj/sessions/${sessionId}`);
	const inspector = await openInspector(page);
	const toggle = inspector.getByRole("switch", { name: "Automatically fix CI failures" });
	await expect(toggle).toBeVisible();
	await expect(toggle).not.toBeChecked();
	await inspector.getByRole("button", { name: "Checks 1 failing" }).click();
	await expect(inspector.getByRole("link", { name: "renderer smoke", exact: true })).toBeVisible();
});
