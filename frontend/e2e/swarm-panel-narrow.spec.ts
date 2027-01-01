import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";
import { openInspectorPanel } from "./support/open-inspector";

const projectId = "lantern-kite";
const sessionId = "lantern-kite-worker";
const at = "2026-03-04T10:00:00Z";
const workerBrief = "Wait longer between each retry.";
const filePath = "src/upload/retry.ts";
const before = "export const retries = 3;\n";
const after = `${before}export const backoffMs = 250;\n`;
const patch = [
	`diff --git a/${filePath} b/${filePath}`,
	"index 1111111..2222222 100644",
	`--- a/${filePath}`,
	`+++ b/${filePath}`,
	"@@ -1,1 +1,2 @@",
	" export const retries = 3;",
	"+export const backoffMs = 250;",
	"",
].join("\n");

const worker = (id: string, name: string, state: string) => ({ sessionId: id, name, agent: "claude-code", state });
const swarm = (state: "open" | "done") => ({
	id: "sw-1",
	projectId,
	clientMessageId: "ao-task-1",
	recipientSessionId: `${projectId}-orchestrator`,
	sentToSessionId: `${projectId}-orchestrator`,
	startedInSessionId: sessionId,
	goal: "Make the upload client retry a dropped connection.",
	turnId: "turn-1",
	requestedAt: at,
	state,
	...(state === "done" ? { result: "Uploads now retry three times." } : {}),
	workers: [
		worker("worker-backoff", "Backoff timing", state === "done" ? "done" : "working"),
		worker("worker-tests", "Upload tests", state === "done" ? "done" : "working"),
		worker("worker-docs", "Retry notes", state === "done" ? "done" : "working"),
	],
});

/** What the feed answers for a page, by its cursor; `null` leaves the read without an answer. */
type FeedPage = (cursor: string | null) => object | null;

