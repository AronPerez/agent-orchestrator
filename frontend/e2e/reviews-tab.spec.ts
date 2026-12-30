import { expect, test, type Page } from "@playwright/test";
import type { components } from "../src/api/schema";
import { installFakeBridge } from "./support/fake-bridge";
import { openInspector, openInspectorPanel } from "./support/open-inspector";

// dev:web (VITE_NO_ELECTRON=1) serves lib/mock-data.ts. Use stable session URLs
// so fixture title changes do not prevent these tests from reaching Reviews.

async function answerWithPersonReview(page: Page, sessionId: string, number: number) {
	const url = `https://github.com/Untrivial-ai/agent-orchestrator/pull/${number}`;
	const reviewUrl = `${url}#pullrequestreview-3101`;
	const observedAt = "2026-12-01T12:00:00Z";
	const pr = {
		url,
		htmlUrl: url,
		number,
		title: "Sample panel feedback",
		state: "open",
		provider: "github",
		repo: "Untrivial-ai/agent-orchestrator",
		author: "octocat",
		sourceBranch: "demo/sample-panel",
		targetBranch: "main",
		headSha: "preview-318",
		additions: 68,
		deletions: 12,
		changedFiles: 2,
		ci: { state: "passing", autoInjectCI: true, failingChecks: [], checks: [] },
		review: {
			decision: "changes_requested",
			hasUnresolvedHumanComments: true,
			reviews: [{
				reviewerId: "sample-reviewer",
				verdict: "changes_requested",
				submittedAt: observedAt,
				reviewUrl,
				body: "The **sample panel** looks clearer. Please address the two layout notes.",
				autoInjectReview: false,
			}],
			unresolvedBy: [{
				reviewerId: "sample-reviewer",
				count: 2,
				reviewUrl,
				links: [
					{ url: `${url}#discussion_r31801`, reviewId: "3101", file: "src/panel.tsx", line: 84, body: "Keep the label on one line when the sample panel narrows.", autoInjectReview: false },
					{ url: `${url}#discussion_r31802`, reviewId: "3101", file: "src/layout.css", line: 219, body: "Use the same spacing as the adjacent sample row.", autoInjectReview: false },
				],
			}],
		},
		mergeability: { state: "blocked", reasons: [], prUrl: url },
		labels: [],
		requestedReviewers: [],
		commits: [],
		commitCount: 0,
		updatedAt: observedAt,
	} satisfies components["schemas"]["SessionPRSummary"];
	await installFakeBridge(page);
	await page.route(`http://127.0.0.1:8080/api/v1/sessions/${sessionId}/pr`, (route) =>
		route.fulfill({ json: { sessionId, prs: [pr], linkedPrs: [] } satisfies components["schemas"]["ListSessionPRsResponse"] }),
	);
	const run = {
		id: "sample-orchestrator-run", batchId: "sample-review-batch", reviewId: "sample-review", sessionId,
		prUrl: url, githubReviewId: "31801", harness: "codex", reviewerModel: "", status: "completed", targetSha: pr.headSha, triggerSource: "manual",
		verdict: "changes_requested", body: "The sample layout needs another pass.", createdAt: observedAt, autoInjectReview: true,
	} satisfies components["schemas"]["ReviewRun"];
	await page.route(`http://127.0.0.1:8080/api/v1/sessions/${sessionId}/reviews`, (route) =>
		route.fulfill({
			json: { reviews: [], runs: [run], activeReviewers: [], chatReviewerIds: [], autoReviewPending: false, reviewerHandleId: "" } satisfies components["schemas"]["ListReviewsResponse"],
		}),
	);
}

