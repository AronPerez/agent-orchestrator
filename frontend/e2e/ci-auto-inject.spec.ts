import { expect, test } from "@playwright/test";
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

test("a failing PR captured with injection disabled keeps its checks visible", async ({ page }) => {
	const sessionId = "ci-not-injected";
	const url = "https://github.com/acme/demo/pull/324";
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
	const fact = { url, number: 324, state: "open", ci: "failing", review: "none", mergeability: "blocked", reviewComments: false, updatedAt };

	await installFakeAgent(page, { workers: [{ id: sessionId, title: pr.title, status: "ci_failed", activity: "idle" }] });
	// The fake worker has no field for the policy or its PRs, so add them to what the app reads.
	await page.addInitScript(({ sessionId, fact }) => {
		const agent = window.__aoFakeAgent!;
		const read = agent.snapshot;
		agent.snapshot = () => (read() as { sessions: { id: string }[] }[]).map((project) => ({
			...project,
			sessions: project.sessions.map((session) => (session.id === sessionId ? { ...session, autoInjectCI: false, prs: [fact] } : session)),
		}));
	}, { sessionId, fact });
	await page.route(`http://127.0.0.1:8080/api/v1/sessions/${sessionId}/pr`, (route) =>
		route.fulfill({ json: { sessionId, prs: [pr], linkedPrs: [] } satisfies components["schemas"]["ListSessionPRsResponse"] }),
	);
	await page.goto(`/#/projects/fake-proj/sessions/${sessionId}`);

	const inspector = await openInspector(page);
	const toggle = inspector.getByRole("switch", { name: "Automatically fix CI failures" });
	await expect(toggle).toBeVisible();
	await expect(toggle).not.toBeChecked();
	await expect(inspector.getByRole("link", { name: "Checks failing" })).toHaveAttribute("href", `${url}/checks`);

	// Only the Developer mode PR view names the failing checks.
	await page.evaluate(() => {
		window.localStorage.setItem("ao.developerMode", "true");
		window.localStorage.setItem("ao.prView", "true");
	});
	await page.reload();
	await openInspector(page);
	await expect(toggle).toBeVisible();
	await expect(toggle).not.toBeChecked();
	await inspector.getByRole("button", { name: "Checks 1 failing" }).click();
	await expect(inspector.getByRole("link", { name: "renderer smoke", exact: true })).toBeVisible();
});
