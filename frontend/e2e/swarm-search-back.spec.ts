import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";
import { installFakeTerminalMux } from "./support/fake-terminal-mux";

const projectId = "reading-list";
const sessionId = "reading-list-worker";
const at = "2026-03-04T10:00:00Z";
const goal = "Check keyboard navigation in the list.";
const swarm = {
	id: "sw1", projectId, clientMessageId: "ao-task-1", recipientSessionId: sessionId, sentToSessionId: sessionId,
	goal, requestedAt: at, endedAt: at, state: "done", workers: [],
};

const terminalId = "reading-list-terminal";
const chat = `/#/projects/${projectId}/sessions/${sessionId}`;
const newTask = `/#/new?project=${projectId}`;

/** What the desktop app sends the page, for a test to send instead. */
type Desktop = { quit: () => void; settings: () => void };

const messageBox = (page: Page) => page.getByRole("combobox", { name: "Message the agent" });

/** Opens the app on a page, with one swarm recorded unless a test records more. */
async function openApp(page: Page, path: string, swarms = [swarm]) {
	await installFakeAgent(page, {
		projectId,
		projectName: projectId,
		workers: [
			{ id: sessionId, provider: "codex", title: "Long titles", mode: "chat" },
			{ id: terminalId, provider: "codex", title: "Short titles", mode: "tui" },
		],
	});
	await page.addInitScript(() => {
		const { app } = (window as unknown as { ao: { app: Record<string, unknown> } }).ao;
		const desktop = window as unknown as Desktop;
		app.onQuitConfirmRequest = (listener: (request: { keepsRunning: boolean }) => void) => {
			desktop.quit = () => listener({ keepsRunning: false });
			return () => undefined;
		};
		app.onOpenSettingsShortcut = (listener: () => void) => {
			desktop.settings = () => listener();
			return () => undefined;
		};
	});
	// New task needs an agent with models to have a model picker.
	if (path === newTask) {
		await page.route("**/api/v1/projects/reading-list", (route) =>
			route.fulfill({ json: { status: "ok", project: { id: projectId, agent: "codex", config: { worker: { agent: "codex" } } } } }),
		);
		await page.route("**/api/v1/agents/**", async (route) => {
			const { pathname } = new URL(route.request().url());
			if (pathname.startsWith("/api/v1/agents/readiness")) return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex")] } });
			if (pathname !== "/api/v1/agents/codex/models") return route.fallback();
			await route.fulfill({ json: { agent: "codex", selectionMode: "catalog", models: [{ id: "gpt-5", label: "GPT-5", isDefault: true }], allowCustom: false, refreshRecommended: false } });
		});
	}
	// The session chat needs a conversation to have a message box and a model picker.
	await page.route(`**/api/v1/sessions/${sessionId}/conversation**`, async (route) => {
		const { pathname } = new URL(route.request().url());
		const json = pathname.endsWith("/models")
			? { models: [{ id: "gpt-5", displayName: "GPT-5", default: true }], selected: {} }
			: pathname.endsWith("/skills")
				? { skills: [] }
				: { conversationId: "c1", sessionId, harness: "codex", mode: "chat", controller: "ready", latestSequence: 0, oldestSequence: 0, hasMoreBefore: false, turns: [], messages: [], activities: [], settings: {} };
		await route.fulfill({ json });
	});
	await page.route("**/api/v1/swarms**", async (route) => {
		const { pathname, searchParams } = new URL(route.request().url());
		const one = swarms.find(({ id }) => pathname.endsWith(`/${id}`));
		const state = searchParams.get("state");
		const words = (searchParams.get("q") ?? "").toLowerCase();
		const found = swarms.filter((each) => (!state || each.state === state) && each.goal.toLowerCase().includes(words));
		await route.fulfill({ json: pathname === "/api/v1/swarms" ? { swarms: found, total: found.length } : { swarm: one } });
	});
	await page.goto(path);
	await expect(page.getByRole("button", { name: /^Search/ }).first()).toBeVisible({ timeout: 15_000 });
	// The message box arrives after its page and takes the caret: a Search
	// opened before that is closed by it.
	if (path === chat || path === newTask) await expect(messageBox(page)).toBeFocused();
}

/** From Search on a page, the recorded swarm's page. */
async function openFromSearch(page: Page, path: string) {
	await openApp(page, path);
	await page.keyboard.press("ControlOrMeta+k");
	await expect(page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) })).toBeVisible();
	await page.keyboard.type("keyboard");
	await page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) }).click();
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await expect(page.getByRole("dialog")).toHaveCount(0);
}

