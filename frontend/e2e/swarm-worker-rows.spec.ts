import { expect, test, type Page } from "@playwright/test";
import { agentReadiness } from "../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./support/fake-bridge";

const projectId = "reading-list";
const sessionId = "reading-list-worker";
const at = "2026-03-04T10:00:00Z";

/** As long as a suggested task can be: several lines of the message box. */
const LONG_TASK =
	"Add a JSON export of the reading list to the server: an endpoint that returns the full list as valid JSON with a suitable content type and a download filename. Follow the existing routing and data access patterns, handle an empty list, and add or update tests if the project has them. Keep the names the web page already uses for each field, say in the reply which files changed, and note anything left out. Do not change the web page styling or the README.";
/** Short enough to leave room to spare where fonts run wider than here. */
const SHORT_TASK = "Write a short install guide in the README.";

type Place = "New task" | "session chat";
const SUGGEST_FAILED = "The agent could not be reached.";

type Suggesting = "off" | "fails" | "works once, then fails";

async function startSwarm(page: Page, place: Place, width: number, height: number, suggesting: Suggesting = "off") {
	let runs = 0;
	await page.emulateMedia({ reducedMotion: "reduce" });
	await page.setViewportSize({ width, height });
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [{ id: sessionId, provider: "codex", title: "Long titles", mode: "chat" }] });
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		const conversation = `/api/v1/sessions/${sessionId}/conversation`;
		let json: unknown = { status: "ok" };
		if (pathname === "/api/v1/settings") json = { defaultSessionMode: "chat", chatHarnesses: ["codex"] };
		else if (pathname === "/api/v1/agents/chat/permission-modes") json = { agents: [{ agent: "codex", modes: ["default", "auto"] }] };
		else if (pathname.startsWith("/api/v1/agents/readiness")) json = { agents: [agentReadiness("codex", "Codex")] };
		else if (pathname === `/api/v1/projects/${projectId}`) json = { status: "ok", project: { id: projectId, agent: "codex", config: { worker: { agent: "codex" } }, workerSuggestions: suggesting !== "off" } };
		else if (pathname === "/api/v1/swarms") json = { swarms: [] };
		else if (pathname.endsWith("/worker-suggestions")) {
			if (suggesting !== "works once, then fails" || runs++ > 0) return route.fulfill({ status: 500, json: { error: "internal", code: "INTERNAL", message: SUGGEST_FAILED } });
			json = { workers: Array.from({ length: 3 }, () => ({ agent: "codex", task: LONG_TASK })) };
		}
		else if (pathname.endsWith("/draft")) json = { contentJson: "" };
		else if (pathname === `${conversation}/models`) json = { models: [], selected: {} };
		else if (pathname === `${conversation}/skills`) json = { skills: [] };
		else if (pathname === conversation) {
			json = {
				conversationId: "conversation-reading", sessionId, harness: "codex", mode: "chat", controller: "ready",
				latestSequence: 1, oldestSequence: 1, hasMoreBefore: false,
				turns: [{ id: "t1", state: "completed", requestedAt: at, startedAt: at, completedAt: at }],
				messages: [{ kind: "message", id: "m1", turnId: "t1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Where are the titles drawn?", streaming: false, createdAt: at }],
				activities: [], settings: {},
			};
		}
		await route.fulfill({ json });
	});
	await page.goto(place === "New task" ? `/#/new?project=${projectId}` : `/#/projects/${projectId}/sessions/${sessionId}`);
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	await expect(page.getByRole("menu")).toHaveCount(0);
	const goal = page.getByRole("combobox", { name: "Message the agent" });
	// The workers show once there is a goal.
	await goal.fill("Add a JSON export, a dark mode switch and an install guide to the reading list app.");

	const rows = page.getByTestId("swarm-worker-rows");
	const list = rows.getByRole("list");
	const send = page.getByRole("button", { name: /^Send/ });
	const marker = page.getByRole("button", { name: "Swarm mode is on. Turn it off" });
	const add = rows.getByRole("button", { name: "Add worker" });
	const tasks = rows.locator("textarea");
	const addWorkers = async (count: number, task = LONG_TASK) => {
		for (let added = 0; added < count; added++) {
			await add.click();
			await tasks.last().fill(task);
		}
	};
	// A person cannot scroll a box that hides its overflow, but a test click can. Undo that,
	// so that "in view" means in view for a person.
	const settle = () => list.evaluate((node) => {
		for (let up = node.parentElement; up; up = up.parentElement) up.scrollTop = 0;
	});
	const expectSendInView = async () => {
		await expect(async () => {
			await settle();
			await expect(send).toBeInViewport({ ratio: 1, timeout: 0 });
			await expect(marker).toBeInViewport({ ratio: 1, timeout: 0 });
		}).toPass({ timeout: 5_000 });
	};
	const scrolls = () => list.evaluate((node) => getComputedStyle(node).overflowY === "auto" && node.scrollHeight > node.clientHeight + 1);
	const failed = page.getByRole("alert").filter({ hasText: SUGGEST_FAILED });
	const expectFailedInView = async () => {
		await expect(async () => {
			await settle();
			await expect(failed).toBeInViewport({ ratio: 1, timeout: 0 });
		}).toPass({ timeout: 5_000 });
	};
	return { goal, list, send, add, tasks, addWorkers, expectSendInView, scrolls, failed, expectFailedInView };
}

