import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";
const reply = "The upload page now shows how far each file has come.";

async function openChat(page: Page, width: number) {
	const device = { lease: null as unknown, leases: [] as unknown[] };
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript(() => localStorage.setItem("ao.activeTime.v1", "0"));
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [{ id: sessionId, provider: "claude-code", title: "Show upload progress", mode: "chat" }],
	});
	// Browser's tab takes the page's title, which the fake browser leaves empty.
	await page.addInitScript(() => {
		window.ao!.browser.getTabs = async (viewId) => ({ viewId, activeTabId: "t1", tabs: [{ id: "t1", url: "http://localhost:5173/", title: "Upload a file", active: true }] });
	});
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${sessionId}/conversation`;
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: {} } };
		else if (pathname === "/api/v1/devices") json = { enabled: true, platforms: [], devices: [] };
		else if (pathname === `/api/v1/sessions/${sessionId}/device`) json = device;
		else if (pathname === `${conversation}/config-options`) json = { options: [] };
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			const message = { kind: "message", turnId: "turn-1", revision: 0, streaming: false, createdAt: at, content: [] };
			json = {
				conversationId: "conversation-lantern",
				sessionId,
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
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
	await expect(page.getByText(reply)).toBeInViewport();
	await expect(page.getByRole("button", { name: "Open inspector panel" })).toBeVisible();
	return device;
}

const openPreview = (page: Page) => page.evaluate((id) => window.__aoFakeAgent!.setPreview(id, "http://localhost:5173/"), sessionId);

/** The agent registers a deliverable: the session's next reading lists it. */
const addFile = (page: Page) => page.evaluate(({ id, updatedAt }) => {
	const agent = window.__aoFakeAgent!;
	const read = agent.snapshot;
	agent.snapshot = () => {
		const workspaces = read() as { sessions: { id: string; artifactFiles?: unknown[] }[] }[];
		for (const session of workspaces.flatMap((workspace) => workspace.sessions)) {
			if (session.id === id) session.artifactFiles = [{ id: "a-1", kind: "file", name: "upload-times.csv", path: "upload-times.csv", size: 2048, updatedAt, registered: true }];
		}
		return workspaces;
	};
	agent.setStatus(id, "working");
}, { id: sessionId, updatedAt: at });

const kinds: { name: string; tab: string; open: (page: Page, device: Awaited<ReturnType<typeof openChat>>) => Promise<unknown> }[] = [
	{ name: "a web preview", tab: "Upload a file", open: openPreview },
	{ name: "a new file", tab: "Artifacts", open: addFile },
	{
		name: "a device",
		tab: "Device",
		open: async (_page, device) => {
			const lease = { sessionId, provider: "local", reason: "", openedAt: new Date().toISOString(), agentDevice: { command: "", args: [] }, device: { id: "sim-1", name: "Phone 16", platform: "ios", booted: false } };
			Object.assign(device, { lease, leases: [lease] });
		},
	},
];

for (const { name, tab, open } of kinds) {
	test(`@P1 ${name} from an agent waits behind the panel button on a phone-width screen`, async ({ page }) => {
		const device = await openChat(page, 390);
		const panel = page.getByTestId("panel-inspector");
		const dot = page.getByTestId("inspector-unseen-indicator");
		await expect(dot).toHaveCount(0);

		await open(page, device);
		await expect(dot).toBeVisible();
		await expect(panel).toBeHidden();
		await expect(page.getByText(reply)).toBeInViewport();

		await page.getByRole("button", { name: "Open inspector panel" }).click();
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
		if (tab === "Artifacts") await expect(panel.getByText("upload-times.csv").first()).toBeVisible();
		await page.getByRole("button", { name: "Close inspector panel" }).click();
		await expect(page.getByText(reply)).toBeInViewport();
		await expect(dot).toHaveCount(0);
	});

	test(`@P1 ${name} from an agent opens beside the chat on a wide screen`, async ({ page }) => {
		const device = await openChat(page, 1280);
		await open(page, device);
		const panel = page.getByTestId("panel-inspector");
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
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
	// The closed panel already holds the file; its tab strip is drawn only once it opens.
	await expect(panel.getByText("upload-times.csv").first()).toBeAttached();
	await expect(panel).toBeHidden();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	const tab = panel.locator(".session-inspector__tablist").getByRole("tab", { name: "Artifacts" });
	await expect(tab).toHaveAttribute("aria-selected", "true");
	await expect(tab).toBeInViewport({ ratio: 1 });
});