async function openChatWithSwarm(page: Page, width: number, state: "open" | "done" = "open", feed?: FeedPage, workers = swarm(state).workers, feedAnswers?: Promise<void>) {
	const record = { ...swarm(state), workers };

	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height: 844 });
	await page.addInitScript(() => localStorage.setItem("ao.activeTime.v1", "0"));
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [
			{ id: sessionId, provider: "claude-code", title: "Retry the upload client", mode: "chat" },
			...record.workers.map((entry) => ({ id: entry.sessionId, provider: "claude-code", title: entry.name, mode: "chat" as const })),
		],
	});
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		// The worker's chat is the one the swarm's row opens.
		const chatOf = pathname.match(/^\/api\/v1\/sessions\/([^/]+)\/conversation/)?.[1] ?? sessionId;
		const conversation = `/api/v1/sessions/${chatOf}/conversation`;
		const file = { path: filePath, status: "modified", additions: 1, deletions: 0, size: 64, binary: false, editable: true, fileFingerprint: "fp-1" };
		let json: unknown = { status: "ok" };
		if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("claude-code", "Claude Code")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "claude-code", config: {} } };
		else if (pathname === "/api/v1/swarms") json = { swarms: [record] };
		else if (feed && pathname === `/api/v1/swarms/${record.id}/feed`) {
			const answer = feed(new URL(route.request().url()).searchParams.get("cursor"));
			if (!answer) return;
			json = answer;
		} else if (pathname === `/api/v1/swarms/${record.id}/feed`) {
			await feedAnswers;
			json = {
				entries: [{ id: "report-1", kind: "report", at, from: { sessionId: "worker-backoff", name: "Backoff timing" }, state: "done", text: "Retries now wait longer each time.", mayBeOtherWork: false, truncated: false }],
				gaps: { deletedSessions: [], reportsMayBeMissing: false },
			};
		} else if (pathname === `/api/v1/sessions/${sessionId}/workspace/manifest`) {
			json = { sessionId, workspaceVersion: "workspace-1", files: [file], sections: { committed: [], staged: [], unstaged: [file], untracked: [] }, commits: [], summary: { additions: 1, deletions: 0, files: 1 }, truncated: false };
		} else if (pathname === `/api/v1/sessions/${sessionId}/workspace/diffs`) {
			json = { sessionId, workspaceVersion: "workspace-1", groups: [{ repository: "", patch, truncated: false, includedPaths: [filePath], deferred: [] }] };
		} else if (pathname === `/api/v1/sessions/${sessionId}/workspace/file`) {
			json = { ...file, sessionId, content: after, contentTruncated: false, deleted: false, diff: patch, diffTruncated: false, workspaceVersion: "workspace-1" };
		} else if (pathname === `/api/v1/sessions/${sessionId}/workspace/file/revision`) {
			const side = new URL(route.request().url()).searchParams.get("side");
			const content = side === "before" ? before : after;
			json = { sessionId, path: filePath, side, exists: true, binary: false, truncated: false, content, size: content.length, revision: `fp-${side}`, workspaceVersion: "workspace-1" };
		} else if (pathname === `${conversation}/config-options`) json = { options: [] };
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			json = {
				conversationId: "conversation-lantern",
				sessionId: chatOf,
				harness: "claude-code",
				mode: "chat",
				controller: "ready",
				capabilities: ["interrupt"],
				latestSequence: 1,
				oldestSequence: 1,
				hasMoreBefore: false,
				turns: [{ id: "turn-1", state: "completed", providerTurnId: "turn-1", requestedAt: at, startedAt: at, completedAt: at }],
				messages: [{ kind: "message", id: "m-1", turnId: "turn-1", sequence: 1, revision: 0, role: "user", origin: "human", text: chatOf === sessionId ? record.goal : workerBrief, streaming: false, createdAt: at, content: [] }],
				activities: [],
				settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
	if (state === "open") await page.getByRole("button", { name: "View swarm" }).first().click();
	else {
		// A finished swarm's chat links to the result; its panel is in the panel's own menu.
		await page.getByRole("button", { name: "Open inspector panel" }).click();
		await page.getByTestId("inspector-add-tab").click();
		await page.getByTestId("inspector-launcher-item-swarm").click();
	}
	await expect(page.getByTestId("swarm-panel")).toBeVisible();
}

/** The window's own controls that the filled panel's top row would otherwise lie under. */
const windowControls = (page: Page) => [
	page.locator('[data-slot="titlebar-nav"]'),
	page.getByTestId("panel-topbar-controls").getByRole("button", { name: /Notifications/ }),
];

async function expectFillsSession(page: Page) {
	const panel = page.getByTestId("panel-inspector");
	const split = (await page.getByTestId("panel-group").boundingBox())!;
	await expect.poll(async () => (await panel.boundingBox())!.width).toBe(split.width);
	expect((await panel.boundingBox())!.x).toBe(split.x);
}

test("@P1 the swarm panel fills a phone-width screen, and closing it returns to the chat", async ({ page }) => {
	await openChatWithSwarm(page, 390);
	const panel = page.getByTestId("panel-inspector");
	await expectFillsSession(page);
	for (const name of ["Workers", "Updates", "Fleet"]) {
		await expect(panel.getByRole("tab", { name, exact: true })).toBeInViewport({ ratio: 1 });
	}
	for (const name of ["Summary", "Swarm"]) {
		await expect(panel.locator(".session-inspector__tablist").getByRole("tab", { name, exact: true })).toBeInViewport({ ratio: 1 });
	}
	await expect(panel.getByRole("button", { name: "Maximize" })).toHaveCount(0);
	for (const control of windowControls(page)) await expect(control).toBeHidden();
	// Nothing of the window lies over the panel's top row.
	const tabs = panel.locator(".session-inspector__tablist");
	await tabs.getByRole("tab", { name: "Summary", exact: true }).click();
	await tabs.getByRole("tab", { name: "Swarm", exact: true }).click();
	await expect(page.getByTestId("swarm-panel")).toBeVisible();

	await page.getByRole("button", { name: "Close inspector panel" }).click();
	await expect(panel).toBeHidden();
	for (const control of windowControls(page)) await expect(control).toBeVisible();
	await expect(page.getByRole("button", { name: "View swarm" }).first()).toBeInViewport();
});

