import { expect, test, type Locator, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";
import { installFakeTerminalMux } from "./support/fake-terminal-mux";
import { windowDragRanges } from "./support/window-drag";

// The Mac app: the session's tab row is the window's title bar, and macOS draws
// the window buttons over its start.
test.use({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Electron/44.0.0 Safari/537.36" });

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const title = "Show upload progress";
const at = "2026-03-04T10:00:00Z";
/** A chat draws its own tab row; a terminal session's row is the center pane's. */
const modes = ["chat", "tui"] as const;

const row = (page: Page) => page.getByTestId("session-topbar-host").locator("[data-tab-scroll-region]");
const sessionTab = (page: Page) => row(page).getByRole("tab", { name: new RegExp(`^${title}`) });
const artifactsTab = (page: Page) => row(page).getByRole("tab", { name: "Artifacts" });

/** Whether the row shows a drawn tab's whole width, or as much of it as fits. The space around it does not count. */
const shown = (tab: Locator) => tab.evaluate((element) => {
	const box = element.closest("[data-terminal-tab-frame]")!.getBoundingClientRect();
	const view = element.closest("[data-tab-scroll-region]")!.getBoundingClientRect();
	return Math.round(Math.min(box.right, view.right) - Math.max(box.left, view.left)) >= Math.floor(Math.min(box.width, view.width));
});

/** Waits until the row has stopped scrolling: a glide would still show the tab as it starts. */
const settled = (page: Page) => row(page).evaluate((strip) => new Promise<void>((resolve) => {
	let left = strip.scrollLeft;
	let still = 0;
	const step = () => {
		still = strip.scrollLeft === left ? still + 1 : 0;
		left = strip.scrollLeft;
		if (still >= 20) resolve();
		else requestAnimationFrame(step);
	};
	requestAnimationFrame(step);
}));

async function openSession(page: Page, mode: (typeof modes)[number], width: number, zoom = 1) {
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript(() => {
		Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: "macOS" }), configurable: true });
	});
	await installFakeAgent(page, {
		platform: "MacIntel",
		projectId,
		projectName: projectId,
		workers: [{ id: sessionId, provider: "claude-code", title, mode }],
	});
	await page.addInitScript((factor) => {
		window.ao!.window.getZoomFactor = async () => factor;
	}, zoom);
	await installFakeTerminalMux(page, { [`${sessionId}/terminal_0`]: "Lantern terminal ready" });
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${sessionId}/conversation`;
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: {} } };
		else if (pathname === `${conversation}/config-options`) json = { options: [] };
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			json = {
				conversationId: "conversation-lantern", sessionId, harness: "claude-code", mode: "chat", controller: "ready",
				latestSequence: 0, oldestSequence: 0, hasMoreBefore: false, turns: [], messages: [], activities: [], settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
	await expect(sessionTab(page)).toBeVisible();
	await expect.poll(() => page.evaluate(() => document.documentElement.style.getPropertyValue("--ao-window-zoom"))).toBe(String(zoom));
}

/** The deliverables the agent has registered: the session's next reading lists them. */
const setFiles = (page: Page, names: string[]) => page.evaluate(({ id, names, updatedAt }) => {
	const agent = window.__aoFakeAgent!;
	const read = agent.snapshot;
	agent.snapshot = () => {
		const workspaces = read() as { sessions: { id: string; artifactFiles?: unknown[] }[] }[];
		for (const session of workspaces.flatMap((workspace) => workspace.sessions)) {
			if (session.id === id) session.artifactFiles = names.map((name) => ({ id: name, kind: "file", name, path: name, size: 2048, updatedAt, registered: true }));
		}
		return workspaces;
	};
	agent.setStatus(id, "working");
}, { id: sessionId, names, updatedAt: at });

/** What dragging Artifacts out of the panel does: its tab opens beside the session's, in front. */
const dockArtifacts = (page: Page) => page.evaluate(async (id) => {
	const [store, tabs] = ["/src/renderer/stores/ui-store.ts", "/src/renderer/lib/pr-tabs.ts"];
	const { useUiStore } = await import(/* @vite-ignore */ store);
	const { openPRTab } = await import(/* @vite-ignore */ tabs);
	useUiStore.getState().closeInspectorTab(id, "artifacts");
	openPRTab(id, "panel:artifacts");
}, sessionId);

/** The pull request smoke run takes only @P0: one case of each behaviour. */
const priority = (smoke: boolean) => (smoke ? "@P0" : "@P1");

/** Phone-width layouts. The app's window is at least 960px wide, so there they come from View zoom. */
const narrow = [{ width: 390, zoom: 1 }, { width: 700, zoom: 1 }, { width: 640, zoom: 1.5 }, { width: 480, zoom: 2 }];
/** The width macOS keeps for the window buttons, whatever the zoom. */
const WINDOW_BUTTONS = 84;

test("browser address stays focused when a background panel tab closes @T0", async ({ page }) => {
	await openSession(page, "chat", 1400);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await page.getByTestId("inspector-add-tab").click();
	await page.getByTestId("inspector-launcher-item-browser").click();
	const address = page.getByRole("textbox", { name: "Browser URL" });
	await address.fill("https://example.test/unsent");
	await page.getByRole("tab", { name: "Summary" }).hover();
	await page.getByRole("button", { name: "Close Summary" }).click();
	await expect(address).toBeFocused();
	await expect(address).toHaveValue("https://example.test/unsent");
});

test("side panel tab closing keeps keyboard focus and tabs remain draggable @T0", async ({ page }) => {
	await openSession(page, "chat", 1400);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await page.getByTestId("inspector-add-tab").click();
	await page.getByTestId("inspector-launcher-item-files").click();
	const message = page.getByRole("combobox", { name: "Message the agent" });
	await message.click();
	await page.getByRole("button", { name: "Close Files" }).click();
	await page.keyboard.type("x");
	await expect(message).toBeFocused();
	await expect(message).toContainText("x");
	await page.getByTestId("inspector-add-tab").click();
	await page.getByTestId("inspector-launcher-item-files").click();
	await page.getByTestId("inspector-add-tab").click();
	await page.getByTestId("inspector-launcher-item-reviews").click();
	const files = page.getByRole("tab", { name: "Files" });
	const summary = page.getByRole("tab", { name: "Summary" });
	const source = (await files.boundingBox())!;
	const target = (await summary.boundingBox())!;
	await page.mouse.move(source.x + source.width / 2, source.y + source.height / 2);
	await page.mouse.down();
	await page.mouse.move(target.x + 2, target.y + target.height / 2, { steps: 10 });
	await page.mouse.up();
	await expect.poll(() => page.locator('[data-tab-dock-strip="sidebar"] [role="tab"]').allTextContents()).toEqual(["Files", "Summary", "Reviews"]);
	await page.getByRole("button", { name: "Close Reviews" }).focus();
	await page.keyboard.press("Enter");
	await expect(summary).toBeFocused();
	await page.keyboard.press("ArrowLeft");
	await expect(files).toBeFocused();
});

/** No visible part of a tab lies in the window's drag area, and the title bar around the tabs still does. */
async function expectTabsTakePresses(page: Page, strip: Locator, zoom: number) {
	const view = (await strip.boundingBox())!;
	const tabs = await strip.locator("[data-terminal-tab-key], [data-terminal-tab-frame]").evaluateAll((all) => all.map((tab) => {
		const box = tab.getBoundingClientRect();
		return { left: box.left, right: box.right, region: getComputedStyle(tab.querySelector('[role="tab"]')!).getPropertyValue("app-region") };
	}));
	expect(tabs.length).toBeGreaterThan(1);
	expect(new Set(tabs.map((tab) => tab.region))).toEqual(new Set(["no-drag"]));
	// A scrolled row has tabs past its start: only what it shows counts.
	const first = Math.max(view.x, Math.min(...tabs.map((tab) => tab.left)));
	expect(first * zoom, "the tabs start after the window buttons").toBeGreaterThanOrEqual(WINDOW_BUTTONS);
	for (const y of [4, view.y + view.height / 2, view.y + view.height - 10]) {
		const drags = await windowDragRanges(page, y);
		const covered = tabs.flatMap((tab) => drags
			.map(([from, to]) => [Math.max(from, tab.left, view.x), Math.min(to, tab.right, view.x + view.width)])
			.filter(([from, to]) => to - from > 1));
		expect(covered, `tabs in the drag area at y=${y}`).toEqual([]);
		// The corner around the window buttons drags at every height.
		expect(drags[0][0], `drag area at y=${y}`).toBe(0);
		expect(drags[0][1] * zoom, `drag area at y=${y}`).toBeGreaterThanOrEqual(WINDOW_BUTTONS - 1);
	}
}

for (const mode of modes) {
	// 390px cuts the session's own tab short; at 520px it fits and the next one does not.
	for (const width of [390, 520]) {
		test(`${priority(width === 520)} the ${mode} session's tab stays in view when a tab comes back behind it at ${width}px`, async ({ page }) => {
			await openSession(page, mode, width);
			await setFiles(page, ["upload-times.csv"]);
			const dot = page.getByTestId("inspector-unseen-indicator");
			const panel = page.getByTestId("panel-inspector");
			await expect(dot).toBeVisible();
			// Seen once in the panel, the file no longer waits there.
			await page.getByRole("button", { name: "Open inspector panel" }).click();
			await expect(panel.getByRole("button", { name: "Upload times", exact: true })).toBeVisible();
			await page.getByRole("button", { name: "Close inspector panel" }).click();
			await dockArtifacts(page);

			// A tab the person opens comes to the front, and the row scrolls to it.
			await expect(artifactsTab(page)).toHaveAttribute("aria-selected", "true");
			await settled(page);
			expect(await shown(artifactsTab(page))).toBe(true);

			await sessionTab(page).evaluate((tab: HTMLElement) => tab.click());
			await expect(sessionTab(page)).toHaveAttribute("aria-selected", "true");
			await setFiles(page, ["upload-times.csv", "slow-uploads.csv"]);
			await expect(dot).toBeVisible();
			await expect(artifactsTab(page)).toHaveCount(0);

			// The agent removes its file: the tab comes back by itself, behind the session's.
			await setFiles(page, ["upload-times.csv"]);
			await expect(artifactsTab(page)).toHaveAttribute("aria-selected", "false");
			await settled(page);
			expect(await shown(sessionTab(page))).toBe(true);
		});
	}

	for (const { width, zoom } of [...narrow, { width: 768, zoom: 1.25 }, { width: 1280, zoom: 1 }]) {
		test(`every visible part of the ${mode} tab row takes a press at ${width}px and ${zoom * 100}% zoom, and the window still drags ${priority(zoom === 1.5)}`, async ({ page }) => {
			await openSession(page, mode, width, zoom);
			// Over an open sidebar the drag strip never meets the row, so close it in a wide window.
			if (width >= 768) await page.locator('[data-slot="titlebar-nav"]').getByRole("button", { name: "Collapse sidebar", exact: true }).click();
			await setFiles(page, ["upload-times.csv"]);
			await dockArtifacts(page);
			await expect(artifactsTab(page)).toHaveAttribute("aria-selected", "true");
			await settled(page);
			await expectTabsTakePresses(page, row(page), zoom);

			// The browser agrees at the row's very start.
			await row(page).evaluate((element) => element.scrollTo({ left: 0, behavior: "instant" }));
			const strip = (await row(page).boundingBox())!;
			await page.mouse.click(strip.x + 6, strip.y + strip.height / 2);
			await expect(sessionTab(page)).toHaveAttribute("aria-selected", "true");
		});
	}
}

for (const { width, zoom } of [...narrow, { width: 767, zoom: 1.25 }]) {
	test(`every tab of a side panel that fills the window takes a press at ${width}px and ${zoom * 100}% zoom, and the window still drags ${priority(zoom === 1.5)}`, async ({ page }) => {
		await openSession(page, "chat", width, zoom);
		await setFiles(page, ["upload-times.csv"]);
		await expect(page.getByTestId("inspector-unseen-indicator")).toBeVisible();
		await page.getByRole("button", { name: "Open inspector panel" }).click();
		const tabs = page.getByTestId("panel-inspector").locator(".session-inspector__tablist");
		await expect(tabs.getByRole("tab", { name: "Artifacts" })).toHaveAttribute("aria-selected", "true");
		await expect(page.locator("html")).toHaveAttribute("data-inspector-fills", "window-buttons");
		await expectTabsTakePresses(page, tabs, zoom);
	});
}