const places = [
	["Home", "/#/"],
	["New task", newTask],
	["a project's page", `/#/projects/${projectId}`],
	["a session chat", chat],
	["a terminal session", `/#/projects/${projectId}/sessions/${terminalId}`],
] as const;
const ways = [
	["a press on its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Search", exact: true }).click()],
	["Enter on its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Search", exact: true }).press("Enter")],
	["Escape", (page: Page) => page.keyboard.press("Escape")],
] as const;

for (const [place, path] of places) {
	for (const [way, goBack] of ways) {
		test(`renderer: ${way} on a swarm's page returns to Search on ${place}, with its words @P0`, async ({ page }) => {
			await openFromSearch(page, path);

			await goBack(page);

			await expect(page).toHaveURL((url) => url.hash === path.slice(1));
			const words = page.getByRole("dialog").getByRole("combobox");
			await expect(words).toHaveValue("keyboard");
			// The page under Search mounts after it opens and must not close it again.
			await page.waitForTimeout(600);
			await expect(words).toHaveValue("keyboard");
			await expect(words).toBeFocused();
		});
	}
}

test("renderer: closing that Search on Home gives the message box the caret, by key or by a press outside @P0", async ({ page }) => {
	await openFromSearch(page, "/#/");
	const back = page.getByRole("main").getByRole("button", { name: "Search", exact: true });
	const box = messageBox(page);
	const search = page.getByRole("dialog");

	await back.click();
	await expect(search.getByRole("combobox")).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(box).toBeFocused();

	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("keyboard");
	await search.getByRole("option", { name: new RegExp(goal) }).click();
	await back.click();
	await expect(search.getByRole("combobox")).toBeFocused();
	await page.mouse.click(5, 300);
	await expect(search).toHaveCount(0);
});

test("renderer: closing a reopened Search over a terminal tab gives the terminal the caret @P0", async ({ page }) => {
	await openFromSearch(page, `/#/projects/${projectId}/sessions/${terminalId}`);
	const back = page.getByRole("main").getByRole("button", { name: "Search", exact: true });
	const search = page.getByRole("dialog");

	await back.click();
	await expect(search.getByRole("combobox")).toBeFocused();
	await expect(page.locator("main .xterm-helper-textarea")).toBeAttached();
	// The new terminal's own tries to take the caret must be over, or they hide a Search that gives it to nobody.
	await page.waitForTimeout(600);
	await page.keyboard.press("Escape");
	await expect(search).toHaveCount(0);
	await expect(page.locator("main .xterm-helper-textarea")).toBeFocused();
});

for (const [way, goBack] of [
	["its back link", (page: Page) => page.getByRole("main").getByRole("button", { name: "Home", exact: true }).click()],
	["Escape", (page: Page) => page.keyboard.press("Escape")],
] as const) {
	test(`renderer: ${way} on a swarm's page opened from Home gives its row the caret again @P0`, async ({ page }) => {
		await openApp(page, "/#/");
		const row = page.getByRole("main").getByRole("button", { name: new RegExp(goal) });
		await row.click();
		await expect(page.getByRole("heading", { name: goal })).toBeVisible();

		await goBack(page);

		await expect(row).toBeFocused();
		// The message box mounts beside the row and must not take the caret from it.
		await page.waitForTimeout(600);
		await expect(row).toBeFocused();
	});
}

test("renderer: a swarm's page opened from Home still returns there after Search opened another from it @P0", async ({ page }) => {
	const second = { ...swarm, id: "sw2", clientMessageId: "ao-task-2", goal: "Sort the list by author." };
	await openApp(page, "/#/", [swarm, second]);
	const main = page.getByRole("main");
	const row = main.getByRole("button", { name: new RegExp(goal) });
	await row.click();
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("author");
	await page.getByRole("dialog").getByRole("option", { name: new RegExp(second.goal) }).click();
	await expect(page.getByRole("heading", { name: second.goal })).toBeVisible();
	await main.getByRole("button", { name: "Search", exact: true }).click();
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(page.getByRole("dialog")).toHaveCount(0);

	await main.getByRole("button", { name: "Home", exact: true }).click();

	await expect(row).toBeFocused();
});

test("renderer: picking the swarm already on screen in Search only closes Search @P0", async ({ page }) => {
	await openApp(page, "/#/");
	const main = page.getByRole("main");
	const row = main.getByRole("button", { name: new RegExp(goal) });
	await row.click();
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("keyboard");
	await page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) }).click();
	await expect(page.getByRole("dialog")).toHaveCount(0);

	// One press leaves the page: nothing was put on top of its visit.
	await main.getByRole("button", { name: "Home", exact: true }).click();

	await expect(row).toBeFocused();
});

// Eight swarms match "size", two more than Search shows, and others do not.
const sized = Array.from({ length: 8 }, (_, index) => ({ ...swarm, id: `size${index}`, clientMessageId: `ao-size-${index}`, goal: `Check size ${index} of the covers.` }));
const others = Array.from({ length: 20 }, (_, index) => ({ ...swarm, id: `other${index}`, clientMessageId: `ao-other-${index}`, goal: `Sort shelf ${index} by author.` }));
const allMatches = (page: Page) => page.getByRole("dialog").getByRole("option", { name: "Search all swarms" });