test("@P1 what the filled panel opens in the session comes into view", async ({ page }) => {
	await openChatWithSwarm(page, 390, "done");
	const panel = page.getByTestId("panel-inspector");

	await panel.getByRole("button", { name: "View result in chat" }).click();
	await expect(panel).toBeHidden();
	await expect(page.getByText("Uploads now retry three times.")).toBeInViewport();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await openInspectorPanel(page, "files");
	await expectFillsSession(page);
	await expect(panel.getByRole("button", { name: "Edit file" }).or(panel.getByRole("button", { name: "Open full file" })).first()).toBeVisible();
	// Maximize still takes the whole window here, and comes back to the filled panel.
	await panel.getByRole("button", { name: "Maximize" }).click();
	await page.getByRole("button", { name: "Return to panel" }).click();
	await expectFillsSession(page);
	await panel.getByRole("button", { name: "Open full file" }).click();
	await expect(panel).toBeHidden();
	await expect(page.getByRole("tab", { name: /retry\.ts/ })).toBeVisible();

	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await openInspectorPanel(page, "browser");
	await expectFillsSession(page);
	await panel.getByRole("button", { name: "Maximize" }).click();
	await page.getByTestId("browser-toolbar").getByRole("button", { name: "Return to panel" }).click();
	await expectFillsSession(page);
});

test("@P1 a worker opened from the filled panel shows its chat, though its own panel was left open", async ({ page }) => {
	await openChatWithSwarm(page, 390);
	const panel = page.getByTestId("panel-inspector");
	await page.goto(`/#/projects/${projectId}/sessions/worker-backoff`);
	await page.getByRole("button", { name: "Open inspector panel" }).click();
	await expectFillsSession(page);
	await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);

	await panel.getByTestId("swarm-panel").getByRole("button", { name: /Backoff timing/ }).click();
	await panel.getByRole("button", { name: /^Backoff timing · Reports/ }).click();
	await panel.getByTestId("swarm-updates").getByRole("button", { name: /Retries now wait longer/ }).click();
	await expect(page).toHaveURL(/worker-backoff/);
	await expect(panel).toBeHidden();
	await expect(page.getByText(workerBrief)).toBeInViewport();
});

test("@P1 a wide window keeps the swarm panel beside the chat", async ({ page }) => {
	await openChatWithSwarm(page, 1280);
	const panel = page.getByTestId("panel-inspector");
	const split = (await page.getByTestId("panel-group").boundingBox())!;
	expect((await panel.boundingBox())!.width).toBeLessThan(split.width);
	await expect(page.getByRole("button", { name: "Send message" })).toBeVisible();
	await expect(panel.getByRole("button", { name: "Maximize" })).toHaveCount(0);
	await expect(page.getByTestId("inspector-resize-handle")).toBeVisible();
	await expect(page.getByTestId("panel-topbar-controls")).toBeVisible();
	await expect(page.locator('[data-slot="titlebar-nav"]')).toBeVisible();
});

test("@P1 a session left with its swarm open reopens with the chat and its message box ready", async ({ page }) => {
	await openChatWithSwarm(page, 1280);
	await page.reload();
	await expect(page.getByRole("button", { name: "View swarm" }).first()).toBeInViewport();
	await expect(page.getByRole("dialog")).toHaveCount(0);
	await expect(page.getByLabel("Message the agent")).toBeFocused();
});

