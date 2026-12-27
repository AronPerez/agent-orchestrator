import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";

async function openNarrowChat(page: Page, { sidebar, running, planMode, sideChat }: { sidebar: number; running?: boolean; planMode?: boolean; sideChat?: boolean }) {
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width: 960, height: 640 });
	await page.addInitScript((width) => {
		localStorage.setItem("ao-sidebar-w", String(width));
		localStorage.setItem("ao.activeTime.v1", "0");
	}, sidebar);
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [{ id: sessionId, provider: "claude-code", title: "Retry the upload client", mode: "chat" }] });
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${sessionId}/conversation`;
		const select = (id: string, name: string, category: string, currentValue: string, choices: object[]) => ({ id, name, category, type: "select", currentValue, choices });
		const turn = (id: string, state: string) => ({ id, state, providerTurnId: id, requestedAt: at, startedAt: at, completedAt: state === "completed" ? at : undefined });
		const message = (turnId: string, sequence: number, text: string) => ({ kind: "message", id: `m-${sequence}`, turnId, sequence, revision: 0, role: "user", origin: "human", text, streaming: false, createdAt: at, content: [] });
		let json: unknown = { status: "ok" };
		const side = { id: "side-1", sessionId, mainConversationId: "conversation-lantern", contextMode: "native", createdAt: at, updatedAt: at, label: "Side", state: "ready", hasWork: false, model: "copper", effort: "xhigh" };
		if (pathname === `${conversation}/side-chats`) return route.fulfill({ json: { sides: [side] } });
		if (pathname === `${conversation}/side-chats/side-1`) return route.fulfill({ json: { snapshot: { side, turns: [], messages: [], activities: [], latestSequence: 0, oldestSequence: 0, hasMoreBefore: false } } });
		if (pathname.endsWith("/draft")) return route.fulfill({ json: { contentJson: "" } });
		if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: { worker: { agent: "claude-code" } } } };
		else if (pathname === `${conversation}/config-options`) {
			json = {
				options: [
					select("model", "Model", "model", "copper", [{ value: "copper", name: "Copper Reasoning Preview (long context)" }]),
					select("effort", "Effort", "thought_level", "xhigh", [{ value: "xhigh", name: "Xhigh" }]),
					select("mode", "Mode", "mode", "bypassPermissions", [
						{ value: "default", name: "Manual", permissionMode: "default" },
						{ value: "bypassPermissions", name: "Bypass permissions", permissionMode: "bypass-permissions" },
					]),
				],
			};
		}
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			json = {
				conversationId: "conversation-lantern",
				sessionId,
				harness: "claude-code",
				mode: "chat",
				controller: running ? "busy" : "ready",
				capabilities: ["config_options", "interrupt"],
				latestSequence: 2,
				oldestSequence: 1,
				hasMoreBefore: false,
				turns: running ? [turn("t-0", "completed"), turn("t-1", "running"), turn("t-2", "queued")] : [turn("t-0", "completed")],
				messages: [message("t-0", 1, "Add a retry to the upload client"), ...(running ? [message("t-2", 2, "Then document the backoff")] : [])],
				activities: [],
				settings: planMode ? { planMode: true } : {},
				usage: { cachedTokens: 0, contextUsed: 64000, contextWindow: 200000, inputTokens: 60000, outputTokens: 4000, totalTokens: 64000 },
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(page.getByRole("button", { name: "Mode", exact: true })).toBeVisible({ timeout: 15_000 });
	if (sideChat) {
		await page.getByTestId("panel-inspector").getByRole("tab", { name: "Side", exact: true }).click();
		const editor = page.getByRole("combobox", { name: "Side chat question", exact: true });
		await expect(editor).toBeVisible();
		await editor.fill("Compare the retry options");
		const inset = await editor.evaluate((element) => {
			const form = element.closest("form")!;
			return document.querySelector('[data-testid="panel-inspector"]')!.getBoundingClientRect().width - form.getBoundingClientRect().width;
		});
		await page.getByTestId("panel-inspector").evaluate((element, width) => element.style.setProperty("--ao-inspector-w", `${width}px`), 207 + inset);
	}
}

/** What the chat box's button row paints on top of what, and where Send sits in it. */
function footer(page: Page, sideChat = false) {
	return page.evaluate((sideChat) => {
		const root = sideChat ? document.querySelector('[aria-label="Side chat question"]')!.closest("form")! : document;
		const tools = root.querySelector('[role="group"][aria-label="Message tools"]')!;
		const form = tools.closest("form")!.getBoundingClientRect();
		const selector = 'button, [role="progressbar"]';
		const controls = Array.from(tools.parentElement!.querySelectorAll(selector)).map((control) => {
			const own = control.getBoundingClientRect();
			const box = { name: control.getAttribute("aria-label") ?? control.textContent ?? "", left: own.left, right: own.right, top: own.top, bottom: own.bottom };
			const text = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
			while (text.nextNode()) {
				const range = document.createRange();
				range.selectNodeContents(text.currentNode);
				let { left, right } = range.getBoundingClientRect();
				for (let parent = text.currentNode.parentElement!; parent !== control; parent = parent.parentElement!) {
					if (getComputedStyle(parent).overflowX === "visible") continue;
					left = Math.max(left, parent.getBoundingClientRect().left);
					right = Math.min(right, parent.getBoundingClientRect().right);
				}
				if (right > left) Object.assign(box, { left: Math.min(box.left, left), right: Math.max(box.right, right) });
			}
			return box;
		});
		const collisions = controls.flatMap((a, i) =>
			controls.slice(i + 1)
				.filter((b) => Math.min(a.right, b.right) - Math.max(a.left, b.left) > 0.5 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 0.5)
				.map((b) => `${a.name} x ${b.name}`));
		const outside = controls.filter((control) => control.right > form.right + 0.5 || control.left < form.left - 0.5).map((control) => control.name);
		const send = controls.at(-1)!;
		return { width: Math.round(form.width), collisions, outside, send: { name: send.name, fromRight: Math.round(form.right - send.right), fromBottom: Math.round(form.bottom - send.bottom), width: Math.round(send.right - send.left) } };
	}, sideChat);
}

// Maximums, not exact widths: the Linux shell starts the chat 8px further right than the macOS one.
const cases = [
	{ name: "at the smallest window", sidebar: 240, maxWidth: 380 },
	{ name: "at a middle pane width", sidebar: 340, maxWidth: 280 },
	{ name: "with the widest sidebar", sidebar: 420, maxWidth: 210 },
	{ name: "with a running turn and a queued message", sidebar: 420, maxWidth: 210, running: true },
	{ name: "in plan mode", sidebar: 420, maxWidth: 210, planMode: true },
	{ name: "in a side chat", sidebar: 420, maxWidth: 210, planMode: true, sideChat: true },
];

for (const narrow of cases) {
	test(`chat box controls stay apart ${narrow.name} @T0`, async ({ page }) => {
		await openNarrowChat(page, narrow);
		await expect.poll(async () => (await footer(page, "sideChat" in narrow && narrow.sideChat)).width).toBeLessThanOrEqual(narrow.maxWidth);
		if (narrow.maxWidth === 380) {
			await expect(page.getByRole("button", { name: "Mode", exact: true }).locator(".composer-word")).toBeVisible();
			await expect(page.locator("[data-composer-footer] .composer-effort")).toBeVisible();
		}
		const sideChat = "sideChat" in narrow && narrow.sideChat;
		if (!narrow.running && !narrow.planMode && !sideChat) {
			await expect(page.locator("[data-placeholder-full]")).toBeVisible();
			await expect(page.locator("[data-placeholder-full]")).toContainText("/ for skills");
			await expect(page.locator("[data-placeholder-short]")).toBeHidden();
			await expect(page.getByRole("combobox", { name: "Message the agent", exact: true })).toHaveCSS("min-height", "56px");
		}
		if (narrow.running) {
			const hint = page.locator('[data-composer-placeholder] > [data-slot="composer-placeholder"]');
			await expect(hint).toHaveText("Next message you send will be queued");
			await expect(hint).not.toHaveCSS("white-space", "nowrap");
			await expect(hint).not.toHaveCSS("text-overflow", "ellipsis");
			expect(await hint.evaluate((node) => {
				const range = document.createRange();
				range.selectNodeContents(node);
				return range.getClientRects().length;
			})).toBeGreaterThan(1);
		}
		await expect.poll(() => footer(page, "sideChat" in narrow && narrow.sideChat)).toEqual({
			width: expect.any(Number),
			collisions: [],
			outside: [],
			send: { name: narrow.running ? "Stop turn" : "Send message", fromRight: 10, fromBottom: 10, width: 28 },
		});
	});
}