/** The Swarms page with every match, its words in the find box and the caret there. */
async function expectAllSizes(page: Page) {
	await expect(page).toHaveURL((url) => url.hash === "#/swarms");
	await expect(page.getByRole("dialog")).toHaveCount(0);
	const main = page.getByRole("main");
	await expect(main.locator("[data-swarm]")).toHaveCount(sized.length);
	const find = main.getByRole("searchbox", { name: "Find a swarm" });
	await expect(find).toHaveValue("size");
	await expect(find).toBeFocused();
	await expect(find).toBeInViewport();
	// Search hands the caret back as it closes, which must not take it from here.
	await page.waitForTimeout(600);
	await expect(find).toBeFocused();
}

const openings = [
	["its shortcut", (page: Page) => page.keyboard.press("ControlOrMeta+k")],
	["its button", (page: Page) => page.getByRole("button", { name: /^Search/ }).first().click()],
] as const;
for (const [place, path] of [places[0], places[3]]) {
	for (const [way, openSearch] of openings) {
		test(`renderer: from ${place}, a Search opened by ${way} leads to every swarm its words match @P0`, async ({ page }) => {
			await openApp(page, path, [...sized, ...others]);
			await openSearch(page);
			await expect(page.getByRole("dialog").getByRole("combobox")).toBeFocused();
			await page.keyboard.type("size");
			await expect(allMatches(page)).toBeVisible();
			await expect(page.getByRole("dialog").getByRole("option", { name: /of the covers/ })).toHaveCount(6);

			// The arrows go round, so the last swarm row is reached either way.
			for (let press = 0; press < 12 && (await allMatches(page).getAttribute("aria-selected")) !== "true"; press++) await page.keyboard.press("ArrowDown");
			await expect(allMatches(page)).toHaveAttribute("aria-selected", "true");
			await page.keyboard.press("Enter");

			await expectAllSizes(page);
		});
	}
}

test("renderer: on the Swarms page, Search's words replace the filter, words and place left there @P0", async ({ page }) => {
	await openApp(page, "/#/swarms", [...sized, ...others]);
	const main = page.getByRole("main");
	await main.getByRole("button", { name: "Finished", exact: true }).click();
	await main.getByRole("searchbox").fill("author");
	await main.getByRole("button", { name: "Show all 20 past swarms" }).click();
	await main.locator("[data-swarm]").last().focus();
	await expect(main.getByRole("searchbox")).not.toBeInViewport();

	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("size");
	await allMatches(page).click();

	await expectAllSizes(page);
	await expect(main.getByRole("button", { name: "All", exact: true })).toHaveAttribute("aria-pressed", "true");
});

test("renderer: from a swarm's page that Search opened, the page of all matches leaves its way back to Search @P0", async ({ page }) => {
	await openApp(page, "/#/", [...sized, ...others]);
	const main = page.getByRole("main");
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("shelf 7");
	await page.getByRole("dialog").getByRole("option", { name: /Sort shelf 7/ }).click();
	await expect(page.getByRole("heading", { name: "Sort shelf 7 by author." })).toBeVisible();
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("size");
	await allMatches(page).click();
	await expectAllSizes(page);

	await page.goBack();
	await expect(page.getByRole("heading", { name: "Sort shelf 7 by author." })).toBeVisible();
	await main.getByRole("button", { name: "Search", exact: true }).click();

	await expect(page).toHaveURL((url) => url.hash === "#/");
	await expect(page.getByRole("dialog").getByRole("combobox")).toHaveValue("shelf 7");
});

// A reopened Search holds the caret against the message box only. Whatever else
// opens over it must work as it does over a Search opened by its shortcut.
const searches = [
	[
		"a Search opened by its shortcut",
		async (page: Page, path: string) => {
			await openApp(page, path);
			await page.keyboard.press("ControlOrMeta+k");
		},
	],
	[
		"a Search reopened by Back",
		async (page: Page, path: string) => {
			await openFromSearch(page, path);
			await page.getByRole("main").getByRole("button", { name: "Search", exact: true }).click();
		},
	],
] as const;
const over = [
	{
		what: "the shortcuts help",
		open: (page: Page) => page.keyboard.press("ControlOrMeta+/"),
		shown: (page: Page) => page.getByRole("dialog", { name: "Keyboard shortcuts" }),
	},
	{
		what: "the Quit dialog",
		open: (page: Page) => page.evaluate(() => (window as unknown as Desktop).quit()),
		shown: (page: Page) => page.getByRole("dialog", { name: "Quit Orchestrator?" }),
	},
	{
		what: "settings",
		open: (page: Page) => page.evaluate(() => (window as unknown as Desktop).settings()),
		shown: (page: Page) => page.getByRole("heading", { name: "General" }),
	},
	{
		what: "the model picker",
		open: (page: Page) => page.keyboard.press("ControlOrMeta+Shift+M"),
		shown: (page: Page) => page.getByRole("menu"),
	},
] as const;