for (const width of [390, 1280]) {
	test(`@P1 the worker rows stay where they are when the swarm's updates arrive at ${width} px`, async ({ page }) => {
		let answer = () => {};
		await openChatWithSwarm(page, width, "open", undefined, undefined, new Promise((resolve) => (answer = resolve)));
		const panel = page.getByTestId("swarm-panel");
		await expect(panel.getByRole("tab", { name: "Workers", exact: true })).toHaveAttribute("aria-selected", "true");
		const row = panel.getByRole("button", { name: /Backoff timing/ });
		const before = (await row.boundingBox())!;
		const answered = page.waitForResponse((response) => response.url().includes("/feed"));
		answer();
		await answered;
		await panel.getByRole("tab", { name: "Updates", exact: true }).click();
		await expect(panel.getByText("Retries now wait longer each time.")).toBeVisible();
		await panel.getByRole("tab", { name: "Workers", exact: true }).click();
		expect(await row.boundingBox()).toEqual(before);
	});
}

for (const width of [320, 390, 768, 1280, 1920]) {
	test(`@P1 the swarm panel's header holds its state alone at ${width} px, with nothing cut or sideways`, async ({ page }) => {
		await openChatWithSwarm(page, width);
		const panel = page.getByTestId("swarm-panel");
		await expect(panel.getByRole("status")).toHaveText("In progress");
		await expect(panel.locator("header").getByRole("button")).toHaveCount(0);
		await expect(panel.getByText("Make the upload client retry a dropped connection.")).toHaveCount(0);
		const phone = width < 768;
		const header = (await panel.locator("header").boundingBox())!;
		for (const name of ["Workers", "Updates", "Fleet"]) {
			const tab = panel.getByRole("tab", { name, exact: true });
			await expect(tab).toBeInViewport({ ratio: 1 });
			const box = (await tab.boundingBox())!;
			expect(box.y).toBeGreaterThanOrEqual(header.y + header.height);
			if (phone) expect(box.height).toBeGreaterThanOrEqual(44);
			await tab.click();
			expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
		}
	});
}
test("@P1 Fleet fits every width while older updates load, with room to touch on a phone", async ({ page }) => {
	// More than Fleet draws here, so the list stands in for it.
	const workers = Array.from({ length: 13 }, (_, index) => worker(`worker-${index + 1}`, `Upload check ${index + 1}`, "working"));
	const entries = Array.from({ length: 200 }, (_, index) => {
		const from = workers[index % workers.length]!;
		return { id: `message:m${index}`, kind: "message", at: new Date(Date.parse(at) - index * 60_000).toISOString(), from: { sessionId: from.sessionId, name: from.name }, to: { sessionId: `${projectId}-orchestrator`, name: "Orchestrator" }, text: `Check ${200 - index} passed.`, mayBeOtherWork: false, truncated: false };
	});
	const gaps = { deletedSessions: [], reportsMayBeMissing: false };
	await openChatWithSwarm(page, 1280, "open", (cursor) => (cursor ? null : { entries, nextCursor: "older", gaps }), workers);
	const swarmPanel = page.getByTestId("swarm-panel");
	await swarmPanel.getByRole("tab", { name: "Fleet", exact: true }).click();
	const fleet = swarmPanel.getByRole("tabpanel", { name: "Fleet" });
	await expect(fleet.getByText("Loading earlier updates · 200 loaded")).toBeVisible();
	await fleet.getByRole("button", { name: "Play replay" }).click();
	await expect(fleet.getByText("1 / 200", { exact: true })).toBeVisible();
	await fleet.getByRole("button", { name: "Pause replay" }).click();

	for (const width of [1920, 1280, 768, 390, 320]) {
		await page.setViewportSize({ width, height: 844 });
		await expect(fleet.getByText("Loading earlier updates · 200 loaded")).toBeVisible();
		await expect.poll(() => swarmPanel.evaluate((element) => element.scrollWidth - element.clientWidth), `sideways at ${width}`).toBe(0);
		if (width >= 768) continue;
		const small = () =>
			fleet.locator("button, input").evaluateAll((controls) =>
				controls.flatMap((control) => {
					const { width: w, height: h } = control.getBoundingClientRect();
					return w < 44 || h < 44 ? [`${control.getAttribute("aria-label") ?? control.textContent}: ${w} x ${h}`] : [];
				}),
			);
		await expect.poll(small, `too small to touch at ${width}`).toEqual([]);
	}
});

