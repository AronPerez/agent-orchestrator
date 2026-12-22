import { expect, test } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

test("a task waits for its project and starts once with its goal @T0", async ({ page, baseURL }) => {
	const projectId = "reports-project";
	const brief = "Prepare the annual report";
	const goalText = "Review the report tables";
	const requests: Record<string, unknown>[] = [];
	const blocked: string[] = [];
	const errors: string[] = [];
	let projectReads = 0;
	let agentReads = 0;
	let releaseProject!: () => void;
	const project = new Promise<void>((resolve) => { releaseProject = resolve; });
	await page.context().route("**/*", async (route) => {
		const url = new URL(route.request().url());
		if (url.origin === new URL(baseURL!).origin && ["GET", "HEAD"].includes(route.request().method())) return route.continue();
		blocked.push(`${route.request().method()} ${url.origin}${url.pathname}`);
		return route.abort("blockedbyclient");
	});
	await page.routeWebSocket(/.*/, (socket) => socket.close());
	page.on("pageerror", (error) => errors.push(error.message));
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [] });
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		if (pathname === `/api/v1/projects/${projectId}`) {
			projectReads++;
			await project;
			return route.fulfill({ json: { status: "ok", project: { id: projectId, agent: "codex", config: { worker: { agent: "codex" } } } } });
		}
		if (pathname.startsWith("/api/v1/agents/readiness")) {
			agentReads++;
			return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex")] } });
		}
		if (pathname === "/api/v1/settings") return route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"] } });
		if (pathname === "/api/v1/agents/chat/permission-modes") return route.fulfill({ json: { agents: [{ agent: "codex", modes: ["default", "auto"] }] } });
		if (pathname === "/api/v1/orchestrators/delegate") {
			requests.push(route.request().postDataJSON() as Record<string, unknown>);
			await page.evaluate(({ id, title }) => (window as unknown as { __aoFakeAgent: { createWorker: (worker: unknown) => void } }).__aoFakeAgent.createWorker({ id, provider: "codex", title, mode: "chat" }), { id: "report-worker", title: brief });
			return route.fulfill({ json: { workerId: "report-worker" } });
		}
		return route.fulfill({ json: { status: "ok" } });
	});
	try {
		await page.goto(`/#/new?project=${projectId}`);
		await expect.poll(() => projectReads > 0 && agentReads > 0).toBe(true);
		const task = page.getByRole("combobox", { name: "Message the agent" });
		await task.fill(brief);
		await page.getByRole("button", { name: "Goal", exact: true }).click();
		const goal = page.getByRole("textbox", { name: "Goal" });
		const limit = page.getByRole("combobox", { name: "Time limit" });
		await goal.fill(goalText);
		await limit.click();
		await page.getByRole("option", { name: "2 hours" }).click();
		const send = page.getByRole("button", { name: "Send message", exact: true });
		await expect(send).toBeEnabled();
		await send.click();
		await expect(page.getByText(brief, { exact: true })).toBeVisible();
		await expect(goal).toHaveValue(goalText);
		await expect(goal).toBeDisabled();
		await expect(limit).toHaveText("2 hours");
		await expect(limit).toBeDisabled();
		expect(requests).toHaveLength(0);
		releaseProject();
		await expect.poll(() => requests.length).toBe(1);
		expect(requests[0]).toMatchObject({ brief, goal: goalText, timeboxSeconds: 7200 });
		await expect(page).toHaveURL(/sessions\/report-worker/);
		expect(requests).toHaveLength(1);
		expect(blocked).toEqual([]);
		expect(errors).toEqual([]);
	} finally {
		releaseProject();
	}
});
