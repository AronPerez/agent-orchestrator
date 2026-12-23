import { expect, test, type Locator, type Page } from "@playwright/test";
import { openQueue, panel, queue, waitingCalls } from "./support/decisions-queue";
import { installFakeAgent } from "./support/fake-bridge";

// Keyboard focus shows one ring on every control and a mouse click shows none
// (src/renderer/focus-ring.css). jsdom applies no stylesheet, so only computed
// styles in a real browser can check this.

test.use({ contextOptions: { reducedMotion: "reduce" } });

const NO_RING = { drawn: false, offset: 0 };

/** The outline the element draws, as the browser computed it. */
const ring = (target: Locator, pseudo?: "::before") =>
	target.evaluate((element, part) => {
		const { outlineStyle, outlineWidth, outlineColor, outlineOffset } = getComputedStyle(element, part);
		const drawn = outlineStyle === "solid" && outlineWidth === "2px" && !/^rgba\(0, 0, 0, 0\)$|\/ 0\)$/.test(outlineColor);
		return drawn ? { drawn, offset: parseFloat(outlineOffset) } : { drawn, offset: 0 };
	}, pseudo);

const style = (target: Locator, property: "boxShadow" | "borderTopColor" | "backgroundColor") =>
	target.evaluate((element, name) => getComputedStyle(element)[name], property);

/** How many pixels of the ring the containers around the element cut off. */
const clipped = (target: Locator) =>
	target.evaluate((element) => {
		const { outlineOffset, outlineWidth } = getComputedStyle(element);
		const reach = parseFloat(outlineOffset) + parseFloat(outlineWidth);
		const box = element.getBoundingClientRect();
		let most = 0;
		for (let parent = element.parentElement; parent; parent = parent.parentElement) {
			const { overflowX, overflowClipMargin } = getComputedStyle(parent);
			if (overflowX === "visible") continue;
			const edge = parent.getBoundingClientRect();
			const room = overflowX === "clip" ? parseFloat(overflowClipMargin) || 0 : 0;
			most = Math.max(most, edge.left - box.left + reach - room, box.right + reach - edge.right - room);
		}
		return Math.round(most);
	});

/** Presses a key until the target has focus, as a person using the keyboard would. */
async function pressTo(page: Page, target: Locator, key = "Tab", limit = 120) {
	await expect(target).toBeVisible();
	for (let presses = 0; presses < limit; presses += 1) {
		await page.keyboard.press(key);
		if (await target.evaluate((element) => element === document.activeElement)) return;
	}
	throw new Error(`${limit} presses of ${key} did not reach the control`);
}

const TITLE = "What should a blank invoice list say?";

const calls = () =>
	waitingCalls([TITLE, "Which column comes first?"]).map((call, index) => ({
		...call,
		context: "The list is blank until the first invoice goes out. A tour needs one more screen.",
		options: [
			{ label: "Explain how to send one", consequence: "One line of text.", recommended: true },
			{ label: "Open a short tour", consequence: "The extra screen comes first." },
		],
		ownerSessionId: `S${index + 1}`,
		ownerSessionName: "Invoice list",
		projectName: "billing-portal",
	}));

async function openCall(page: Page, theme?: "dark" | "light") {
	await openQueue(page, calls(), { theme });
	await queue(page).getByRole("button", { name: `Open ${TITLE}`, exact: true }).click();
	await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText(TITLE);
}

const choice = (page: Page) => panel(page).getByRole("button", { name: "Review Open a short tour" });
const send = (page: Page) => panel(page).getByRole("button", { name: "Send answer" });

test("focus ring: a button shows it for the keyboard and not for a click @P0", async ({ page }) => {
	await openCall(page);
	await pressTo(page, choice(page));
	expect(await ring(choice(page))).toEqual({ drawn: true, offset: 2 });

	// A press moves focus to the button without opening the review.
	await page.mouse.click(5, 895);
	await choice(page).hover();
	await page.mouse.down();
	await expect(choice(page)).toBeFocused();
	expect(await ring(choice(page))).toEqual(NO_RING);
	await page.mouse.up();
});