test("@P1 Fleet draws the team at every width, keeps its buttons still, and shows a picked worker's message", async ({ page }) => {
	const workers = Array.from({ length: 8 }, (_, index) => worker(`worker-${index + 1}`, `Upload check ${index + 1}`, "working"));
	const orchestrator = { sessionId: `${projectId}-orchestrator`, name: "Orchestrator" };
	const entries = workers.map((from, index) => ({
		id: `message:m${index}`,
		kind: "message",
		at: new Date(Date.parse(at) - index * 60_000).toISOString(),
		from: { sessionId: from.sessionId, name: from.name },
		to: orchestrator,
		// Some run over several lines.
		text: `Check ${index + 1} passed. ${"It waited longer before each retry. ".repeat(index % 2 ? 12 : 0)}`.trim(),
		mayBeOtherWork: false,
		truncated: false,
	}));
	await openChatWithSwarm(page, 1280, "open", () => ({ entries, gaps: { deletedSessions: [], reportsMayBeMissing: false } }), workers);
	const swarmPanel = page.getByTestId("swarm-panel");
	await swarmPanel.getByRole("tab", { name: "Fleet", exact: true }).click();
	const fleet = swarmPanel.getByRole("tabpanel", { name: "Fleet" });
	const team = fleet.getByRole("tree", { name: "Swarm connections" });
	await expect(team.getByRole("treeitem")).toHaveCount(9);
	const previous = fleet.getByRole("button", { name: "Previous update" });
	/** What hides part of the card a step shows, and which cards the map cuts at a side. */
	const hidden = (name: string) =>
		team.evaluate((map, name) => {
			const room = map.getBoundingClientRect();
			const buttons = map.parentElement!.querySelector('[aria-label="Zoom in"]')!.parentElement!.getBoundingClientRect();
			return [...map.querySelectorAll('[role="treeitem"]')].flatMap((item) => {
				const label = item.getAttribute("aria-label")!;
				const card = item.getBoundingClientRect();
				const isCut = card.left < room.left || card.right > room.right;
				const isShown = label.startsWith(`${name} ·`);
				const isOut = isShown && (card.top < room.top || card.bottom > room.bottom);
				const isUnderButtons = isShown && card.left < buttons.right && card.right > buttons.left && card.top < buttons.bottom && card.bottom > buttons.top;
				return [isCut && `${label}: cut`, isOut && `${label}: out of view`, isUnderButtons && `${label}: under the buttons`].filter(Boolean);
			});
		}, name);

	let shown = 1;
	for (const width of [1920, 1280, 768, 390, 320]) {
		await page.setViewportSize({ width, height: 844 });
		// Another width keeps the step, so its worker stays in view.
		await expect.poll(() => hidden(`Upload check ${shown}`), `after the change to ${width}`).toEqual([]);
		await fleet.getByRole("button", { name: "Live" }).click();
		await expect.poll(() => swarmPanel.evaluate((element) => element.scrollWidth - element.clientWidth), `sideways at ${width}`).toBe(0);
		await previous.scrollIntoViewIfNeeded();
		const before = (await previous.boundingBox())!;
		for (let step = 2; step <= 8; step++) {
			await previous.click();
			// The step's worker is on the map, and says so.
			await expect(team.getByRole("treeitem", { name: `Upload check ${step} · Sent` })).toBeVisible();
			await expect.poll(() => hidden(`Upload check ${step}`), `step ${step} at ${width}`).toEqual([]);
			await expect(team.getByRole("treeitem", { name: /Sent/ })).toHaveCount(1);
			await expect(team.getByRole("treeitem", { name: "Orchestrator · Received" })).toHaveCount(1);
			expect(await previous.boundingBox(), `step ${step} at ${width}`).toEqual(before);
		}
		shown = 8;
		if (width >= 768) continue;
		const small = () =>
			fleet.locator("button, input, [role=treeitem]").evaluateAll((controls) =>
				controls.flatMap((control) => {
					const { width: w, height: h } = control.getBoundingClientRect();
					return w < 44 || h < 44 ? [`${control.getAttribute("aria-label") ?? control.textContent}: ${w} x ${h}`] : [];
				}),
			);
		await expect.poll(small, `too small to touch at ${width}`).toEqual([]);
	}

	await page.setViewportSize({ width: 1280, height: 844 });
	await fleet.getByRole("button", { name: "Live" }).click();
	await team.getByRole("treeitem", { name: /^Upload check 1 / }).click();
	await expect(team.getByRole("treeitem", { name: /^Upload check 1 / })).toHaveAttribute("aria-selected", "true");
	await previous.click();
	await team.getByRole("treeitem", { name: /^Upload check 2 / }).click();
	await expect(fleet.getByText(/^Check 2 passed/)).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(fleet.getByText("Check 1 passed.")).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(swarmPanel.getByRole("tab", { name: "Updates", exact: true })).toBeFocused();
});

