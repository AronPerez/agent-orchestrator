import { expect, type Page } from "@playwright/test";
import { agentReadiness } from "../../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./fake-bridge";

const workerId = "goal-worker";
const at = "2026-08-26T06:00:00Z";

/** A New task page for one local project, with its chat session once a task starts. */
export async function openNewTask(page: Page, { projectId = "storefront", refusal, loseFirstAnswer }: {
	projectId?: string;
	/** The first start gets no answer at all, so nobody knows whether it went through. */
	loseFirstAnswer?: boolean;
	/** What the first start is refused with; later ones go through. */
	refusal?: { code: string; message: string };
} = {}) {
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [] });
	const requests: Record<string, unknown>[] = [];
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		if (pathname === "/api/v1/settings") return route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"] } });
		if (pathname === "/api/v1/agents/chat/permission-modes") {
			return route.fulfill({ json: { agents: [{ agent: "codex", modes: ["default", "accept-edits", "auto", "bypass-permissions"] }] } });
		}
		if (pathname.startsWith("/api/v1/agents/readiness")) return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex")] } });
		if (pathname === `/api/v1/projects/${projectId}`) {
			return route.fulfill({ json: { status: "ok", project: { id: projectId, agent: "codex", config: { worker: { agent: "codex" } } } } });
		}
		if (pathname === "/api/v1/orchestrators/delegate") {
			requests.push(route.request().postDataJSON() as Record<string, unknown>);
			if (loseFirstAnswer && requests.length === 1) return route.abort("connectionreset");
			if (refusal && requests.length === 1) return route.fulfill({ status: 400, json: { error: "validation", ...refusal } });
			await page.evaluate((id) => (window as unknown as { __aoFakeAgent: { createWorker: (worker: unknown) => void } }).__aoFakeAgent
				.createWorker({ id, provider: "codex", title: "Add a size filter", mode: "chat" }), workerId);
			return route.fulfill({ json: { workerId } });
		}
		if (pathname === `/api/v1/sessions/${workerId}/conversation`) {
			return route.fulfill({ json: {
				conversationId: "goal-conversation", sessionId: workerId, harness: "codex", mode: "chat", controller: "ready",
				latestSequence: 1, oldestSequence: 1, hasMoreBefore: false,
				turns: [{ id: "t1", state: "running", requestedAt: at, startedAt: at }],
				messages: [{ kind: "message", id: "m1", turnId: "t1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Add a size filter", streaming: false, createdAt: at }],
				activities: [], settings: {},
			} });
		}
		return route.fulfill({ json: { status: "ok" } });
	});
	await page.goto(`/#/new?project=${projectId}`);
	const task = page.getByRole("combobox", { name: "Message the agent" });
	await expect(task).toBeVisible();
	return {
		requests,
		workerId,
		task,
		goalButton: page.getByRole("button", { name: "Goal", exact: true }),
		goal: page.getByRole("textbox", { name: "Goal" }),
		limit: page.getByRole("combobox", { name: "Time limit" }),
		sendButton: page.getByRole("button", { name: "Send message", exact: true }),
	};
}
