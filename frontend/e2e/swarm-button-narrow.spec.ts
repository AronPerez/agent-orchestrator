import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { waitingCalls } from "./support/decisions-queue";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";

type SwarmLook = "View swarm" | "View result" | "Swarm needs you";

async function openChat(page: Page, width: number, look?: SwarmLook) {
	const done = look === "View result";
	const record = {
		id: "sw-1",
		projectId,
		clientMessageId: "ao-task-1",
		recipientSessionId: `${projectId}-orchestrator`,
		sentToSessionId: `${projectId}-orchestrator`,
		startedInSessionId: sessionId,
		goal: "Make the upload client retry a dropped connection.",
		turnId: "turn-1",
		requestedAt: at,
		state: done ? "done" : "open",
		...(done ? { result: "Uploads now retry three times." } : {}),
		workers: [{ sessionId: "worker-backoff", name: "Backoff timing", agent: "claude-code", state: done ? "done" : "working" }],
	};
	const calls = look === "Swarm needs you" ? waitingCalls(["Retry how many times?"]).map((call) => ({ ...call, projectId, ownerSessionId: "worker-backoff" })) : [];
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript(() => localStorage.setItem("ao.activeTime.v1", "0"));
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [
			{ id: sessionId, provider: "claude-code", title: "Retry the upload client", mode: "chat" },
			{ id: "worker-backoff", provider: "claude-code", title: "Backoff timing", mode: "chat" },
		],
	});
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${sessionId}/conversation`;
		const select = (id: string, name: string, category: string, currentValue: string, choices: object[]) => ({ id, name, category, type: "select", currentValue, choices });
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: { worker: { agent: "claude-code" } } } };
		else if (pathname === "/api/v1/swarms") json = { swarms: look ? [record] : [] };
		else if (pathname === "/api/v1/decisions/board") json = { calls, needsYouCount: calls.length, servingHostId: "h_e2e", doneSince: at };
		else if (pathname === `${conversation}/config-options`) {
			json = {
				options: [
					select("model", "Model", "model", "copper", [{ value: "copper", name: "Copper Reasoning" }]),
					select("effort", "Effort", "thought_level", "high", [{ value: "high", name: "High" }]),
					select("mode", "Mode", "mode", "bypassPermissions", [
						{ value: "default", name: "Manual", permissionMode: "default" },
						{ value: "bypassPermissions", name: "Bypass permissions", permissionMode: "bypass-permissions" },
					]),
				],
			};
		} else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			json = {
				conversationId: "conversation-lantern",
				sessionId,
				harness: "claude-code",
				mode: "chat",
				controller: "ready",
				capabilities: ["config_options", "interrupt"],
				latestSequence: 1,
				oldestSequence: 1,
				hasMoreBefore: false,
				turns: [{ id: "turn-1", state: "completed", providerTurnId: "turn-1", requestedAt: at, startedAt: at, completedAt: at }],
				messages: [{ kind: "message", id: "m-1", turnId: "turn-1", sequence: 1, revision: 0, role: "user", origin: "human", text: record.goal, streaming: false, createdAt: at, content: [] }],
				activities: [],
				settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
	const footer = page.locator("[data-composer-footer]");
	await expect(footer.getByRole("button", { name: "Mode", exact: true })).toBeVisible();
	if (look) await expect(footer.getByRole("button", { name: look, exact: true })).toBeVisible();
	return footer;
}

/** The line each control of the button row stands on, counted from the bottom, and how much of the access label shows. */
const row = (page: Page) => page.locator("[data-composer-footer]").evaluate((footer) => {
	const form = footer.closest("form")!.getBoundingClientRect();
	const mode = footer.querySelector('[aria-label="Mode"]')!;
	const swarm = footer.querySelector("[data-swarm-entry]");
	const send = footer.querySelector('[aria-label="Send message"]')!;
	const label = mode.querySelector(".composer-word > span")!;
	const line = (control: Element) => Math.round((send.getBoundingClientRect().bottom - control.getBoundingClientRect().bottom) / 28);
	return {
		label: label.scrollWidth <= label.clientWidth ? "whole" : label.clientWidth >= 40 ? "readable" : "lost",
		mode: line(mode),
		...(swarm ? { swarm: line(swarm), apart: swarm.getBoundingClientRect().right <= mode.getBoundingClientRect().left } : {}),
		inside: [...footer.querySelectorAll("button")].every((control) => control.getBoundingClientRect().left >= form.left && control.getBoundingClientRect().right <= form.right),
	};
});

for (const look of ["View swarm", "View result", "Swarm needs you"] as const) {
	test(`"${look}" takes a second line with the access label, which stays whole @P1`, async ({ page }) => {
		await openChat(page, 480, look);
		await expect.poll(() => row(page)).toEqual({ label: "whole", mode: 1, swarm: 1, apart: true, inside: true });
	});

	test(`"${look}" shares the one line where there is room @P1`, async ({ page }) => {
		await openChat(page, 760, look);
		await expect.poll(() => row(page)).toEqual({ label: "whole", mode: 0, swarm: 0, apart: true, inside: true });
	});
}

// The longest label does not fit whole here, not even on its own line with the button.
for (const look of ["View swarm", "View result"] as const) {
	test(`"${look}" leaves enough of the access label to read at 390px @P1`, async ({ page }) => {
		await openChat(page, 390, look);
		await expect.poll(() => row(page)).toEqual({ label: "readable", mode: 1, swarm: 1, apart: true, inside: true });
	});
}

test("a chat without a swarm keeps its one line at 390px @P1", async ({ page }) => {
	await openChat(page, 390);
	await expect.poll(() => row(page)).toEqual({ label: "readable", mode: 0, inside: true });
});