// Once Tab was pressed, the browser can count focus that code hands back as
// keyboard focus, so these two would show the ring after a click.
test("focus ring: Search shows none when the palette was closed with the mouse @P0", async ({ page }) => {
	await installFakeAgent(page);
	await page.goto("/#/projects/fake-proj");
	const search = page.getByRole("button", { name: /^Search/ }).first();
	const palette = page.getByRole("dialog", { name: "Command palette" });
	await pressTo(page, search);

	await search.click();
	await expect(palette.getByRole("combobox")).toBeFocused();
	await page.mouse.click(5, 895);
	await expect(palette).toHaveCount(0);
	await expect(search).toBeFocused();
	expect(await search.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
	expect(await ring(search)).toEqual(NO_RING);

	// The next key press brings it back at once.
	await page.keyboard.press("Shift");
	expect(await ring(search)).toMatchObject({ drawn: true });

	await search.click();
	await palette.getByRole("option", { name: "Toggle theme" }).click();
	await expect(palette).toHaveCount(0);
	await expect(search).toBeFocused();
	expect(await ring(search)).toEqual(NO_RING);
});

test("focus ring: the Decisions filter's frame shows none when a state was picked with the mouse @P0", async ({ page }) => {
	await openQueue(page, calls(), { path: "/#/decisions?view=list" });
	const filter = page.locator("[data-decision-filter]");
	const frame = filter.locator("..");
	await expect(filter).toBeVisible();
	await page.keyboard.press("Tab");
	const pick = async (state: string) => {
		await filter.click();
		await page.getByRole("option", { name: state }).click();
		await expect(filter).toBeFocused();
		expect(await filter.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
		expect(await ring(filter)).toEqual(NO_RING);
		expect(await ring(frame)).toEqual(NO_RING);
	};
	await pick("Needs you");
	await page.mouse.click(700, 895);
	await pick("All states");

	await page.keyboard.press("Shift");
	expect(await ring(filter)).toEqual(NO_RING);
	expect(await ring(frame)).toEqual({ drawn: true, offset: 2 });
});

test("focus ring: a raised button keeps its shadow under the ring @P0", async ({ page }) => {
	await openCall(page);
	await choice(page).click();
	const resting = await style(send(page), "boxShadow");
	expect(resting).not.toBe("none");
	await pressTo(page, send(page));
	expect(await ring(send(page))).toEqual({ drawn: true, offset: 2 });
	expect(await style(send(page), "boxShadow")).toBe(resting);
});

test("focus ring: a heading focused by the app after a key press shows none @P0", async ({ page }) => {
	await openCall(page);
	await pressTo(page, choice(page));
	await page.keyboard.press("Enter");
	const heading = panel(page).getByRole("heading", { name: "Review your answer" });
	await expect(heading).toBeFocused();
	expect(await heading.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
	expect(await ring(heading)).toEqual(NO_RING);
});

test("focus ring: a text field changes its edge and draws nothing else @P0", async ({ page }) => {
	await openCall(page);
	await choice(page).click();
	await panel(page).getByRole("button", { name: "Add a note (optional)" }).click();
	const field = panel(page).getByRole("textbox");
	await send(page).focus();
	const resting = await style(field, "borderTopColor");
	await field.click();
	await expect(field).toBeFocused();
	expect(await style(field, "borderTopColor")).not.toBe(resting);
	expect(await ring(field)).toEqual(NO_RING);
	expect(await style(field, "boxShadow")).toBe("none");
});

test("focus ring: a text field with no focus look of its own shows none, by keyboard or click @P0", async ({ page }) => {
	await openTree(page);
	const row = page.getByRole("treeitem", { name: "Open Invoice list", exact: true });
	await pressTo(page, row, "ArrowDown", 4);
	await page.keyboard.press("F2");
	const field = page.locator("[data-session-inline-editor]");
	await expect(field).toBeFocused();
	expect(await field.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
	expect(await ring(field)).toEqual(NO_RING);
	await field.click();
	await expect(field).toBeFocused();
	expect(await ring(field)).toEqual(NO_RING);
	expect(await style(field, "boxShadow")).toBe("none");
});

test("focus ring: arrow keys carry it through a list, once per row @P0", async ({ page }) => {
	await openQueue(page, calls(), { path: "/#/decisions?view=list" });
	const projects = page.getByRole("tree").filter({ hasText: "All projects" }).getByRole("treeitem");
	await pressTo(page, projects.first());
	expect(await ring(projects.first())).toEqual({ drawn: true, offset: -2 });
	await page.keyboard.press("ArrowDown");
	await expect(projects.nth(1)).toBeFocused();
	expect(await ring(projects.nth(1))).toEqual({ drawn: true, offset: -2 });

	// The list row draws the ring on its frame, not on the button inside it.
	const row = page.getByRole("listitem").filter({ hasText: TITLE }).first();
	const open = row.getByRole("button").first();
	await pressTo(page, open);
	expect(await ring(open)).toEqual(NO_RING);
	expect(await ring(row)).toEqual({ drawn: true, offset: -2 });
});

test("focus ring: a control whose wrapper draws the ring does not draw a second one @P0", async ({ page }) => {
	await installFakeAgent(page);
	await page.goto("/#/settings");
	const control = page.getByRole("switch", { name: "Use a sparkle for recommended choices" });
	await pressTo(page, control);
	expect(await ring(control.locator(".."))).toEqual({ drawn: true, offset: 2 });
	expect(await ring(control)).toEqual(NO_RING);
	// A switch with no such wrapper draws its own.
	const plain = page.getByRole("switch", { name: "Render math" });
	await pressTo(page, plain);
	expect(await ring(plain)).toEqual({ drawn: true, offset: 2 });
});

/** Tab reaches the sidebar's tree once; arrow keys move between its rows. */
async function openTree(page: Page) {
	await installFakeAgent(page, { expandProject: true, workers: [{ id: "invoice-list", title: "Invoice list" }] });
	await page.goto("/#/projects/fake-proj");
	await pressTo(page, page.getByRole("treeitem", { name: "Projects", exact: true }));
}

const projectRow = (page: Page) => page.getByRole("treeitem", { name: /^Open fake-proj/ });
const projectActions = (page: Page) => page.getByRole("button", { name: /Project actions for fake-proj/ });

test("focus ring: sidebar rows and row buttons gain an inset ring and rows keep their fill @P0", async ({ page }) => {
	await openTree(page);
	const row = page.getByRole("treeitem", { name: "Open Invoice list", exact: true });
	await pressTo(page, projectRow(page), "ArrowDown", 4);
	expect(await ring(projectRow(page))).toEqual({ drawn: true, offset: -2 });
	await pressTo(page, projectActions(page), "Tab", 4);
	expect(await ring(projectActions(page))).toEqual({ drawn: true, offset: -2 });

	await pressTo(page, projectRow(page), "Shift+Tab", 4);
	await pressTo(page, row, "ArrowDown", 4);
	expect(await ring(row)).toEqual({ drawn: true, offset: -2 });
	const fill = page.locator("[data-session-row]").filter({ has: row }).locator("[data-nav-row-highlight-idle]");
	await expect(fill).toHaveCSS("opacity", "1");
});

test("focus ring: a menu row keeps its fill and shows no ring @P0", async ({ page }) => {
	await openTree(page);
	await pressTo(page, projectRow(page), "ArrowDown", 4);
	await pressTo(page, projectActions(page), "Tab", 4);
	await page.keyboard.press("Enter");
	const item = page.getByRole("menuitem").first();
	await expect(item).toBeFocused();
	expect(await item.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
	expect(await ring(item)).toEqual(NO_RING);
	expect(await style(item, "backgroundColor")).not.toBe("rgba(0, 0, 0, 0)");
});

test("focus ring: a board card's ring follows the card's corner @P0", async ({ page }) => {
	await installFakeAgent(page, { workers: [{ id: "invoice-list", title: "Invoice list" }] });
	await page.goto("/#/projects/fake-proj");
	const card = page.getByTestId("board-session-card").first();
	const open = card.locator("> button").first();
	await pressTo(page, open);
	expect(await ring(open)).toEqual({ drawn: true, offset: -2 });
	const corner = await card.evaluate((element) => getComputedStyle(element).borderTopLeftRadius);
	expect(corner).not.toBe("0px");
	await expect(open).toHaveCSS("border-top-left-radius", corner);
});

const chatId = "focus-ring-chat";
const now = "2026-12-20T16:40:00Z";

const step = { kind: "activity", turnId: "turn-1", revision: 0, status: "completed", createdAt: now };

async function openChat(page: Page) {
	await installFakeAgent(page, { workers: [{ id: chatId, title: "Invoice list", mode: "chat" }] });
	await page.route(`**/api/v1/sessions/${chatId}/**`, (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path.endsWith("/conversation")) {
			return route.fulfill({
				json: {
					conversationId: `conversation-${chatId}`, sessionId: chatId, harness: "codex", mode: "chat", controller: "ready",
					latestSequence: 5, oldestSequence: 1, hasMoreBefore: false,
					turns: [{ id: "turn-1", state: "completed", requestedAt: now, startedAt: now, completedAt: now }],
					messages: [
						{ kind: "message", id: "m1", turnId: "turn-1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Write the text for a blank invoice list.", streaming: false, createdAt: now },
						{ kind: "message", id: "m2", turnId: "turn-1", sequence: 5, revision: 0, role: "assistant", origin: "agent", text: "Done. See [the guide](https://example.com/guide).", streaming: false, createdAt: now },
					],
					activities: [
						{ ...step, id: "a1", sequence: 2, activityKind: "command", summary: "npm test", detail: { command: "npm test", output: "12 passed", exitCode: 0 } },
						{ ...step, id: "a2", sequence: 3, activityKind: "mcp_tool", summary: "docs.search", providerItemId: "p2", detail: { server: "docs", tool: "search", result: "3 pages" } },
						{ ...step, id: "a3", sequence: 4, activityKind: "command", summary: "ls src", detail: { command: "ls src", output: "list.tsx", exitCode: 0, parentProviderItemId: "p2" } },
					],
					settings: {},
				},
			});
		}
		if (path.endsWith("/conversation/models")) return route.fulfill({ json: { models: [], selected: {} } });
		if (path.endsWith("/conversation/skills")) return route.fulfill({ json: { skills: [] } });
		if (path.endsWith("/workspace/files")) return route.fulfill({ json: { files: [], truncated: false } });
		if (path.endsWith("/interface-transition")) return route.fulfill({ json: { supported: true, targetMode: "tui" } });
		return route.fulfill({ status: 404, json: { error: { code: "NOT_FOUND", message: "not found" } } });
	});
	await page.goto(`/#/projects/fake-proj/sessions/${chatId}`);
	await expect(page.getByRole("log", { name: "Conversation" })).toBeVisible({ timeout: 30_000 });
}

test("focus ring: chat controls show it and the composer does not @P0", async ({ page }) => {
	await openChat(page);
	const chat = page.locator(".cursor-chat-surface");
	const composer = chat.locator(".cursor-chat-composer").getByRole("combobox").first();
	await composer.click();
	expect(await ring(composer)).toEqual(NO_RING);

	const link = chat.getByRole("link", { name: "the guide" });
	await pressTo(page, link, "Shift+Tab");
	expect(await ring(link)).toEqual({ drawn: true, offset: 2 });
	expect(await link.evaluate((element) => getComputedStyle(element).borderTopLeftRadius)).not.toBe("0px");

	// These rows' text starts at their edge, so the ring goes outside it.
	const worked = chat.locator("[data-turn-worked]").getByRole("button").first();
	await pressTo(page, worked, "Shift+Tab");
	expect(await ring(worked)).toEqual({ drawn: true, offset: 2 });
	await page.keyboard.press("Enter");
	const rows = chat.locator(".activity-summary-button, .activity-row-toggle");
	await pressTo(page, rows.first());
	await page.keyboard.press("Enter");
	const subagent = chat.getByRole("button", { name: "Subagent 1 step" });
	await expect(subagent).toBeVisible();
	for (const row of [rows.nth(1), subagent]) {
		await pressTo(page, row);
		expect(await ring(row)).toEqual({ drawn: true, offset: 2 });
		await expect.poll(() => clipped(row)).toBe(0);
	}

	const button = chat.locator(".cursor-chat-composer").getByRole("button", { name: "Add", exact: true });
	await pressTo(page, button);
	expect(await ring(button)).toMatchObject({ drawn: true });
});

test("focus ring: the Needs you divider lights its own line for the keyboard and draws no ring @P0", async ({ page }) => {
	await openCall(page);
	const divider = page.getByRole("separator", { name: "Resize decision list" });
	const line = divider.locator("[data-resize-line]");
	const opacity = () => line.evaluate((element) => getComputedStyle(element).opacity);
	const noRing = async () => {
		expect(await ring(divider)).toEqual(NO_RING);
		expect(await style(divider, "boxShadow")).toBe("none");
	};

	await pressTo(page, divider);
	await expect.poll(opacity).toBe("1");
	expect(await line.evaluate((element) => getComputedStyle(element).backgroundImage)).toBe("none");
	expect(await style(line, "backgroundColor")).not.toBe("rgba(0, 0, 0, 0)");
	await noRing();

	// Off the divider again, or its hover line stays lit.
	await page.mouse.click(5, 895);
	await divider.click();
	await page.mouse.move(5, 895);
	await expect.poll(opacity).toBe("0");
	await noRing();
});

// Tabs are pills on macOS only: there the pill draws the ring, elsewhere the tab does.
for (const [system, platform] of [["macOS", "MacIntel"], ["Linux", "Linux x86_64"]] as const) {
	test(`focus ring: a session tab shows one, inside its edge, on ${system} @P0`, async ({ page }) => {
		await page.addInitScript((name) => {
			for (const [key, value] of Object.entries({ platform: name, userAgent: name, userAgentData: { platform: name } })) {
				Object.defineProperty(navigator, key, { configurable: true, value });
			}
		}, platform);
		await openChat(page);
		const tab = page.locator("[data-terminal-tab-frame] > button").first();
		await pressTo(page, tab);
		const drawn = async () => [await ring(tab), await ring(tab.locator(".."), "::before")];
		const inside = { drawn: true, offset: -2 };
		expect(await drawn()).toEqual(system === "macOS" ? [NO_RING, inside] : [inside, NO_RING]);

		// A click on the control that already has keyboard focus takes it away.
		await tab.click();
		await expect(tab).toBeFocused();
		expect(await drawn()).toEqual([NO_RING, NO_RING]);
	});
}

for (const theme of ["dark", "light"] as const) {
	test(`focus ring: it stands out at least 3:1 in ${theme} @P0`, async ({ page }) => {
		await openCall(page, theme);
		await pressTo(page, choice(page));
		const ratios = await choice(page).evaluate((element) => {
			const context = document.createElement("canvas").getContext("2d", { willReadFrequently: true })!;
			const luminance = (...layers: string[]) => {
				context.clearRect(0, 0, 1, 1);
				for (const layer of layers) {
					context.fillStyle = layer;
					context.fillRect(0, 0, 1, 1);
				}
				const [r, g, b] = [...context.getImageData(0, 0, 1, 1).data].map((value) => {
					const part = value / 255;
					return part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
				});
				return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
			};
			const probe = document.body.appendChild(document.createElement("div"));
			const color = (value: string) => {
				probe.style.color = value;
				return getComputedStyle(probe).color;
			};
			const outline = getComputedStyle(element).outlineStyle === "solid" ? getComputedStyle(element).outlineColor : "transparent";
			const surfaces = ["--background", "--sidebar", "--card", "--popover"];
			const fills = ["transparent", "var(--color-interactive-hover)", "var(--color-interactive-active)"];
			return surfaces.flatMap((surface) => fills.map((fill) => {
				const under = [color("var(--background)"), color(`var(${surface})`), color(fill)];
				const [low, high] = [luminance(...under), luminance(...under, outline)].sort((a, b) => a - b);
				return (high! + 0.05) / (low! + 0.05);
			}));
		});
		expect(Math.min(...ratios)).toBeGreaterThanOrEqual(3);
	});
}

// Keys pressed inside an embedded page never reach the app, which last saw the click.
for (const [kind, sandbox] of [["the app's origin", null], ["a sandbox", "allow-scripts allow-forms"]] as const) {
	test(`focus ring: the first Tab out of an embedded page in ${kind} shows it @P0`, async ({ page }) => {
		await openCall(page);
		await choice(page).evaluate((element, rules) => {
			const frame = document.createElement("iframe");
			frame.title = "Made-up page";
			if (rules !== null) frame.setAttribute("sandbox", rules);
			frame.srcdoc = "<button>Inside the page</button>";
			element.before(frame);
		}, sandbox);
		const inside = page.frameLocator('iframe[title="Made-up page"]').getByRole("button");
		const clickInside = async () => {
			await page.mouse.click(5, 895);
			await inside.click();
			await expect(inside).toBeFocused();
		};

		await clickInside();
		await page.keyboard.press("Tab");
		await expect(choice(page)).toBeFocused();
		expect(await ring(choice(page))).toEqual({ drawn: true, offset: 2 });

		await clickInside();
		await choice(page).focus();
		expect(await ring(choice(page))).toEqual(NO_RING);
		await clickInside();
		await choice(page).hover();
		await page.mouse.down();
		await expect(choice(page)).toBeFocused();
		expect(await ring(choice(page))).toEqual(NO_RING);
		await page.mouse.up();
	});
}

test("focus ring: a chat row keeps its ring's room when its fold or its copy slot changes classes @P0", async ({ page }) => {
	await openChat(page);
	const chat = page.locator(".cursor-chat-surface");
	await chat.locator(".cursor-chat-composer").getByRole("combobox").first().click();
	const worked = chat.locator("[data-turn-worked]").getByRole("button").first();
	await pressTo(page, worked, "Shift+Tab");
	await page.keyboard.press("Enter");
	const rows = chat.locator(".activity-summary-button, .activity-row-toggle");
	await pressTo(page, rows.first());
	await page.keyboard.press("Enter");
	const row = rows.nth(1);
	await expect(row).toBeVisible();
	await row.evaluate((element) => element.closest(".overflow-hidden")!.classList.add("min-w-0"));
	await pressTo(page, row);
	expect(await ring(row)).toEqual({ drawn: true, offset: 2 });
	await expect.poll(() => clipped(row)).toBe(0);

	await page.keyboard.press("Enter");
	const copy = chat.getByRole("button", { name: "Copy command" });
	await copy.locator("..").evaluate((element) => element.classList.replace("w-0", "basis-0"));
	await pressTo(page, copy);
	expect(await ring(copy)).toEqual({ drawn: true, offset: -2 });
});

async function openRepositoryPicker(page: Page) {
	await installFakeAgent(page);
	await page.addInitScript(() => {
		const ao = (window as unknown as { ao: Record<string, Record<string, unknown>> }).ao;
		ao.cloud.getSession = async () => ({ user: { id: "user_e2e", email: "e2e@example.test", displayName: "E2E" }, organizations: [] });
		const repositories = Array.from({ length: 12 }, (_, index) => ({ githubRepositoryId: `repo-${index}`, fullName: `example-org/invoice-app-${index + 1}`, isPrivate: false, isArchived: false }));
		ao.cloudCp.request = async ({ path }: { path: string }) => {
			const route = path.split("?")[0]!;
			const body = route.endsWith("/me")
				? { user: { id: "user_e2e", email: "e2e@example.test", displayName: "E2E" }, organizations: [{ id: "org-e2e", displayName: "Example", offering: { kind: "b2c", sandboxProviders: [], defaultSandboxProvider: "" } }] }
				: route.endsWith("/github/installations")
					? { installations: [{ id: "installation-e2e", accountLogin: "example-org", status: "active", syncStatus: "ready" }] }
					: route.endsWith("/github/repositories")
						? { items: repositories, page: { hasMore: false } }
						: undefined;
			return { status: body ? 200 : 404, headers: { "content-type": "application/json" }, body: JSON.stringify(body ?? {}) };
		};
	});
	await page.route("http://127.0.0.1:8080/api/v1/settings", (route) => route.fulfill({ json: { cloudEnabled: true, localEnabled: true, cloudControlPlaneUrl: "https://cloud.e2e.test" } }));
	await page.goto("/");
	await page.getByRole("button", { name: "New project", exact: true }).first().click();
	await page.getByRole("dialog").getByRole("button", { name: /Cloud/ }).click();
}

test("focus ring: the searchable picker's chosen row shows it for the keyboard and not for a click @P0", async ({ page }) => {
	await openRepositoryPicker(page);
	const picker = page.getByRole("combobox", { name: "Select a repository" });
	await picker.click();
	await page.getByRole("option", { name: "example-org/invoice-app-2" }).click();
	await picker.click();
	const chosen = page.getByRole("option", { name: "example-org/invoice-app-2" });
	await expect(chosen).toHaveAttribute("aria-selected", "true");

	await chosen.hover();
	await page.mouse.down();
	await expect(chosen).toBeFocused();
	expect(await ring(chosen)).toEqual(NO_RING);
	await page.mouse.move(5, 895);
	await page.mouse.up();

	await page.getByRole("textbox", { name: "Search repositories" }).focus();
	await pressTo(page, chosen);
	expect(await ring(chosen)).toEqual({ drawn: true, offset: -2 });
	await page.keyboard.press("Tab");
	expect(await ring(page.getByRole("option", { name: "example-org/invoice-app-3" }))).toEqual({ drawn: true, offset: -2 });
	expect(await ring(chosen)).toEqual(NO_RING);
});
