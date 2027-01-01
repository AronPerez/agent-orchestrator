import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const first = "lantern-kite-upload";
const second = "lantern-kite-search";
const at = "2026-03-04T10:00:00Z";
const replies: Record<string, string> = {
	[first]: "The upload page now shows how far each file has come.",
	[second]: "Search now finds a file by part of its name.",
};
const previewUrl = "http://localhost:5173/";

type Tab = { id: string; url: string; title: string; active: boolean };
declare global {
	interface Window { __openOwnTab?: (sessionId: string) => void }
}

/** The app with two sessions and a browser that answers as the app's own does: a preview with no tab open gets one, and its clear takes that tab along. */
async function openApp(page: Page, width: number, theme: "light" | "dark" = "dark") {
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript((theme) => {
		localStorage.setItem("ao.activeTime.v1", "0");
		localStorage.setItem("ao.theme", theme);
	}, theme);
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [
			{ id: first, provider: "claude-code", title: "Show upload progress", mode: "chat" },
			{ id: second, provider: "claude-code", title: "Search by file name", mode: "chat" },
		],
	});
	await page.addInitScript(() => {
		const browser = window.ao!.browser;
		const listeners = new Set<(state: never) => void>();
		const views = new Map<string, { tabs: Tab[]; previewTab?: string; opened: number }>();
		const view = (viewId: string) => {
			const known = views.get(viewId) ?? { tabs: [], opened: 0 };
			views.set(viewId, known);
			return known;
		};
		const nav = (viewId: string) => {
			const tab = view(viewId).tabs.find(({ active }) => active);
			return { viewId, url: tab?.url ?? "", title: tab?.title ?? "", canGoBack: false, canGoForward: false, isLoading: false };
		};
		const tabs = (viewId: string) => ({ viewId, activeTabId: view(viewId).tabs.find(({ active }) => active)?.id ?? "", tabs: view(viewId).tabs.map((tab) => ({ ...tab })) });
		const tell = (viewId: string, change: unknown) => listeners.forEach((listener) => listener({ ...tabs(viewId), change } as never));
		const open = (viewId: string, url: string, title: string) => {
			const known = view(viewId);
			const id = `t${(known.opened += 1)}`;
			known.tabs = [...known.tabs.map((tab) => ({ ...tab, active: false })), { id, url, title, active: true }];
			tell(viewId, { kind: "opened", tabId: id });
			return id;
		};
		browser.ensure = async (sessionId) => nav(`preview:${sessionId}`);
		browser.getTabs = async (viewId) => tabs(viewId);
		browser.onTabsState = (listener) => {
			listeners.add(listener as never);
			return () => listeners.delete(listener as never);
		};
		browser.selectTab = async ({ viewId, tabId }) => {
			view(viewId).tabs = view(viewId).tabs.map((tab) => ({ ...tab, active: tab.id === tabId }));
			return tabs(viewId);
		};
		browser.navigate = async ({ viewId, url }) => {
			if (!view(viewId).tabs.length) view(viewId).previewTab = open(viewId, url, "Upload a file");
			return nav(viewId);
		};
		browser.clear = async (viewId) => {
			// The app answers one call after the other.
			await new Promise((resolve) => setTimeout(resolve));
			const known = view(viewId);
			const cleared = known.tabs.find(({ id }) => id === known.previewTab);
			if (cleared) {
				known.tabs = known.tabs.filter((tab) => tab !== cleared);
				if (cleared.active && known.tabs.length) known.tabs[known.tabs.length - 1]!.active = true;
				tell(viewId, { kind: "preview-cleared", tabId: cleared.id, tab: cleared });
			}
			return nav(viewId);
		};
		window.__openOwnTab = (sessionId) => void open(`preview:${sessionId}`, "https://example.com/", "My page");
	});
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const session = /^\/api\/v1\/sessions\/([^/]+)\/conversation/.exec(pathname)?.[1];
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: {} } };
		else if (pathname === `/api/v1/projects/${projectId}/overlaps`) json = { projectId, overlaps: [], truncatedSessionIds: [], unresolvedBaseSessionIds: [], unavailableSessionIds: [] };
		else if (pathname === "/api/v1/settings") json = { defaultSessionMode: "chat", chatHarnesses: ["claude-code"] };
		else if (pathname.endsWith("/conversation/config-options")) json = { options: [] };
		else if (pathname.endsWith("/conversation/models")) json = { models: [], selected: {} };
		else if (pathname.endsWith("/conversation/skills")) json = { skills: [] };
		else if (session && pathname.endsWith("/conversation")) {
			const message = { kind: "message", turnId: "turn-1", revision: 0, streaming: false, createdAt: at, content: [] };
			json = {
				conversationId: `conversation-${session}`,
				sessionId: session,
				harness: "claude-code",
				mode: "chat",
				controller: "ready",
				capabilities: ["interrupt"],
				latestSequence: 2,
				oldestSequence: 1,
				hasMoreBefore: false,
				turns: [{ id: "turn-1", state: "completed", providerTurnId: "turn-1", requestedAt: at, startedAt: at, completedAt: at }],
				messages: [
					{ ...message, id: "m-1", sequence: 1, role: "user", origin: "human", text: "Please go on." },
					{ ...message, id: "m-2", sequence: 2, role: "assistant", origin: "agent", text: replies[session] },
				],
				activities: [],
				settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await visit(page, first);
}

async function visit(page: Page, session: string) {
	await page.goto(`/#/projects/${projectId}/sessions/${session}`);
	await expect(page.getByText(replies[session]!)).toBeInViewport();
}

const setPreview = (page: Page, url: string) => page.evaluate(({ id, url }) => window.__aoFakeAgent!.setPreview(id, url), { id: first, url });
const tabRow = (page: Page) => page.getByTestId("panel-inspector").locator(".session-inspector__tablist");
const openPanel = (page: Page) => page.getByRole("button", { name: "Open inspector panel" }).click();

for (const theme of ["dark", "light"] as const) {
	test(`@P1 a preview cleared while the person is in another session leaves no empty Browser tab (${theme})`, async ({ page }) => {
		await openApp(page, 1280, theme);
		await setPreview(page, previewUrl);
		await expect(tabRow(page).getByRole("tab", { name: "Upload a file" })).toHaveAttribute("aria-selected", "true");

		await visit(page, second);
		await setPreview(page, "");
		await visit(page, first);

		await expect(tabRow(page).getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
		await expect(tabRow(page).getByRole("tab")).toHaveCount(1);
	});
}

test("@P1 in a narrow window the cleared preview's tab is gone and the closed panel stays closed", async ({ page }) => {
	await openApp(page, 390);
	await setPreview(page, previewUrl);
	await openPanel(page);
	await expect(tabRow(page).getByRole("tab", { name: "Upload a file" })).toHaveAttribute("aria-selected", "true");
	await page.getByRole("button", { name: "Close inspector panel" }).click();

	await visit(page, second);
	await setPreview(page, "");
	await visit(page, first);

	await expect(page.getByRole("button", { name: "Open inspector panel" })).toBeVisible();
	await openPanel(page);
	await expect(tabRow(page).getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
	await expect(tabRow(page).getByRole("tab")).toHaveCount(1);
});

test("@P1 clearing a focused preview moves focus to the selected inspector tab", async ({ page }) => {
	await openApp(page, 1280);
	await setPreview(page, previewUrl);
	const preview = tabRow(page).getByRole("tab", { name: "Upload a file" });
	await preview.focus();
	await expect(preview).toBeFocused();
	await setPreview(page, "");
	await expect(tabRow(page).getByRole("tab", { name: "Summary" })).toBeFocused();
});

test("@P1 a held preview clears back to Files in a narrow window", async ({ page }) => {
	await openApp(page, 390);
	await openPanel(page);
	await page.getByTestId("inspector-add-tab").click();
	await page.getByTestId("inspector-launcher-item-files").click();
	await expect(tabRow(page).getByRole("tab", { name: "Files" })).toHaveAttribute("aria-selected", "true");
	await page.getByRole("button", { name: "Close inspector panel" }).click();

	await setPreview(page, previewUrl);
	await expect(page.getByTestId("inspector-unseen-indicator")).toBeVisible();
	await setPreview(page, "");
	await expect(page.getByTestId("inspector-unseen-indicator")).toHaveCount(0);
	await openPanel(page);
	await expect(tabRow(page).getByRole("tab", { name: "Files" })).toHaveAttribute("aria-selected", "true");
});

test("@P1 the person's own tab stays, and stays selected, when the preview behind it is cleared", async ({ page }) => {
	await openApp(page, 1280);
	await setPreview(page, previewUrl);
	await expect(tabRow(page).getByRole("tab", { name: "Upload a file" })).toBeVisible();
	await page.evaluate((id) => window.__openOwnTab!(id), first);
	const own = tabRow(page).getByRole("tab", { name: "My page" });
	await expect(own).toHaveAttribute("aria-selected", "true");

	await setPreview(page, "");

	await expect(tabRow(page).getByRole("tab", { name: "Upload a file" })).toHaveCount(0);
	await expect(own).toHaveAttribute("aria-selected", "true");
});

test("@P1 Summary opens, not the person's other tab, when the selected preview is cleared", async ({ page }) => {
	await openApp(page, 1280);
	await setPreview(page, previewUrl);
	const preview = tabRow(page).getByRole("tab", { name: "Upload a file" });
	await expect(preview).toBeVisible();
	await page.evaluate((id) => window.__openOwnTab!(id), first);
	const own = tabRow(page).getByRole("tab", { name: "My page" });
	await expect(own).toHaveAttribute("aria-selected", "true");
	await preview.click();
	await expect(preview).toHaveAttribute("aria-selected", "true");

	await setPreview(page, "");

	await expect(preview).toHaveCount(0);
	await expect(tabRow(page).getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
	await expect(own).toHaveAttribute("aria-selected", "false");
});

test("@P1 a cleared preview that filled the window leaves no empty Browser over the chat", async ({ page }) => {
	await openApp(page, 1280);
	await setPreview(page, previewUrl);
	await expect(tabRow(page).getByRole("tab", { name: "Upload a file" })).toBeVisible();
	await page.getByRole("button", { name: "Maximize" }).click();
	const fullWindow = page.getByTestId("browser-popout-topbar");
	await expect(fullWindow).toBeVisible();
	await page.getByTestId("browser-toolbar").getByRole("button", { name: "Return to panel" }).focus();

	await setPreview(page, "");

	await expect(fullWindow).toHaveCount(0);
	await expect(page.getByText(replies[first]!)).toBeInViewport();
	await expect(tabRow(page).getByRole("tab", { name: "Summary" })).toBeFocused();
});