test("the Reviews tab renders the reviewer and the PR's comments for a session that owns PRs", async ({ page }) => {
	await page.goto("/#/projects/ao-demo/sessions/demo-ready");

	const inspector = await openInspector(page);

	await openInspectorPanel(page, "reviews");

	await expect(inspector.getByText("Reviews start once the worker opens a pull request.")).toHaveCount(0);
	await expect(inspector.getByRole("button", { name: /Select reviewer agent/ })).toBeVisible();
	await expect(inspector.getByRole("switch", { name: "Auto-review" })).toBeVisible();
	await expect(inspector.getByRole("button", { name: "Review now" })).toBeVisible();
	const block = inspector.getByTestId("review-pr-block").first();
	await expect(block).toBeVisible();
	await expect(block.getByRole("tab", { name: /^Open/ })).toHaveAttribute("aria-selected", "true");
	await expect(inspector.getByRole("button", { name: "Open terminal" })).toHaveCount(0);
});

test("the Reviews tab says where reviews start for a worker with no PR yet", async ({ page }) => {
	await page.goto("/#/projects/ao-demo/sessions/demo-working");

	const inspector = await openInspector(page);
	await openInspectorPanel(page, "reviews");
	await expect(inspector.getByText("Reviews start once the worker opens a pull request.")).toBeVisible();
	await expect(inspector.getByRole("button", { name: "Review now" })).toBeDisabled();
});

test("reviewer controls and comment rows fit the inspector at minimum width @T0", async ({ page }) => {
	await page.addInitScript(() => {
		window.localStorage.setItem("ao.inspector.widthPx", "350");
	});
	await page.setViewportSize({ height: 900, width: 1100 });
	await answerWithPersonReview(page, "demo-needs-input", 318);
	await page.goto("/#/projects/ao-demo/sessions/demo-needs-input");

	const inspector = await openInspector(page);
	await openInspectorPanel(page, "reviews");

	const reviewerSelect = inspector.getByRole("button", { name: /Select reviewer agent/ });
	const reviewNow = inspector.getByRole("button", { name: "Review now" });
	await expect(reviewerSelect).toBeVisible();
	await expect(reviewNow).toBeVisible();

	const block = inspector.getByTestId("review-pr-block").first();
	await expect(block).toBeVisible();
	const rows = block.getByTestId("review-comment");
	await expect(rows.first()).toBeVisible();
	await expect(block.getByText("sample-reviewer").first()).toBeVisible();
	const providerRows = rows.filter({ has: page.getByRole("button", { name: "sample-reviewer", exact: true }) });
	await expect(providerRows).toHaveCount(3);
	await expect(rows.filter({ has: page.getByRole("button", { name: "Orchestrator", exact: true }) })).toHaveCount(1);
	await expect(rows).toHaveCount(4);

	// A comment not yet sent to the agent starts open with Send to agent in reach;
	// its header folds it to two lines and opens it again.
	const firstRow = providerRows.first();
	const header = firstRow.locator("[aria-expanded]").first();
	if ((await header.getAttribute("aria-expanded")) === "true") {
		await expect(firstRow.getByRole("button", { name: "Send to agent" })).toBeVisible();
		await header.click();
	}
	await expect(header).toHaveAttribute("aria-expanded", "false");
	await header.click();
	await expect(header).toHaveAttribute("aria-expanded", "true");
	await expect(firstRow.getByRole("button", { name: "Collapse" })).toBeVisible();

	const overflows = await inspector.evaluate((root) => {
		const targets = [
			root.querySelector<HTMLElement>('[role="tabpanel"]'),
			...root.querySelectorAll<HTMLElement>('[data-testid="review-pr-block"]'),
			...root.querySelectorAll<HTMLElement>('[data-testid="review-comment"]'),
		].filter((element): element is HTMLElement => Boolean(element));

		return targets.flatMap((element) => {
			const bounds = element.getBoundingClientRect();
			const culprits = Array.from(element.querySelectorAll<HTMLElement>("*"))
				.filter((child) => {
					const childBounds = child.getBoundingClientRect();
					if (childBounds.width === 0 || childBounds.height === 0) return false;
					return childBounds.left < bounds.left - 1 || childBounds.right > bounds.right + 1;
				})
				.slice(0, 3)
				.map((child) => child.getAttribute("aria-label") || child.className || child.tagName);
			return culprits.length > 0
				? [{ culprits, target: element.dataset.testid || element.className || element.getAttribute("role") }]
				: [];
		});
	});

	expect(overflows).toEqual([]);
});