for (const [place, path] of [
	["a session chat", chat],
	["New task", newTask],
] as const) {
	for (const [which, openSearch] of searches) {
		for (const { what, open, shown } of over) {
			test(`renderer: ${what} opens and works over ${which} on ${place} @P0`, async ({ page }) => {
				await openSearch(page, path);
				const words = page.getByPlaceholder("Search sessions, chats and commands");
				await expect(words).toBeFocused();
				await page.waitForTimeout(600);

				await open(page);

				await expect(shown(page)).toBeVisible();
				await expect(words).toHaveCount(0);
				// The page still answers, and keys reach what opened.
				await page.waitForTimeout(600);
				await expect(shown(page)).toBeVisible();
				// Settings is a page: its heading has the caret, not a layer around it.
				await expect.poll(() => shown(page).evaluate((node) => node.contains(document.activeElement))).toBe(true);
				await page.keyboard.press("Escape");
				await expect(shown(page)).toHaveCount(0);
				await expect(messageBox(page)).toBeFocused();
			});
		}
	}
}

test("renderer: picking a swarm or page from Search while Settings is open closes Settings @P0", async ({ page }) => {
	await openApp(page, "/#/");
	await page.evaluate(() => (window as unknown as Desktop).settings());
	const settingsHeading = page.getByRole("heading", { name: "General" });
	await expect(settingsHeading).toBeVisible();

	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("keyboard");
	await page.getByRole("dialog").getByRole("option", { name: new RegExp(goal) }).click();
	await expect(settingsHeading).toHaveCount(0);
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();

	await page.evaluate(() => (window as unknown as Desktop).settings());
	await expect(settingsHeading).toBeVisible();
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type("Long titles");
	await page.getByRole("dialog").getByRole("option", { name: /Long titles/ }).click();
	await expect(settingsHeading).toHaveCount(0);
	await expect(page).toHaveURL((url) => url.hash === chat.slice(1));
});

test("renderer: Escape in Settings opened over a swarm's page closes only Settings @P0", async ({ page }) => {
	await openFromSearch(page, "/#/");
	const swarmHeading = page.getByRole("heading", { name: goal });
	await expect(swarmHeading).toBeVisible();

	await page.evaluate(() => (window as unknown as Desktop).settings());
	const settingsHeading = page.getByRole("heading", { name: "General" });
	await expect(settingsHeading).toBeVisible();

	await page.keyboard.press("Escape");
	await expect(settingsHeading).toHaveCount(0);
	await expect(swarmHeading).toBeVisible();
	await expect(page).toHaveURL((url) => url.hash.includes(`/swarms/${swarm.id}`));
});

/** Settings from its sidebar button, then a row of Search. */
async function pickOverSettings(page: Page, words: string, row: RegExp) {
	await page.getByRole("button", { name: "Settings", exact: true }).click();
	await expect(page.getByRole("heading", { name: "General" })).toBeFocused();
	await page.keyboard.press("ControlOrMeta+k");
	await page.keyboard.type(words);
	await page.getByRole("dialog").getByRole("option", { name: row }).click();
	await expect(page.getByRole("dialog")).toHaveCount(0);
	await expect(page.getByRole("heading", { name: "General" })).toHaveCount(0);
}

test("renderer: a terminal session picked from Search over Settings gets what is typed @P0", async ({ page }) => {
	const handle = `${terminalId}/terminal_0`;
	await installFakeTerminalMux(page, { [handle]: "ready" });
	await openApp(page, "/#/");
	await pickOverSettings(page, "Short titles", /Short titles/);

	await expect(page.locator("main .xterm-helper-textarea")).toBeFocused();
	await page.keyboard.type("hi");
	await expect
		.poll(async () => (await page.evaluate(() => window.__aoFakeTerminalMux?.stats().inputs ?? {}))[handle]?.join(""))
		.toBe("hi");
});

test("renderer: only a Search pick keeps the keyboard from the Settings button @P0", async ({ page }) => {
	await openApp(page, "/#/");
	const settings = page.getByRole("button", { name: "Settings", exact: true });
	await pickOverSettings(page, "keyboard", new RegExp(goal));
	await expect(page.getByRole("heading", { name: goal })).toBeVisible();
	await expect(settings).not.toBeFocused();

	await settings.click();
	await expect(page.getByRole("heading", { name: "General" })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(settings).toBeFocused();
});