for (const place of ["New task", "session chat"] as const) {
	for (const [width, height, count] of [[960, 640, 4], [960, 640, 8], [1440, 923, 8], [390, 844, 3]] as const) {
		test(`${place}: ${count} workers at ${width}x${height} leave Send and Swarm in view @T0`, async ({ page }) => {
			const swarm = await startSwarm(page, place, width, height);
			await swarm.addWorkers(count);
			await swarm.expectSendInView();
			expect(await swarm.scrolls()).toBe(true);
		});
	}

	for (const [width, height] of [[960, 640], [1440, 923]] as const) {
		test(`${place}: the word that suggesting failed stays in view over a long list at ${width}x${height} @T0`, async ({ page }) => {
			const swarm = await startSwarm(page, place, width, height, "fails");
			await swarm.addWorkers(8);
			const listHeight = () => swarm.list.evaluate((list) => list.clientHeight);
			await page.getByRole("button", { name: "Suggest workers" }).click();
			await swarm.expectFailedInView();
			await swarm.expectSendInView();
			// Dismissed, the list takes the room back.
			const held = await listHeight();
			await swarm.failed.getByRole("button", { name: "Dismiss" }).click();
			await expect(swarm.failed).toHaveCount(0);
			await expect.poll(listHeight).toBeGreaterThan(held);
		});
	}

	test(`${place}: the word that suggesting again failed stays in view over suggested rows @T0`, async ({ page }) => {
		const swarm = await startSwarm(page, place, 960, 640, "works once, then fails");
		await expect(swarm.tasks).toHaveCount(3);
		await swarm.goal.fill("Add an import from the same JSON file to the reading list app.");
		await page.getByRole("button", { name: "Suggest again" }).click();
		await swarm.expectFailedInView();
		await swarm.expectSendInView();
	});

	for (const [width, height, count] of [[960, 640, 3], [1440, 923, 4]] as const) {
		test(`${place}: ${count} workers that fit at ${width}x${height} are left as they are @T0`, async ({ page }) => {
			const swarm = await startSwarm(page, place, width, height);
			await swarm.addWorkers(count, SHORT_TASK);
			await swarm.expectSendInView();
			expect(await swarm.list.evaluate((node) => [node.style.maxHeight, node.style.overflowY, node.scrollHeight - node.clientHeight])).toEqual(["", "", 0]);
		});
	}

	test(`${place}: a row reached by Tab or Shift+Tab, or added, comes into view @T0`, async ({ page }) => {
		const swarm = await startSwarm(page, place, 960, 640);
		// What is wrong with the row or the control that has the focus: nothing, when both are whole in the list.
		const cut = () => swarm.list.evaluate((list) => {
			const row = document.activeElement?.closest("li");
			if (!row || !list.contains(row)) return "the focus left the rows";
			const outer = list.getBoundingClientRect();
			const own = row.getBoundingClientRect();
			const number = Array.from(list.children).indexOf(row) + 1;
			const control = document.activeElement as HTMLElement;
			if (own.top < outer.top - 1 || own.bottom > outer.bottom + 1) return `row ${number} is cut, at its ${control.tagName.toLowerCase()}`;
			const style = getComputedStyle(control);
			// The ring is drawn this far past the control's edge, and the list cuts off what reaches past its own.
			const reach = style.outlineStyle === "none" ? 0 : Math.max(0, parseFloat(style.outlineWidth) + parseFloat(style.outlineOffset));
			const drawn = control.getBoundingClientRect();
			const sides = [
				drawn.left - reach < outer.left - 0.5 && "left",
				drawn.right + reach > outer.left + list.clientWidth + 0.5 && "right",
				drawn.top - reach < outer.top - 0.5 && "top",
				drawn.bottom + reach > outer.top + list.clientHeight + 0.5 && "bottom",
			].filter(Boolean);
			return sides.length ? `the ring of row ${number}'s ${control.tagName.toLowerCase()} is cut: ${sides.join(", ")}` : "";
		});

		// Added one at a time, so one of them is the first to make the list scroll.
		let count = 0;
		while (count < 12 && !(await swarm.scrolls())) {
			await swarm.add.click();
			await expect(swarm.tasks.nth(count)).toBeFocused();
			expect(await cut()).toBe("");
			await swarm.tasks.nth(count++).fill(LONG_TASK);
		}
		expect(await swarm.scrolls()).toBe(true);
		await swarm.addWorkers(6 - count);
		await swarm.list.evaluate((list) => { list.scrollTop = 0; });
		await swarm.add.click();
		await expect(swarm.tasks.nth(6)).toBeFocused();
		expect(await cut()).toBe("");
		await swarm.tasks.nth(6).fill(LONG_TASK);

		// Each row holds three stops: its agent, its task and its remove button.
		const walk = async (key: string, stops: number) => {
			const wrong: string[] = [];
			for (let stop = 0; stop < stops; stop++) {
				await page.keyboard.press(key);
				const what = await cut();
				if (what) wrong.push(`${key} ${stop + 1}: ${what}`);
			}
			return wrong;
		};
		await swarm.tasks.first().click();
		expect.soft(await walk("Tab", 6 * 3)).toEqual([]);
		await expect(swarm.tasks.nth(6)).toBeFocused();
		expect.soft(await walk("Shift+Tab", 6 * 3)).toEqual([]);
		await expect(swarm.tasks.first()).toBeFocused();

		// From outside the list too: down from the goal, and back up from the button under the list.
		await swarm.list.evaluate((list) => { list.scrollTop = list.scrollHeight; });
		await swarm.goal.focus();
		expect(await walk("Tab", 1)).toEqual([]);
		await swarm.list.evaluate((list) => { list.scrollTop = 0; });
		await swarm.add.focus();
		await page.keyboard.press("Shift+Tab");
		expect(await cut()).toBe("");

		// Only the list scrolled: nothing around it moved.
		expect(await swarm.list.evaluate((list) => {
			let moved = 0;
			for (let up = list.parentElement; up; up = up.parentElement) moved += up.scrollTop;
			return moved;
		})).toBe(0);
		await swarm.expectSendInView();
	});

	test(`${place}: the list follows the window, a longer goal and typing in a task @T0`, async ({ page }) => {
		const swarm = await startSwarm(page, place, 1440, 923);
		await swarm.addWorkers(4);
		expect(await swarm.scrolls()).toBe(false);

		await page.setViewportSize({ width: 960, height: 640 });
		await swarm.expectSendInView();
		expect(await swarm.scrolls()).toBe(true);

		await swarm.goal.fill(Array.from({ length: 8 }, (_, line) => `Line ${line + 1} of a long goal.`).join("\n"));
		await swarm.expectSendInView();

		// The row being written stays in the list's view as it grows, and so does a new one.
		const inList = () => swarm.tasks.last().evaluate((node) => {
			const list = node.closest("ul")!.getBoundingClientRect();
			const own = node.getBoundingClientRect();
			// The box keeps a little room under its last line.
			return own.bottom <= list.bottom + 8 && own.bottom > list.top;
		});
		await swarm.tasks.last().click();
		// To the end of the text, on any system.
		await page.keyboard.press("ControlOrMeta+a");
		await page.keyboard.press("ArrowRight");
		await page.keyboard.type(" And keep the export in step with the list.".repeat(3));
		expect(await inList()).toBe(true);
		await swarm.add.click();
		await expect(swarm.tasks.last()).toBeFocused();
		expect(await inList()).toBe(true);
		await swarm.expectSendInView();

		await page.setViewportSize({ width: 1440, height: 2400 });
		await expect.poll(swarm.scrolls).toBe(false);
	});
}
