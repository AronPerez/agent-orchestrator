import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { waitingCalls } from "./support/decisions-queue";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";

type SwarmLook = "View swarm" | "View result" | "Swarm needs you";

async function openChat(page: Page, width: number, look?: SwarmLook, planMode = false) {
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
				settings: { planMode },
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

/**
 * The line each control of the button row stands on, counted from the bottom, and how much shows
 * of the access label and of the swarm button's words.
 */
const row = (page: Page) => page.locator("[data-composer-footer]").evaluate((footer) => {
	const form = footer.closest("form")!.getBoundingClientRect();
	const mode = footer.querySelector('[aria-label="Mode"]')!;
	const swarm = footer.querySelector("[data-swarm-entry]");
	const send = footer.querySelector('[aria-label="Send message"]')!;
	const line = (control: Element) => Math.round((send.getBoundingClientRect().bottom - control.getBoundingClientRect().bottom) / 28);
	const shows = (words: Element) => words.scrollWidth <= words.clientWidth ? "whole" : words.clientWidth >= 38 ? "readable" : "lost";
	return {
		label: shows(mode.querySelector(".composer-word > span")!),
		mode: line(mode),
		...(swarm ? { button: shows(swarm.querySelector(".truncate")!), swarm: line(swarm), apart: swarm.getBoundingClientRect().right <= mode.getBoundingClientRect().left } : {}),
		inside: [...footer.querySelectorAll("button")].every((control) => control.getBoundingClientRect().left >= form.left && control.getBoundingClientRect().right <= form.right)
			&& mode.getBoundingClientRect().right <= footer.querySelector('[aria-label="Send message controls"]')!.getBoundingClientRect().left,
	};
});

for (const look of ["View swarm", "View result", "Swarm needs you"] as const) {
	test(`"${look}" takes a second line with the access label, both whole @P1`, async ({ page }) => {
		await openChat(page, 480, look);
		await expect.poll(() => row(page)).toEqual({ label: "whole", mode: 1, button: "whole", swarm: 1, apart: true, inside: true });
	});

	test(`"${look}" shares the one line where there is room @P1`, async ({ page }) => {
		await openChat(page, 760, look);
		await expect.poll(() => row(page)).toEqual({ label: "whole", mode: 0, button: "whole", swarm: 0, apart: true, inside: true });
	});

	// The access label is English in every language; the button's words are not, and can be far longer.
	test(`"${look}" and the access label both stay readable at 390px in every language @P1`, async ({ page }) => {
		const footer = await openChat(page, 390, look);
		const button = footer.locator("[data-swarm-entry]");
		for (const locale of ["en", "de", "es", "fr", "ja", "ko", "pt-BR", "ru", "tr", "zh-CN"]) {
			await page.evaluate(async (locale) => {
				const load = new Function("return import('/src/renderer/i18n/instance.ts')") as () => Promise<{ appI18n: { changeLanguage: (locale: string) => Promise<unknown> } }>;
				await (await load()).appI18n.changeLanguage(locale);
			}, locale);
			if (locale !== "en") await expect(button).not.toHaveText(look);
			await expect.poll(() => row(page), { message: locale }).toEqual({ label: "readable", mode: 1, button: expect.stringMatching(/whole|readable/), swarm: 1, apart: true, inside: true });
			// What was cut is still there to hover and to hear.
			await expect(button).toHaveAttribute("title", (await button.textContent())!);
			await expect(footer.getByRole("button", { name: "Mode", exact: true })).toHaveAttribute("title", "Mode: Bypass permissions");
		}
	});
}

// Where even the shortened pieces do not fit side by side, they take one more line.
for (const { width, planMode, lines } of [
	{ width: 390, planMode: true, lines: { swarm: 2, mode: 2 } },
	{ width: 320, planMode: false, lines: { swarm: 2, mode: 1 } },
	{ width: 320, planMode: true, lines: { swarm: 3, mode: 2 } },
]) {
	test(`the swarm button keeps its words at ${width}px${planMode ? " in Plan mode" : ""} @P1`, async ({ page }) => {
		const footer = await openChat(page, width, "Swarm needs you", planMode);
		await expect(footer.getByRole("button", { name: /^Plan/ })).toHaveCount(planMode ? 1 : 0);
		await expect.poll(() => row(page)).toMatchObject({ ...lines, label: "readable", button: expect.stringMatching(/whole|readable/), inside: true });
	});
}

test("a chat without a swarm keeps its one line at 390px @P1", async ({ page }) => {
	await openChat(page, 390);
	await expect.poll(() => row(page)).toEqual({ label: "readable", mode: 0, inside: true });
});