test("@P1 an update brings its worker into a tall Fleet map", async ({ page }) => {
	const workers = Array.from({ length: 8 }, (_, index) => worker(`worker-${index + 1}`, `Worker ${index + 1}`, "working"));
	const entries = [workers[0]!, workers[7]!].map((from, index) => ({
		id: `message:tall-${index}`,
		kind: "message",
		at: new Date(Date.parse(at) - index * 60_000).toISOString(),
		from: { sessionId: from.sessionId, name: from.name },
		to: { sessionId: `${projectId}-orchestrator`, name: "Orchestrator" },
		text: `Update ${index + 1}`,
		mayBeOtherWork: false,
		truncated: false,
	}));
	await openChatWithSwarm(page, 320, "open", () => ({ entries, gaps: { deletedSessions: [], reportsMayBeMissing: false } }), workers);
	const panel = page.getByTestId("swarm-panel");
	await panel.getByRole("tab", { name: "Fleet", exact: true }).click();
	const fleet = panel.getByRole("tabpanel", { name: "Fleet" });
	const tree = fleet.getByRole("tree", { name: "Swarm connections" });
	const dimensions = await tree.evaluate((map) => ({
		drawn: Number(map.querySelector("svg.fleet-canvas-connectors")!.getAttribute("height")) * Number(map.getAttribute("data-zoom")),
		room: map.clientHeight,
	}));
	expect(dimensions.drawn, JSON.stringify(dimensions)).toBeGreaterThan(dimensions.room);
	const whole = (name: string) => tree.evaluate((map, label) => {
		const room = map.getBoundingClientRect();
		const card = map.querySelector(`[aria-label^="${label} ·"]`)!.getBoundingClientRect();
		return card.left >= room.left && card.right <= room.right && card.top >= room.top && card.bottom <= room.bottom;
	}, name);
	const centred = () => tree.evaluate((map) => {
		const room = map.getBoundingClientRect();
		const drawing = map.querySelector("svg.fleet-canvas-connectors")!.getBoundingClientRect();
		return Math.abs((room.left + room.right) - (drawing.left + drawing.right)) / 2;
	});
	await expect.poll(() => whole("Worker 8")).toBe(false);
	await fleet.getByRole("button", { name: "Previous update" }).click();
	await expect.poll(() => whole("Worker 8")).toBe(true);
	await expect.poll(centred).toBeLessThan(1);
	await expect.poll(() => whole("Worker 1")).toBe(false);
	await fleet.getByRole("button", { name: "Next update" }).click();
	await expect.poll(() => whole("Worker 1")).toBe(true);
	await expect.poll(centred).toBeLessThan(1);
});

