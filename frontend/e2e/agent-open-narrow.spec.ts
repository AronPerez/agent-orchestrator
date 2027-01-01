import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";
const reply = "The upload page now shows how far each file has come.";
const orchestratorId = `${projectId}-orchestrator`;
const orchestratorPage = `/#/orchestrators/${projectId}`;

/** What the service answers with for the session's device, its canvas and its Computer use steps. */
type Service = { device: { lease: unknown; leases: unknown[] }; canvas: { revision: number; frames: unknown[]; comments: unknown[] }; canvasRead?: number; steps: unknown[] };

type CanvasStream = { _dispatch: (type: string) => void };
declare global {
	interface Window { __canvasStream?: CanvasStream }
}

async function openChat(page: Page, width: number, session = sessionId, path = `/#/projects/${projectId}/sessions/${session}`): Promise<Service> {
	const service: Service = { device: { lease: null, leases: [] }, canvas: { revision: 0, frames: [], comments: [] }, steps: [] };
	const ownPage = path === orchestratorPage;
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript(() => {
		localStorage.setItem("ao.activeTime.v1", "0");
		// Canvas is a Developer mode feature.
		localStorage.setItem("ao.developerMode", "true");
	});
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		identity: { name: "Lantern lead", color: "blue", nameSet: true, setUp: true },
		orchestrator: { mode: "chat", title: "Lantern lead" },
		workers: [{ id: sessionId, provider: "claude-code", title: "Show upload progress", mode: "chat" }],
	});
	// The fake bridge's event streams stay silent, so the canvas's own is kept to say that it changed.
	await page.addInitScript(() => {
		const Stream = window.EventSource;
		window.EventSource = class extends Stream {
			constructor(url: string | URL) {
				super(url);
				if (String(url).includes("/canvas/events")) window.__canvasStream = this as unknown as CanvasStream;
			}
		};
	});
	// Browser's tab takes the page's title, which the fake browser leaves empty.
	await page.addInitScript(() => {
		window.ao!.browser.getTabs = async (viewId) => ({ viewId, activeTabId: "t1", tabs: [{ id: "t1", url: "http://localhost:5173/", title: "Upload a file", active: true }] });
	});
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${session}/conversation`;
		const canvas = `/api/v1/sessions/${session}/canvas`;
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: {} } };
		else if (pathname === "/api/v1/devices") json = { enabled: true, platforms: [], devices: [] };
		else if (pathname === `/api/v1/sessions/${sessionId}/device`) json = service.device;
		else if (pathname === canvas) {
			json = service.canvas;
			service.canvasRead = service.canvas.revision;
		}
		else if (pathname.startsWith(`${canvas}/frames/`)) json = { html: "<h1>Upload a file</h1>", revision: 1 };
		else if (pathname === `/api/v1/computer-use/sessions/${session}/timeline`) json = { entries: service.steps };
		else if (pathname === "/api/v1/settings") json = { defaultSessionMode: "chat", chatHarnesses: ["claude-code"], canvas: true, computerUse: true, orchestratorMode: ownPage ? "v2" : "v1" };
		else if (pathname === `/api/v1/projects/${projectId}/orchestrator/ensure-chat`) json = { state: "ready", session: { id: orchestratorId } };
		else if (pathname === `/api/v1/projects/${projectId}/repos`) json = { repos: [{ name: "workspace", relativePath: ".", origin: "project", sourcePath: "/repos/lantern-kite" }] };
		else if (pathname === `/api/v1/projects/${projectId}/routines`) json = { routines: [] };
		else if (pathname === `${conversation}/config-options`) json = { options: [] };
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			const message = { kind: "message", turnId: "turn-1", revision: 0, streaming: false, createdAt: at, content: [] };
			json = {
				conversationId: "conversation-lantern",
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
					{ ...message, id: "m-1", sequence: 1, role: "user", origin: "human", text: "Show how far an upload has come." },
					{ ...message, id: "m-2", sequence: 2, role: "assistant", origin: "agent", text: reply },
				],
				activities: [],
				settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(path);
	await expect(page.getByText(reply)).toBeInViewport();
	await expect(page.getByRole("button", { name: ownPage ? "Orchestrator details" : "Open inspector panel" })).toBeVisible();
	return service;
}

const setPreview = (page: Page, url: string, session = sessionId) => page.evaluate(({ id, url }) => window.__aoFakeAgent!.setPreview(id, url), { id: session, url });
const openPreview = (page: Page) => setPreview(page, "http://localhost:5173/");

/** The deliverables the agent has registered: the session's next reading lists them, or cannot. */
const setFiles = (page: Page, names: string[] | "unreadable") => page.evaluate(({ id, names, updatedAt }) => {
	const agent = window.__aoFakeAgent!;
	const read = agent.snapshot;
	agent.snapshot = () => {
		const workspaces = read() as { sessions: { id: string; artifactFiles?: unknown[]; artifactFilesPending?: boolean }[] }[];
		for (const session of workspaces.flatMap((workspace) => workspace.sessions)) {
			if (session.id !== id) continue;
			session.artifactFilesPending = names === "unreadable";
			session.artifactFiles = names === "unreadable" ? undefined : names.map((name) => ({ id: name, kind: "file", name, path: name, size: 2048, updatedAt, registered: true }));
		}
		return workspaces;
	};
	agent.setStatus(id, "working");
}, { id: sessionId, names, updatedAt: at });
const addFile = (page: Page) => setFiles(page, ["upload-times.csv"]);

/** The canvas changed: the page's stream says so until the page has read it (one said during its first read is lost). */
async function setCanvas(page: Page, service: Service, frames: unknown[]) {
	await page.waitForFunction(() => window.__canvasStream !== undefined);
	service.canvas = { revision: service.canvas.revision + 1, frames, comments: [] };
	await expect.poll(async () => {
		await page.evaluate(() => window.__canvasStream!._dispatch("canvas_changed"));
		return service.canvasRead;
	}).toBe(service.canvas.revision);
}
const drawFrame = (page: Page, service: Service) => setCanvas(page, service, [{ id: "upload", title: "Upload page", revision: 1, updatedAt: new Date().toISOString(), x: 0, y: 0, width: 390, height: 520 }]);
const clearCanvas = (page: Page, service: Service) => setCanvas(page, service, []);
const useComputer = (service: Service) => {
	service.steps = [{ id: "s-1", at: new Date().toISOString(), tool: "click", arguments: { app: "Notes" }, ok: true, screenshots: [] }];
};
/** Longer than the page takes to read the device or the Computer use steps again. */
const nextRead = { timeout: 15_000 };

const kinds: { name: string; tab: string; open: (page: Page, service: Service) => Promise<unknown> }[] = [
	{ name: "a web preview", tab: "Upload a file", open: openPreview },
	{ name: "a new file", tab: "Artifacts", open: addFile },
	{
		name: "a device",
		tab: "Device",
		open: async (_page, { device }) => {
			const lease = { sessionId, provider: "local", reason: "", openedAt: new Date().toISOString(), agentDevice: { command: "", args: [] }, device: { id: "sim-1", name: "Phone 16", platform: "ios", booted: false } };
			Object.assign(device, { lease, leases: [lease] });
		},
	},
	{ name: "a first Canvas frame", tab: "Canvas", open: drawFrame },
	{ name: "Computer use", tab: "Computer use", open: async (_page, service) => useComputer(service) },
];

for (const { name, tab, open } of kinds) {
	test(`@P1 ${name} from an agent waits behind the panel button on a phone-width screen`, async ({ page }) => {
		const service = await openChat(page, 390);
		const panel = page.getByTestId("panel-inspector");
		const dot = page.getByTestId("inspector-unseen-indicator");
		await expect(dot).toHaveCount(0);

		await open(page, service);
		await expect(dot).toBeVisible(nextRead);
		await expect(panel).toBeHidden();
		await expect(page.getByText(reply)).toBeInViewport();

		await page.getByRole("button", { name: "Open inspector panel" }).click();
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
		if (tab === "Artifacts") await expect(panel.getByText("Upload times").first()).toBeVisible();
		await page.getByRole("button", { name: "Close inspector panel" }).click();
		await expect(page.getByText(reply)).toBeInViewport();
		await expect(dot).toHaveCount(0);
	});

	test(`@P1 ${name} from an agent ${name === "Computer use" ? "shows a preview over" : "opens beside"} the chat on a wide screen`, async ({ page }) => {
		const service = await openChat(page, 1280);
		await open(page, service);
		const panel = page.getByTestId("panel-inspector");
		if (name === "Computer use") {
			await expect(page.getByTestId("computer-use-preview")).toBeVisible(nextRead);
			await expect(panel).toBeHidden();
			await expect(page.getByText(reply)).toBeInViewport();
			await page.getByRole("button", { name: "Open Computer use" }).click();
			await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
			await expect(page.getByTestId("computer-use-preview")).toBeHidden();
			return;
		}
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true", nextRead);
		await expect(page.getByText(reply)).toBeInViewport();
		await expect(page.getByTestId("inspector-unseen-indicator")).toHaveCount(0);
	});
}

test("@P1 the panel opens with its selected tab in view when several things waited", async ({ page }) => {
	await openChat(page, 390);
	const dot = page.getByTestId("inspector-unseen-indicator");
	const panel = page.getByTestId("panel-inspector");
	await openPreview(page);
	await expect(dot).toBeVisible();
	await addFile(page);
	await expect(panel).toBeHidden();
	await expect(dot).toBeVisible();
	await expect(page.getByText("New artifact: Upload times")).toBeVisible();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	const tab = panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Upload a file" });
	await expect(tab).toHaveAttribute("aria-selected", "true");
	await expect(tab).toBeInViewport({ ratio: 1 });
	await expect(panel.getByTestId("inspector-add-tab").getByTestId("browser-unseen-indicator")).toBeVisible();
});

test("@P1 the dot stays for a file still waiting when the agent clears its preview", async ({ page }) => {
	await openChat(page, 390);
	const panel = page.getByTestId("panel-inspector");
	const dot = page.getByTestId("inspector-unseen-indicator");
	await addFile(page);
	await expect(panel.getByText("Upload times").first()).toBeAttached();
	await openPreview(page);
	await expect(panel.getByText("Upload times")).toHaveCount(0);
	await setPreview(page, "");
	await expect(panel.getByText("Upload times").first()).toBeAttached();
	await expect(dot).toBeVisible();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Artifacts" })).toHaveAttribute("aria-selected", "true");
	await expect(panel.getByText("Upload times").first()).toBeVisible();
	await expect(dot).toHaveCount(0);
});

test("@P1 the dot stays for a waiting file while the file list cannot be read, and goes once a good list has no file", async ({ page }) => {
	await openChat(page, 390);
	const panel = page.getByTestId("panel-inspector");
	const dot = page.getByTestId("inspector-unseen-indicator");
	await addFile(page);
	await expect(panel.getByText("Upload times").first()).toBeAttached();
	await expect(dot).toBeVisible();

	await setFiles(page, "unreadable");
	await expect(panel.getByText("Upload times")).toHaveCount(0);
	await expect(dot).toBeVisible();

	await addFile(page);
	await expect(panel.getByText("Upload times").first()).toBeAttached();
	await expect(dot).toBeVisible();

	await setFiles(page, "unreadable");
	await expect(panel.getByText("Upload times")).toHaveCount(0);
	await expect(dot).toBeVisible();
	await setFiles(page, []);
	await expect(dot).toHaveCount(0);
});

test("@P1 the dot goes when the person opens the panel while the file list cannot be read", async ({ page }) => {
	await openChat(page, 390);
	const dot = page.getByTestId("inspector-unseen-indicator");
	await addFile(page);
	await expect(dot).toBeVisible();
	await setFiles(page, "unreadable");
	await expect(page.getByTestId("panel-inspector").getByText("Upload times")).toHaveCount(0);
	await expect(dot).toBeVisible();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(dot).toHaveCount(0);
	await page.getByRole("button", { name: "Close inspector panel" }).click();
	await expect(page.getByText(reply)).toBeInViewport();
	await expect(dot).toHaveCount(0);
});

test("@P1 a new file waits in the panel, not over the chat, when Artifacts is docked as a tab behind it, and the tab comes back when the file goes", async ({ page }) => {
	await openChat(page, 390);
	const panel = page.getByTestId("panel-inspector");
	const dot = page.getByTestId("inspector-unseen-indicator");
	await addFile(page);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(panel.getByText("Upload times").first()).toBeVisible();
	await page.getByRole("button", { name: "Close inspector panel" }).click();
	// What dragging the tab out beside the chat does, and then going back to the chat.
	await page.evaluate(async (id) => {
		const [store, tabs] = ["/src/renderer/stores/ui-store.ts", "/src/renderer/lib/pr-tabs.ts"];
		const { useUiStore } = await import(/* @vite-ignore */ store);
		const { openPRTab, deactivatePRTab } = await import(/* @vite-ignore */ tabs);
		useUiStore.getState().closeInspectorTab(id, "artifacts");
		openPRTab(id, "panel:artifacts");
		deactivatePRTab(id);
	}, sessionId);
	const docked = page.locator('[data-docked-panel="artifacts"]');
	// The panel is closed, so the only Artifacts tab on screen is the one beside the chat.
	const dockedTab = page.getByRole("tab", { name: "Artifacts" });
	await expect(dockedTab).toHaveAttribute("aria-selected", "false");
	await expect(docked).toBeAttached();
	await expect(page.getByText(reply)).toBeInViewport();

	await setFiles(page, ["upload-times.csv", "slow-uploads.csv"]);
	await expect(dot).toBeVisible();
	await expect(docked).toHaveCount(0);
	await expect(panel).toBeHidden();
	await expect(page.getByText(reply)).toBeInViewport();

	// The agent removes it: the tab is back behind the chat, as the person left it.
	await expect(dockedTab).toHaveCount(0);
	await setFiles(page, ["upload-times.csv"]);
	await expect(dot).toHaveCount(0);
	await expect(dockedTab).toHaveAttribute("aria-selected", "false");
	await expect(panel).toBeHidden();
	await expect(page.getByText(reply)).toBeInViewport();

	await setFiles(page, ["upload-times.csv", "slow-uploads.csv"]);
	await expect(dot).toBeVisible();
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Artifacts" })).toHaveAttribute("aria-selected", "true");
	await expect(panel.getByText("Slow uploads").first()).toBeVisible();
});

test("@P1 Canvas opens at once on a phone-width screen when the person presses Design in the session's details", async ({ page }) => {
	const service = await openChat(page, 390);
	const panel = page.getByTestId("panel-inspector");
	await drawFrame(page, service);
	await expect(page.getByTestId("inspector-unseen-indicator")).toBeVisible();
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Summary" }).click();
	await page.getByRole("button", { name: "Close inspector panel" }).click();
	await expect(panel).toBeHidden();

	const design = page.getByTestId("quick-details-design-row");
	if (!(await design.isVisible())) await page.getByTestId("quick-details-trigger").click();
	await design.click();
	await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Canvas" })).toHaveAttribute("aria-selected", "true");
	await expect(panel).toBeVisible();
	await expect(page.getByTestId("inspector-unseen-indicator")).toHaveCount(0);
});

/** Refreshes the page; the service still has the preview and the files given here, and may have ended the session. */
async function refresh(page: Page, { preview = "", files = [], ended = false }: { preview?: string; files?: string[]; ended?: boolean } = {}, session = sessionId) {
	await page.addInitScript(({ id, preview, files, ended, updatedAt }) => {
		const agent = window.__aoFakeAgent!;
		const read = agent.snapshot;
		agent.snapshot = () => {
			const workspaces = read() as { sessions: { id: string; artifactFiles?: unknown[] }[] }[];
			for (const session of workspaces.flatMap((workspace) => workspace.sessions)) {
				if (session.id === id && files.length > 0) session.artifactFiles = files.map((name) => ({ id: name, kind: "file", name, path: name, size: 2048, updatedAt, registered: true }));
			}
			return workspaces;
		};
		if (preview) agent.setPreview(id, preview);
		if (ended) agent.setStatus(id, "terminated", "exited");
	}, { id: session, preview, files, ended, updatedAt: at });
	await page.reload();
	await expect(page.getByText(reply)).toBeInViewport();
}

const refreshed: { name: string; tab: string; open: (page: Page, service: Service) => Promise<unknown>; kept?: { preview?: string; files?: string[] }; session?: string; path?: string; button?: string; first?: string }[] = [
	{ ...kinds[0], kept: { preview: "http://localhost:5173/" } },
	{ ...kinds[1], kept: { files: ["upload-times.csv"] } },
	...kinds.slice(2),
	{ name: "a web preview on the orchestrator's own page", tab: "Upload a file", open: (page) => setPreview(page, "http://localhost:5173/", orchestratorId), kept: { preview: "http://localhost:5173/" }, session: orchestratorId, path: orchestratorPage, button: "Orchestrator details", first: "Lantern lead" },
];
for (const { name, tab, open, kept, session, path, button = "Open inspector panel", first = "Summary" } of refreshed) {
	test(`@P1 ${name} still waits behind the panel button after a page refresh, until the panel shows it`, async ({ page }) => {
		const service = await openChat(page, 390, session, path);
		const panel = page.getByTestId("panel-inspector");
		const dot = page.getByTestId("inspector-unseen-indicator");
		await open(page, service);
		await expect(dot).toBeVisible(nextRead);

		await refresh(page, kept, session);
		await expect(dot).toBeVisible();
		await expect(panel).toBeHidden();
		await page.getByRole("button", { name: button }).click();
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
		if (tab === "Artifacts") await expect(panel.getByText("Upload times").first()).toBeVisible();
		await page.getByRole("button", { name: button === "Open inspector panel" ? "Close inspector panel" : button }).click();
		await expect(dot).toHaveCount(0);

		await refresh(page, kept, session);
		await expect(page.getByRole("button", { name: button })).toBeVisible();
		await expect(dot).toHaveCount(0);
	});

	test(`@P1 the dot goes after a page refresh when the agent has taken back ${name} meanwhile`, async ({ page }) => {
		const service = await openChat(page, 390, session, path);
		const dot = page.getByTestId("inspector-unseen-indicator");
		await open(page, service);
		await expect(dot).toBeVisible(nextRead);

		Object.assign(service, { device: { lease: null, leases: [] }, canvas: { revision: service.canvas.revision + 1, frames: [], comments: [] }, steps: [] });
		await refresh(page, {}, session);
		await expect(dot).toHaveCount(0);
		await page.getByRole("button", { name: button }).click();
		const tabs = page.getByTestId("panel-inspector").locator(".session-inspector__tablist");
		await expect(tabs.getByRole("tab", { name: first })).toHaveAttribute("aria-selected", "true");
		await expect(tabs.getByRole("tab")).toHaveCount(1);
	});
}

for (const { name, open, kept } of [refreshed[0], refreshed[2]]) {
	test(`@P1 the dot goes after a page refresh when the session was archived while ${name} waited`, async ({ page }) => {
		const service = await openChat(page, 390);
		const dot = page.getByTestId("inspector-unseen-indicator");
		await open(page, service);
		await expect(dot).toBeVisible(nextRead);

		await refresh(page, { ...kept, ended: true });
		await expect(page.getByRole("button", { name: "Open inspector panel" })).toBeVisible();
		await expect(dot).toHaveCount(0);
	});
}

const takenBack: { name: string; session?: string; open: (page: Page, session?: string) => Promise<unknown>; takeBack: (page: Page, session?: string) => Promise<unknown> }[] = [
	{ name: "its preview", open: openPreview, takeBack: (page) => setPreview(page, "") },
	{ name: "its preview in an orchestrator's chat", session: `${projectId}-orchestrator`, open: (page, session) => setPreview(page, "http://localhost:5173/", session), takeBack: (page, session) => setPreview(page, "", session) },
	{ name: "its file", open: addFile, takeBack: (page) => setFiles(page, []) },
];
for (const { name, session, open, takeBack } of takenBack) {
	test(`@P1 the dot goes when the agent takes back ${name}, and the panel opens on Summary`, async ({ page }) => {
		await openChat(page, 390, session);
		const dot = page.getByTestId("inspector-unseen-indicator");
		await open(page, session);
		await expect(dot).toBeVisible();
		await takeBack(page, session);
		await expect(dot).toHaveCount(0);

		await page.getByRole("button", { name: "Open inspector panel" }).click();
		const tabs = page.getByTestId("panel-inspector").locator(".session-inspector__tablist");
		await expect(tabs.getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
		await expect(tabs.getByRole("tab")).toHaveCount(1);
	});
}

test("@P1 the dot goes when the agent closes its device, and the panel opens on Summary", async ({ page }) => {
	const service = await openChat(page, 390);
	const dot = page.getByTestId("inspector-unseen-indicator");
	await kinds[2].open(page, service);
	await expect(dot).toBeVisible(nextRead);
	Object.assign(service.device, { lease: null, leases: [] });
	await expect(dot).toHaveCount(0, nextRead);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expect(page.getByTestId("panel-inspector").getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
});

for (const [where, session, path, button] of [
	["a session's page", sessionId, undefined, "Open inspector panel"],
	["the orchestrator's own page", orchestratorId, orchestratorPage, "Orchestrator details"],
] as const) {
	test(`@P1 the dot goes when the agent clears its Canvas on ${where}, and comes back for the next frame`, async ({ page }) => {
		const service = await openChat(page, 390, session, path);
		const dot = page.getByTestId("inspector-unseen-indicator");
		await drawFrame(page, service);
		await expect(dot).toBeVisible();
		await clearCanvas(page, service);
		await expect(dot).toHaveCount(0);
		await drawFrame(page, service);
		await expect(dot).toBeVisible();
		await expect(page.getByText(reply)).toBeInViewport();

		await page.getByRole("button", { name: button }).click();
		await expect(page.getByTestId("panel-inspector").locator(".session-inspector__tablist").getByRole("tab", { name: "Canvas" })).toHaveAttribute("aria-selected", "true");
		await expect(dot).toHaveCount(0);
	});
}

const ownPageKinds: { name: string; tab: string; open: (page: Page, service: Service) => Promise<unknown> }[] = [
	{ name: "a first Canvas frame", tab: "Canvas", open: drawFrame },
	{ name: "a web preview", tab: "Upload a file", open: (page) => setPreview(page, "http://localhost:5173/", orchestratorId) },
];
for (const { name, tab, open } of ownPageKinds) {
	test(`@P1 ${name} waits behind the panel button on the orchestrator's own page on a phone-width screen`, async ({ page }) => {
		const service = await openChat(page, 390, orchestratorId, orchestratorPage);
		const panel = page.getByTestId("panel-inspector");
		const dot = page.getByTestId("inspector-unseen-indicator");
		const button = page.getByRole("button", { name: "Orchestrator details" });
		await expect(dot).toHaveCount(0);
		const message = page.getByRole("combobox", { name: "Message the agent" });
		await message.fill("Also show the");

		await open(page, service);
		await expect(dot).toBeVisible();
		await expect(panel).toBeHidden();
		await expect(page.getByText(reply)).toBeInViewport();
		await page.keyboard.type(" time left");
		await expect(message).toHaveText("Also show the time left");

		await button.click();
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
		await expect(dot).toHaveCount(0);
		await button.click();
		await expect(page.getByText(reply)).toBeInViewport();
		await expect(dot).toHaveCount(0);
	});

	test(`@P1 ${name} opens beside the chat on the orchestrator's own page on a wide screen`, async ({ page }) => {
		const service = await openChat(page, 1280, orchestratorId, orchestratorPage);
		await open(page, service);
		await expect(page.getByTestId("panel-inspector").locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
		await expect(page.getByText(reply)).toBeInViewport();
		await expect(page.getByTestId("inspector-unseen-indicator")).toHaveCount(0);
	});
}

test("@P1 the dot goes when the orchestrator clears its preview on its own page", async ({ page }) => {
	await openChat(page, 390, orchestratorId, orchestratorPage);
	const dot = page.getByTestId("inspector-unseen-indicator");
	await setPreview(page, "http://localhost:5173/", orchestratorId);
	await expect(dot).toBeVisible();
	await setPreview(page, "", orchestratorId);
	await expect(dot).toHaveCount(0);
	await expect(page.getByText(reply)).toBeInViewport();
});
