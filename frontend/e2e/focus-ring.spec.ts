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

/** Presses a key until the target has focus, as a person using the keyboard would. */
async function pressTo(page: Page, target: Locator, key = "Tab", limit = 120) {
	await expect(target).toBeVisible();
	for (let presses = 0; presses < limit; presses += 1) {
		await page.keyboard.press(key);
		if (await target.evaluate((element) => element === document.activeElement)) return;
	}
	throw new Error(`${limit} presses of ${key} did not reach the control`);
}

async function openCall(page: Page, theme?: "dark" | "light") {
	await openQueue(page, waitingCalls(["Which empty state?", "Which sort order?"]), { theme });
	await queue(page).getByRole("button", { name: "Open Which empty state?", exact: true }).click();
	await expect(panel(page).getByRole("heading", { level: 2 })).toHaveText("Which empty state?");
}

const choice = (page: Page) => panel(page).getByRole("button", { name: "Review Show suggestions" });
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

test("focus ring: a text field that does not change shows it @P0", async ({ page }) => {
	await openCall(page);
	// Stand-ins for the find bars, comment boxes and searches that sit bare in a row or a box.
	await page.evaluate(() => {
		document.body.insertAdjacentHTML("beforeend", `<div style="position:fixed;inset:auto 0 0;z-index:9999">
			<input aria-label="Bare" class="bg-transparent outline-none">
			<div class="focus-within:border-ring"><input aria-label="In a box that changes" class="bg-transparent outline-none"></div>
		</div>`);
	});
	const bare = page.getByRole("textbox", { name: "Bare" });
	await bare.focus();
	expect(await ring(bare)).toEqual({ drawn: true, offset: 2 });
	const boxed = page.getByRole("textbox", { name: "In a box that changes" });
	await boxed.focus();
	expect(await ring(boxed)).toEqual(NO_RING);
});

test("focus ring: arrow keys carry it through a list, once per row @P0", async ({ page }) => {
	await openQueue(page, waitingCalls(["Which empty state?", "Which sort order?"]), { path: "/#/decisions?view=list" });
	const projects = page.getByRole("tree").filter({ hasText: "All projects" }).getByRole("treeitem");
	await pressTo(page, projects.first());
	expect(await ring(projects.first())).toEqual({ drawn: true, offset: -2 });
	await page.keyboard.press("ArrowDown");
	await expect(projects.nth(1)).toBeFocused();
	expect(await ring(projects.nth(1))).toEqual({ drawn: true, offset: -2 });

	// The list row draws the ring on its frame, not on the button inside it.
	const row = page.getByRole("listitem").filter({ hasText: "Which empty state?" }).first();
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
	await installFakeAgent(page, { expandProject: true, workers: [{ id: "atlas", title: "Atlas" }] });
	await page.goto("/#/projects/fake-proj");
	await pressTo(page, page.getByRole("treeitem", { name: "Projects", exact: true }));
}

const projectRow = (page: Page) => page.getByRole("treeitem", { name: /^Open fake-proj/ });
const projectActions = (page: Page) => page.getByRole("button", { name: /Project actions for fake-proj/ });

test("focus ring: sidebar rows and row buttons gain an inset ring and rows keep their fill @P0", async ({ page }) => {
	await openTree(page);
	const row = page.getByRole("treeitem", { name: "Open Atlas", exact: true });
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
	await installFakeAgent(page, { workers: [{ id: "atlas", title: "Atlas" }] });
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

async function openChat(page: Page) {
	await installFakeAgent(page, { workers: [{ id: chatId, title: "Empty state", mode: "chat" }] });
	await page.route(`**/api/v1/sessions/${chatId}/**`, (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path.endsWith("/conversation")) {
			return route.fulfill({
				json: {
					conversationId: `conversation-${chatId}`, sessionId: chatId, harness: "codex", mode: "chat", controller: "ready",
					latestSequence: 2, oldestSequence: 1, hasMoreBefore: false,
					turns: [{ id: "turn-1", state: "completed", requestedAt: now, startedAt: now, completedAt: now }],
					messages: [
						{ kind: "message", id: "m1", turnId: "turn-1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Build the empty state.", streaming: false, createdAt: now },
						{ kind: "message", id: "m2", turnId: "turn-1", sequence: 2, revision: 0, role: "assistant", origin: "agent", text: "Done. See [the guide](https://example.com/guide).", streaming: false, createdAt: now },
					],
					activities: [], settings: {},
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
	expect(await ring(link)).toMatchObject({ drawn: true });

	const button = chat.locator(".cursor-chat-composer").getByRole("button", { name: "Add", exact: true });
	await pressTo(page, button);
	expect(await ring(button)).toMatchObject({ drawn: true });

	// The tab strip clips what is drawn outside a tab, so its pill draws the ring inside.
	const tab = page.locator("[data-terminal-tab-frame] > button").first();
	await pressTo(page, tab);
	expect(await ring(tab)).toEqual(NO_RING);
	expect(await ring(tab.locator(".."), "::before")).toEqual({ drawn: true, offset: -2 });
});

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