const said = (minute: number, from: string, to: string, text = `Line ${minute}`) => ({
	id: `message:m${minute}`,
	at: new Date(Date.UTC(2026, 2, 4, 9, minute)).toISOString(),
	kind: "message",
	from: { sessionId: from },
	to: { sessionId: to },
	text,
	mayBeOtherWork: false,
	truncated: false,
	chat: { sessionId: to, sequence: minute },
});

for (const width of [320, 390, 768, 1280, 1920]) {
	test(`@P1 the swarm's conversations fit, and can be pressed, at ${width} px`, async ({ page }) => {
		const long = "extra-long-size-label-".repeat(17);
		await openChatWithSwarm(page, width, "open", () => ({ entries: [said(3, "worker-backoff", "worker-tests", long), said(2, "worker-docs", `${projectId}-orchestrator`), said(1, "worker-tests", "worker-backoff")], gaps: { deletedSessions: [], reportsMayBeMissing: false } }));
		const panel = page.getByTestId("swarm-panel");
		const sideways = () => panel.evaluate((element) => Math.max(...[element, ...element.querySelectorAll("*")].map((part) => (getComputedStyle(part).overflowX === "auto" || part === element ? part.scrollWidth - part.clientWidth : 0))));
		const targets = async () => {
			if (width >= 768) return;
			for (const button of await panel.getByRole("button").all()) expect((await button.boundingBox())!.height, (await button.textContent()) ?? "").toBeGreaterThanOrEqual(44);
		};
		await panel.getByRole("tab", { name: "Updates", exact: true }).click();
		await expect(panel.getByTestId("swarm-conversations").getByRole("button")).toHaveCount(2);
		expect(await sideways()).toBeLessThanOrEqual(0);
		await targets();
		await panel.getByRole("button", { name: /^Backoff timing, Upload tests/ }).click();
		await expect(panel.getByRole("button", { name: "Conversations", exact: true })).toBeFocused();
		await expect(panel.getByText("2 updates")).toBeVisible();
		expect(await sideways()).toBeLessThanOrEqual(0);
		await targets();
		await page.keyboard.press("Escape");
		await panel.getByRole("tab", { name: "Workers", exact: true }).click();
		await panel.getByRole("button", { name: /Retry notes/ }).click();
		await expect(panel.getByTestId("swarm-conversations").getByRole("button")).toHaveCount(1);
		expect(await sideways()).toBeLessThanOrEqual(0);
		await targets();
	});
}

