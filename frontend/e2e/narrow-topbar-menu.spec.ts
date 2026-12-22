import { expect, test, type Locator, type Page } from "@playwright/test";
import { installFakeAgent } from "./support/fake-bridge";
import { installFakeTerminalMux } from "./support/fake-terminal-mux";

const systems = [
	{ name: "macOS", platform: "MacIntel", hint: "macOS", find: "Meta+f", userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" },
	{ name: "Linux", platform: "Linux x86_64", hint: "Linux", find: "Control+f", userAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36" },
] as const;

const bar = (page: Page) => page.locator('[data-telemetry-zone="board.topbar"]');
const menuButton = (page: Page) => bar(page).getByRole("button", { name: "More actions", exact: true });
const searchField = (page: Page) => bar(page).getByRole("searchbox", { name: "Search through board" });
const cards = (page: Page) => page.getByTestId("board-session-card");

/** Whether all of a page title's text shows, clear of the window buttons before it and the page's controls after it. */
const titleState = (page: Page, selector: string) => page.locator(selector).evaluate((title) => {
	const label = title.querySelector("span")!;
	const box = title.getBoundingClientRect();
	const nav = document.querySelector('[data-slot="titlebar-nav"]')!.getBoundingClientRect();
	const after = [...title.closest("header")!.querySelectorAll("button, input"), ...document.querySelectorAll('[data-testid="panel-topbar-controls"] button')]
		.map((control) => control.getBoundingClientRect())
		.filter((control) => control.width > 0);
	return {
		shownWhole: label.clientWidth > 0 && label.scrollWidth <= label.clientWidth,
		underWindowButtons: box.left < nav.right,
		underControls: after.some((control) => control.left < label.getBoundingClientRect().right && control.top < box.bottom && control.bottom > box.top),
	};
});
const whole = { shownWhole: true, underWindowButtons: false, underControls: false };

for (const system of systems) {
	test.describe(system.name, () => {
		test.use({ userAgent: system.userAgent });

		const open = async (page: Page, path: string, width: number) => {
			await page.setViewportSize({ width, height: 900 });
			await page.emulateMedia({ reducedMotion: "reduce" });
			await page.addInitScript((hint) => {
				Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: hint }), configurable: true });
			}, system.hint);
			await installFakeAgent(page, {
				platform: system.platform,
				projectId: "paper-lantern",
				workers: [{ id: "filter-chips", title: "Filter chips" }, { id: "checkout-copy", title: "Checkout copy" }],
			});
			await page.goto(path);
		};
		const openBoard = async (page: Page, width: number) => {
			await open(page, "/#/projects/paper-lantern", width);
			await expect(cards(page)).toHaveCount(2, { timeout: 20_000 });
		};

		for (const surface of ["worker chat", "orchestrator chat", "terminal"] as const) {
			test(`a narrow ${surface} keeps its session tab and project menu reachable @P0`, async ({ page }) => {
				const projectId = "paper-lantern";
				const title = "Lantern navigation across a long session title";
				const workerId = "lantern-session";
				const sessionId = surface === "orchestrator chat" ? `${projectId}-orchestrator` : workerId;
				await page.setViewportSize({ width: 390, height: 900 });
				await page.emulateMedia({ reducedMotion: "reduce" });
				await installFakeAgent(page, { platform: system.platform, projectId, projectName: projectId, workers: [{ id: workerId, title, mode: surface === "terminal" ? "tui" : "chat" }] });
				await installFakeTerminalMux(page, { [`${workerId}/terminal_0`]: "Lantern terminal ready" });
				await page.addInitScript((hint) => {
					Object.defineProperty(navigator, "userAgentData", { get: () => ({ platform: hint }), configurable: true });
					const agent = window.__aoFakeAgent!;
					const snapshot = agent.snapshot;
					agent.snapshot = () => snapshot().map((item) => {
						const workspace = item as { sessions: Array<Record<string, unknown>> };
						return { ...workspace, sessions: workspace.sessions.map((session) => session.kind === "orchestrator" ? { ...session, mode: "chat" } : session) };
					});
				}, system.hint);
				await page.route("**/api/v1/sessions/*/conversation{,?*}", (route) => route.fulfill({ json: { conversationId: "lantern-navigation", sessionId, harness: "codex", mode: "chat", controller: "ready", latestSequence: 0, oldestSequence: 0, hasMoreBefore: false, turns: [], messages: [], activities: [], settings: {} } }));
				await page.route("**/api/v1/sessions/*/conversation/models", (route) => route.fulfill({ json: { models: [], selected: {} } }));
				await page.route("**/api/v1/sessions/*/conversation/skills", (route) => route.fulfill({ json: { skills: [] } }));
				await page.goto(`/#/projects/${projectId}/sessions/${sessionId}`);
				const tab = page.getByTestId("session-topbar-host").locator("[data-session-tab]");
				await expect(tab).toBeVisible();
				await expect.poll(() => tab.evaluate((element) => {
					const strip = element.closest("[data-tab-scroll-region]")!.getBoundingClientRect();
					const select = element.querySelector("[data-terminal-tab-select]")!;
					const avatar = select.firstElementChild!.getBoundingClientRect();
					const label = select.lastElementChild!.getBoundingClientRect();
					const menu = element.querySelector('[aria-label="Session actions"]')!.getBoundingClientRect();
					return {
						avatar: avatar.width > 0 && avatar.left >= strip.left && avatar.right <= strip.right,
						title: Math.min(label.right, strip.right) - Math.max(label.left, strip.left) > 8,
						menu: menu.width > 0 && menu.left >= strip.left && menu.right <= strip.right && menu.right <= innerWidth,
					};
				})).toEqual({ avatar: true, title: true, menu: true });
				await expect(tab.locator("[data-terminal-tab-select] img").first()).toBeVisible();
				const menu = tab.getByRole("button", { name: "Session actions", exact: true });
				await expect(menu).toBeVisible();
				await menu.click();
				await expect(page.getByRole("menu")).toBeVisible();
				if (surface === "orchestrator chat") {
					await expect(page.getByRole("menuitem", { name: "Board", exact: true })).toBeVisible();
					await expect(page.getByRole("menuitem", { name: "New task", exact: true })).toBeVisible();
				} else {
					await expect(page.getByRole("menuitem", { name: /^Open orchestrator/ })).toBeVisible();
				}
			});
		}

		test("a narrow board keeps its title and puts its buttons in one menu @P0", async ({ page }) => {
			await openBoard(page, 1440);
			for (const width of [1440, 768]) {
				await page.setViewportSize({ width, height: 900 });
				await expect(searchField(page), `${width}px`).toBeVisible();
				await expect(bar(page).getByRole("button", { name: "New task", exact: true })).toBeVisible();
				await expect(bar(page).getByRole("button", { name: /^Orchestrator/ })).toBeVisible();
				await expect(menuButton(page)).toHaveCount(0);
			}
			for (const width of [767, 620, 390]) {
				await page.setViewportSize({ width, height: 900 });
				await expect(menuButton(page), `${width}px`).toBeVisible();
				await expect(bar(page).getByRole("button")).toHaveCount(1);
				await expect(searchField(page)).toHaveCount(0);
				await expect.poll(() => titleState(page, '[data-testid="board-topbar-label"]'), { message: `${width}px` }).toEqual(whole);
			}
		});

		test("each row of a narrow board's menu does what its button does @P0", async ({ page }) => {
			await openBoard(page, 390);
			await menuButton(page).click();
			await page.getByRole("menuitem", { name: "Search through board" }).click();
			await expect(searchField(page)).toBeFocused();
			await page.keyboard.type("checkout");
			await expect(cards(page)).toHaveCount(1);
			await searchField(page).blur();
			await expect(searchField(page)).toHaveValue("checkout");
			await searchField(page).fill("");
			await expect(cards(page)).toHaveCount(2);

			await menuButton(page).click();
			await page.getByRole("menuitem", { name: /^Open orchestrator/ }).click();
			await expect(page).toHaveURL(/sessions\/paper-lantern-orchestrator/);

			await page.goto("/#/projects/paper-lantern");
			await menuButton(page).click();
			await page.getByRole("menuitem", { name: "New task" }).click();
			await expect(page).toHaveURL(/#\/new\?project=paper-lantern/);
		});

		test("a narrow board's menu and search work from the keyboard @P0", async ({ page }) => {
			await openBoard(page, 390);
			await menuButton(page).focus();
			await page.keyboard.press("Enter");
			await expect(page.getByRole("menuitem", { name: /^Open orchestrator/ })).toBeFocused();
			await page.keyboard.press("ArrowDown");
			await expect(page.getByRole("menuitem", { name: "New task" })).toBeFocused();
			await page.keyboard.press("Escape");
			await expect(page.getByRole("menu")).toHaveCount(0);
			await expect(menuButton(page)).toBeFocused();

			await page.keyboard.press("Enter");
			await page.keyboard.press("End");
			await expect(page.getByRole("menuitem", { name: "Search through board" })).toBeFocused();
			await page.keyboard.press("Enter");
			await expect(searchField(page)).toBeFocused();
			await page.keyboard.press("Escape");
			await expect(searchField(page)).toHaveCount(0);
			await expect(menuButton(page)).toBeFocused();

			await page.keyboard.press(system.find);
			await expect(searchField(page)).toBeFocused();
		});

		test("a narrow board's open search covers no other control and moves nothing sideways @P0", async ({ page }) => {
			await openBoard(page, 767);
			for (const width of [767, 620, 390]) {
				await page.setViewportSize({ width, height: 900 });
				await menuButton(page).click();
				await page.getByRole("menuitem", { name: "Search through board" }).click();
				await expect(searchField(page)).toBeFocused();
				await expect.poll(() => titleState(page, '[data-testid="board-topbar-label"]'), { message: `${width}px` }).toEqual(whole);
				expect(await searchField(page).evaluate((field) => {
					const box = field.getBoundingClientRect();
					const controls = [...document.querySelectorAll('[data-slot="titlebar-nav"] button, [data-testid="panel-topbar-controls"] button, [data-telemetry-zone="board.topbar"] button')]
						.map((control) => control.getBoundingClientRect())
						.filter((control) => control.width > 0);
					let scrolled = 0;
					for (let parent = field.parentElement; parent; parent = parent.parentElement) scrolled += parent.scrollLeft;
					return {
						covers: controls.some((control) => control.left < box.right && control.right > box.left && control.top < box.bottom && control.bottom > box.top),
						insideWindow: box.left >= 0 && box.right <= innerWidth,
						scrolled,
					};
				}), `${width}px`).toEqual({ covers: false, insideWindow: true, scrolled: 0 });
				await page.keyboard.press("Escape");
				await expect(searchField(page)).toHaveCount(0);
			}
		});

		test("one click lands while a narrow board's empty search is open @P0", async ({ page }) => {
			await openBoard(page, 390);
			await menuButton(page).click();
			await page.getByRole("menuitem", { name: "Search through board" }).click();
			await expect(searchField(page)).toBeFocused();
			const fleet = page.getByRole("button", { name: "Fleet", exact: true });
			await fleet.click();
			await expect(fleet).toHaveAttribute("aria-pressed", "true");
			await expect(searchField(page)).toHaveCount(0);
		});

		test("a narrow board's title shortens only the machine's name and gives it in full in a tooltip @P0", async ({ page }) => {
			await page.route("**/box/api/v1/**", (route) => {
				const { pathname } = new URL(route.request().url());
				if (pathname.endsWith("/projects")) return route.fulfill({ json: { projects: [{ id: "paper-lantern", name: "paper-lantern", path: "/repos/paper-lantern", kind: "single_repo" }] } });
				if (pathname.endsWith("/sessions")) return route.fulfill({ json: { sessions: [] } });
				return route.fulfill({ status: 404, json: {} });
			});
			await openBoard(page, 390);
			await page.addInitScript(() => {
				localStorage.setItem("ao.remoteHosts", "true");
				const base = `${location.origin}/box`;
				const machine = { hostId: "build-server", label: "Build server Frankfurt 02", url: base, base };
				const { ao } = window as unknown as { ao: { remotes: Record<string, unknown> } };
				Object.assign(ao.remotes, { list: async () => [machine], connect: async () => machine });
			});
			await page.goto("/#/host/build-server/project/paper-lantern");
			await page.reload();
			const title = page.getByTestId("board-topbar-label");
			const machine = title.getByText("Build server Frankfurt 02");
			const tooltip = page.getByRole("tooltip");
			const isCut = (text: Locator) => text.evaluate((node) => node.scrollWidth > node.clientWidth);
			await expect(machine).toBeVisible({ timeout: 20_000 });

			expect(await title.evaluate((node) => {
				const word = document.createRange();
				word.selectNodeContents(document.createTreeWalker(node, NodeFilter.SHOW_TEXT).nextNode()!);
				return { text: word.toString(), whole: word.getBoundingClientRect().right <= node.getBoundingClientRect().right };
			})).toEqual({ text: "Board", whole: true });
			await title.hover();
			await expect(tooltip).toHaveText("Board · Build server Frankfurt 02");
			expect(await isCut(machine)).toBe(true);
			// Hover never reaches a part of the macOS window's drag area.
			await expect(machine.locator("..")).toHaveCSS("-webkit-app-region", "no-drag");
			await page.mouse.move(195, 700);
			await expect(tooltip).toHaveCount(0);
			await title.focus();
			await expect(tooltip).toHaveText("Board · Build server Frankfurt 02");

			await page.setViewportSize({ width: 767, height: 900 });
			await expect.poll(() => isCut(machine)).toBe(false);
			await expect(tooltip).toHaveCount(0);
			await expect(title).not.toHaveAttribute("tabindex");
		});

		test("another page's title is clear of the window buttons in a narrow window @P0", async ({ page }) => {
			await open(page, "/#/automations", 620);
			await expect(page.getByRole("heading", { level: 1, name: "Automations", exact: true })).toBeVisible({ timeout: 20_000 });
			for (const width of [620, 390]) {
				await page.setViewportSize({ width, height: 900 });
				await expect.poll(() => titleState(page, "header h1"), { message: `${width}px` }).toEqual(whole);
			}
		});
	});
}