test("@P1 a new message moves no conversation under the reader, and coming back from one keeps the place", async ({ page }) => {
	const ids = ["worker-backoff", "worker-tests", "worker-docs"];
	// Each worker with the orchestrator, with each other, with the person and with nobody.
	const pairs = [
		...ids.map((id) => [id, `${projectId}-orchestrator`] as const),
		...ids.map((id, index) => [id, ids[(index + 1) % 3]!] as const),
		...ids.flatMap((id) => [[id, "question"], [id, "report"]] as const),
	];
	const entry = (minute: number, [from, to]: readonly [string, string]) => {
		const { to: receiver, ...rest } = said(minute, from, to);
		return to === "question" || to === "report" ? { ...rest, kind: to, state: to === "question" ? "resolved" : "done" } : { ...rest, to: receiver };
	};
	const entries = pairs.map((pair, index) => entry(index + 1, pair)).reverse();
	await openChatWithSwarm(page, 1280, "open", () => ({ entries, gaps: { deletedSessions: [], reportsMayBeMissing: false } }));
	await page.setViewportSize({ width: 1280, height: 480 });
	const panel = page.getByTestId("swarm-panel");
	await panel.getByRole("tab", { name: "Updates", exact: true }).click();
	const list = panel.getByTestId("swarm-conversations");
	await expect(list.getByRole("button")).toHaveCount(12);
	await list.evaluate((element) => element.scrollTo(0, 220));
	expect(await list.evaluate((element) => element.scrollTop)).toBe(220);
	const top = async (name: RegExp) => (await list.getByRole("button", { name }).boundingBox())!.y;
	// The first row that is wholly in view.
	const label = await list.evaluate((element) => {
		const edge = element.getBoundingClientRect().top;
		return [...element.querySelectorAll("button")].find((button) => button.getBoundingClientRect().top >= edge)!.getAttribute("aria-label")!;
	});
	const name = new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`);
	const before = await top(name);

	entries.unshift(entry(30, pairs[0]!));
	await expect(list.getByRole("button").first()).toHaveAccessibleName(/Line 30/, { timeout: 15_000 });
	expect(Math.abs((await top(name)) - before)).toBeLessThan(1);

	await list.getByRole("button", { name }).click();
	await panel.getByRole("button", { name: "Conversations", exact: true }).click();
	await expect(list.getByRole("button", { name })).toBeFocused();
	expect(Math.abs((await top(name)) - before)).toBeLessThan(1);

	// The row in use stays too, though the list stands at its top.
	await list.evaluate((element) => element.scrollTo(0, 0));
	const first = list.getByRole("button", { name: /Line 30/ });
	await first.focus();
	const place = (await first.boundingBox())!.y;
	entries.unshift(entry(31, pairs[1]!));
	await expect(list.getByRole("button").first()).toHaveAccessibleName(/Line 31/, { timeout: 15_000 });
	await expect(first).toBeFocused();
	expect(Math.abs((await first.boundingBox())!.y - place)).toBeLessThan(1);

});

test("rapid stepping with no pauses", async ({ page }) => {
	const workers = [worker("worker-1", "Worker 1", "working"), worker("worker-2", "Worker 2", "working")];
	const entries = Array.from({ length: 900 }, (_, i) => ({ id: `message:rapid${i}`, kind: "message", at: new Date(Date.parse(at) - i * 1000).toISOString(), from: { sessionId: workers[i % 2]!.sessionId, name: workers[i % 2]!.name }, to: { sessionId: `${projectId}-orchestrator`, name: "Orchestrator" }, text: `Rapid ${i}`, mayBeOtherWork: false, truncated: false }));
	const errors: string[] = [];
	page.on("pageerror", (error) => errors.push(error.message));
	await openChatWithSwarm(page, 1280, "open", () => ({ entries, gaps: { deletedSessions: [], reportsMayBeMissing: false } }), workers);
	const panel = page.getByTestId("swarm-panel");
	await panel.getByRole("tab", { name: "Fleet" }).click();
	const fleet = panel.getByRole("tabpanel", { name: "Fleet" });
	const slider = fleet.getByRole("slider", { name: "Replay position" });
	await expect(slider).toHaveAttribute("max", "899");
	await slider.evaluate((e) => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(e, "799"); e.dispatchEvent(new Event("input", { bubbles: true })); });
	await expect(slider).toHaveValue("799");
	await slider.focus();
	const cdp = await page.context().newCDPSession(page);
	const sends = [];
	for (let i = 0; i < 120; i++) sends.push(cdp.send("Input.dispatchKeyEvent", { type: "rawKeyDown", key: "ArrowLeft", code: "ArrowLeft", windowsVirtualKeyCode: 37, autoRepeat: i > 0 }));
	await Promise.all(sends);
	await cdp.send("Input.dispatchKeyEvent", { type: "keyUp", key: "ArrowLeft", code: "ArrowLeft", windowsVirtualKeyCode: 37 });
	await page.waitForTimeout(1500);
	expect.soft(errors).toEqual([]);
	await expect(slider).toHaveValue("679");
	await expect(fleet.getByText("680 / 900")).toBeVisible();
	await expect(fleet.getByText("Rapid 220", { exact: true })).toBeVisible();
});
