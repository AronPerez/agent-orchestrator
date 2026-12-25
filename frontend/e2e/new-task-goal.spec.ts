import { expect, test } from "@playwright/test";
import { openNewTask } from "./support/new-task-goal";

const NEEDS_LIMIT = "Add a time limit, or clear the goal.";

test("ordinary Chat readiness leaves an editable draft until a new explicit send @T0", async ({ page, baseURL }, info) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	const states: unknown[] = [];
	const snapshot = async () => {
		const state = await page.evaluate(() => ({ draft: JSON.parse(localStorage.getItem("ao.chat.draft:new-chat%3Alocal") ?? "{}"), index: JSON.parse(localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}") }));
		states.push(state);
		return state;
	};
	try {
		await expect.poll(() => fixture.projectLoaded && fixture.permissionReads > 0).toBe(true);
		await fixture.task.fill("Add a size filter");
		await expect(fixture.sendButton).toBeDisabled();
		await fixture.task.press("Enter");
		await fixture.task.press("Enter");
		await expect(fixture.task).toHaveAttribute("contenteditable", "true");
		const before = await snapshot();
		expect(before.draft.composer.delivery).toBeUndefined();
		expect(before.draft.composer.text).toBe("Add a size filter");
		expect(before.index).toEqual({});
		expect(fixture.requests).toHaveLength(0);
		await page.reload();
		await expect(fixture.task).toHaveAttribute("contenteditable", "true");
		await expect(fixture.task).toContainText("Add a size filter");
		await fixture.task.fill("Add a size filter after reload");
		await fixture.task.press("Enter");
		const ready = page.waitForResponse((response) => new URL(response.url()).pathname === "/api/v1/agents/chat/permission-modes" && response.status() === 200);
		fixture.releasePermissions();
		await ready;
		await expect(fixture.sendButton).toBeEnabled();
		expect(fixture.requests).toHaveLength(0);
		expect((await snapshot()).draft.composer.delivery).toBeUndefined();
		await fixture.sendButton.click();
		const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
		await expect(retry).toBeEnabled();
		expect(fixture.requests).toHaveLength(1);
		const first = fixture.requests[0];
		expect(first.clientRequestId).toEqual(expect.any(String));
		expect(first.brief).toBe("Add a size filter after reload");
		expect(first.mode).not.toBe("tui");
		await retry.click();
		await expect.poll(() => fixture.requests.length).toBe(2);
		expect(fixture.requests[1]).toEqual(first);
		expect(fixture.rawRequests[1]).toBe(fixture.rawRequests[0]);
		expect((await snapshot()).draft.composer.delivery.clientMessageId).toBe(first.clientRequestId);
		expect(fixture.blocked).toEqual([]);
		expect(fixture.pageErrors).toEqual([]);
	} finally {
		fixture.releasePermissions();
		await info.attach("ordinary-readiness.json", { body: Buffer.from(JSON.stringify({ states, requests: fixture.requests, rawRequests: fixture.rawRequests, blocked: fixture.blocked, pageErrors: fixture.pageErrors })), contentType: "application/json" });
	}
});

for (const followUp of ["", "Keep the old order"]) {
	test(`a reload while a send waits for its project leaves an unsent, editable draft${followUp ? " with what was typed since" : ""} @T0`, async ({ page, baseURL }) => {
		const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, holdProject: true });
		try {
			fixture.releasePermissions();
			await expect.poll(() => fixture.projectLoaded).toBe(true);
			await fixture.task.fill("Add a size filter");
			await expect(fixture.sendButton).toBeEnabled();
			await fixture.task.press("Enter");
			await expect(fixture.task).not.toContainText("Add a size filter");
			if (followUp) await fixture.task.fill(followUp);
			await page.reload();
			await expect(fixture.task).toContainText("Add a size filter");
			await expect(fixture.task).toContainText(followUp);
			await expect(fixture.task).toHaveAttribute("contenteditable", "true");
			await expect(page.getByRole("button", { name: "Retry message safely", exact: true })).toHaveCount(0);
			expect(fixture.requests).toHaveLength(0);
			fixture.releaseProject();
			await expect(fixture.sendButton).toBeEnabled();
			await fixture.sendButton.click();
			await expect.poll(() => fixture.requests.length).toBe(1);
			expect(fixture.requests[0]).toMatchObject({ brief: followUp ? `Add a size filter\n\n${followUp}` : "Add a size filter" });
			expect(fixture.pageErrors).toEqual([]);
		} finally {
			fixture.releaseProject();
		}
	});
}

test("ordinary Chat retry details must be saved before the first launch @T0", async ({ page, baseURL }, info) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect(fixture.sendButton).toBeEnabled();
	await page.locator('input[type="file"]').first().setInputFiles({ name: "retained.txt", mimeType: "text/plain", buffer: Buffer.from("Keep these original file bytes") });
	await expect(page.getByText("retained.txt", { exact: true }).first()).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await page.evaluate(() => {
		const original = Storage.prototype.setItem;
		Storage.prototype.setItem = function (key, value) {
			if (key === "ao.newTask.pendingLaunch.v1") throw new DOMException("Boundary storage denial", "QuotaExceededError");
			return original.call(this, key, value);
		};
	});
	await fixture.sendButton.click();
	await expect(page.getByText("This exact draft and its recovery ID couldn’t be saved locally. Nothing was sent. Restore local storage and try again.", { exact: true })).toBeVisible();
	await expect(fixture.task).toHaveAttribute("contenteditable", "true");
	await expect(fixture.task).toContainText("Add a size filter");
	await expect(page.getByText("retained.txt", { exact: true }).first()).toBeVisible();
	expect(fixture.requests).toHaveLength(0);
	const state = await page.evaluate(() => JSON.parse(localStorage.getItem("ao.chat.draft:new-chat%3Alocal") ?? "{}"));
	expect(state.composer.delivery).toBeUndefined();
	expect(state.composer.text).toBe("Add a size filter");
	await info.attach("ordinary-save-failure-boundary.json", { body: Buffer.from(JSON.stringify({ state, requests: fixture.requests })), contentType: "application/json" });
});

test("a new task sends the goal and time limit picked under it @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page);
	await task.click();
	await page.keyboard.type("Add a size filter");
	await expect(goalButton).toHaveAttribute("aria-expanded", "false");
	await expect(limit).toBeHidden();

	await goalButton.click();
	await expect(goal).toBeFocused();
	await expect(limit).toBeDisabled();
	await page.keyboard.type("Ship the size filter");
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(page.getByRole("alert")).toHaveText(NEEDS_LIMIT);
	await expect(sendButton).toBeDisabled();

	// Escape closes only the list, not the page.
	await limit.click();
	await expect(page.getByRole("listbox")).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(page.getByRole("listbox")).toBeHidden();
	await expect(goal).toHaveValue("Ship the size filter");

	await limit.click();
	await page.getByRole("option", { name: "2 hours" }).click();
	await expect(page.getByRole("alert")).toBeHidden();
	// A press on the label or the goal keeps the caret there, not in the task.
	await goal.click();
	await expect(goal).toBeFocused();
	await sendButton.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests).toHaveLength(1);
	expect(requests[0]).toMatchObject({ brief: "Add a size filter", goal: "Ship the size filter", timeboxSeconds: 7200 });

	// The address changes before the session's page is drawn; leave only once it is.
	await expect(page.getByText("Next message you send will be queued")).toBeVisible();
	await page.goto("/#/new?project=storefront");
	await expect(goalButton).toBeVisible();
	await expect(goal).toBeHidden();
});

test("a refused task comes back with its goal and time limit @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page, {
		refusal: { code: "INVALID_WORKER_CONTRACT", message: "goal and timeboxSeconds are not supported" },
	});
	await task.click();
	await page.keyboard.type("Add a size filter");
	await goalButton.click();
	await page.keyboard.type("Ship the size filter");
	await limit.click();
	await page.getByRole("option", { name: "30 minutes" }).click();
	await sendButton.click();

	await expect(page.getByRole("alert")).toContainText("goal and timeboxSeconds are not supported");
	await expect(task).toHaveText("Add a size filter");
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toHaveText("30 minutes");
	await page.reload();
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toHaveText("30 minutes");

	await sendButton.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests.map(({ goal: sent, timeboxSeconds }) => ({ sent, timeboxSeconds }))).toEqual([
		{ sent: "Ship the size filter", timeboxSeconds: 1800 },
		{ sent: "Ship the size filter", timeboxSeconds: 1800 },
	]);
});

test("a start that got no answer is retried with the same goal, time limit and request @T0", async ({ page }) => {
	const { requests, workerId, task, goalButton, goal, limit, sendButton } = await openNewTask(page, { loseFirstAnswer: true });
	await task.click();
	await page.keyboard.type("Add a size filter");
	await goalButton.click();
	await page.keyboard.type("Ship the size filter");
	await limit.click();
	await page.getByRole("option", { name: "1 hour" }).click();
	await sendButton.click();

	// It may have started, so the pair can be read but no longer changed.
	const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
	await expect(retry).toBeEnabled();
	await expect(goal).toBeDisabled();
	await expect(goal).toHaveValue("Ship the size filter");
	await expect(limit).toBeDisabled();
	await expect(limit).toHaveText("1 hour");

	await retry.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests).toHaveLength(2);
	expect(requests[1]).toEqual(requests[0]);
	expect(requests[1]).toMatchObject({ goal: "Ship the size filter", timeboxSeconds: 3600 });
});

test("the goal and time limit fit a 640 px window without sideways scroll @T0", async ({ page }) => {
	await page.setViewportSize({ width: 640, height: 720 });
	const { goalButton, goal, limit } = await openNewTask(page);
	await goalButton.click();
	await page.keyboard.type("Ship the size filter with every size the storefront lists today");
	for (const field of [goal, limit]) {
		const box = (await field.boundingBox())!;
		expect(box.x).toBeGreaterThanOrEqual(0);
		expect(box.x + box.width).toBeLessThanOrEqual(640);
	}
	const overflowing = await goal.evaluate((field) => {
		const out: string[] = [];
		for (let element: HTMLElement | null = field.parentElement; element; element = element.parentElement) {
			if (element.scrollWidth > element.clientWidth + 1 && getComputedStyle(element).overflowX !== "visible") out.push(element.className);
		}
		return out;
	});
	expect(overflowing).toEqual([]);
});

for (const failure of ["lost", "server"] as const) {
	test(`Terminal fallback keeps its full request through ${failure}, refusal and renderer reload @T0`, async ({ page, baseURL }, info) => {
		const fixture = await openNewTask(page, { terminalRecovery: { failure, baseURL: baseURL! } });
		const { requests, rawRequests, uploads, task, goalButton, goal, limit, sendButton } = fixture;
		const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
		const terminal = page.getByRole("button", { name: "Create as Terminal UI", exact: true });
		const states: unknown[] = [];
		const capture = async (name: string) => {
			states.push({ name, requests: requests.length, uploads: uploads.length, goalDisabled: await goal.isDisabled(), limitDisabled: await limit.isDisabled(), retryEnabled: await retry.isEnabled(), browserStorage: await page.context().storageState({ indexedDB: true }), ...await page.evaluate(() => ({
				url: location.hash,
				text: document.querySelector("main")?.textContent,
				storage: Object.fromEntries(Object.keys(localStorage).filter((key) => /draft|pendingLaunch/i.test(key)).map((key) => [key, localStorage.getItem(key)])),
			})) });
			await info.attach(`${name}.png`, { body: await page.screenshot(), contentType: "image/png" });
		};
		const locked = async () => {
			await expect(retry).toBeEnabled();
			await expect(goal).toBeDisabled();
			await expect(goal).toHaveValue("Release the size filter");
			await expect(limit).toBeDisabled();
			await expect(limit).toHaveText("1 hour");
			await expect(task).toHaveAttribute("contenteditable", "false");
			await expect(sendButton).toBeHidden();
			await expect(terminal).toBeHidden();
			await expect(page.getByRole("button", { name: "Agent, model and reasoning effort for the next message", exact: true })).toBeDisabled();
			await expect(page.getByRole("button", { name: "Approval policy for the next turn", exact: true })).toBeDisabled();
		};
		try {
			await task.fill("Add a size filter");
			await goalButton.click();
			await goal.fill("Ship the size filter");
			await limit.click();
			await page.getByRole("option", { name: "30 minutes", exact: true }).click();
			await sendButton.click();
			await expect(terminal).toBeEnabled();
			expect(requests).toHaveLength(1);
			expect(requests[0]).toMatchObject({ brief: "Add a size filter", goal: "Ship the size filter", timeboxSeconds: 1800 });
			await task.fill("Add a size filter for the shop");
			await goal.fill("Release the size filter");
			await limit.click();
			await page.getByRole("option", { name: "1 hour", exact: true }).click();
			await page.getByRole("button", { name: "Approval policy for the next turn", exact: true }).click();
			await page.getByRole("menuitemradio", { name: /^Ask for approval/ }).click();
			await page.locator('input[type="file"]').setInputFiles([
				{ name: "goal-inline.txt", mimeType: "text/plain", buffer: Buffer.from("Keep these exact inline bytes") },
				{ name: "goal-large.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(10 * 1024 * 1024 + 1, 71) },
			]);
			await expect(page.getByText("goal-inline.txt", { exact: true }).first()).toBeVisible();
			await expect(page.getByText("goal-large.bin", { exact: true }).first()).toBeVisible();
			await expect(terminal).toBeEnabled();
			await fixture.releasePreparation();
			await terminal.click();
			await locked();
			expect(requests).toHaveLength(2);
			const b = requests[1];
			expect(b.clientRequestId).not.toBe(requests[0].clientRequestId);
			expect(b.clientRequestId).toMatch(/^[0-9a-f-]{36}$/i);
			expect(b).toMatchObject({ mode: "tui", agent: "codex", approvalMode: "accept-edits", goal: "Release the size filter", timeboxSeconds: 3600, taskPreparation: "goal-prepared-1" });
			expect(b.brief).toContain("Add a size filter for the shop");
			expect(b).not.toHaveProperty("branch");
			expect(uploads).toEqual([{ bytes: 10 * 1024 * 1024 + 1, uploadId: "goal-upload-1" }]);
			expect(b.attachments).toEqual([
				{ mimeType: "text/plain", data: Buffer.from("Keep these exact inline bytes").toString("base64") },
				{ mimeType: "application/octet-stream", uploadId: "goal-upload-1" },
			]);
			await capture("terminal-uncertain");
			await retry.click();
			await expect(page.getByText("The retry was refused; the original outcome is unknown", { exact: false }).first()).toBeVisible();
			await locked();
			expect(requests).toHaveLength(3);
			expect(requests[2].clientRequestId).toBe(b.clientRequestId);
			expect(requests[2]).toEqual(b);
			expect(rawRequests[2]).toBe(rawRequests[1]);
			await capture("retry-refused");
			await page.reload();
			await locked();
			expect(requests).toHaveLength(3);
			await capture("renderer-reloaded");
			await retry.click();
			await expect.poll(() => requests.length).toBe(5);
			await locked();
			for (let index = 2; index < requests.length; index++) {
				expect(requests[index].clientRequestId).toBe(b.clientRequestId);
				expect(requests[index]).toEqual(b);
				expect(rawRequests[index]).toBe(rawRequests[1]);
			}
			expect(uploads).toHaveLength(1);
			expect(fixture.blocked).toEqual([]);
			expect(fixture.pageErrors).toEqual([]);
			await capture("reload-and-capability-retries");
		} finally {
			const classification = requests.filter((request) => request.mode === "tui").length >= 2 ? "terminal-payloads-captured" : "setup-or-reachability-failure-before-second-terminal-payload";
			await info.attach("terminal-requests-and-state.json", { body: Buffer.from(JSON.stringify({ classification, failure, requests, rawRequests, uploads, states, blocked: fixture.blocked, pageErrors: fixture.pageErrors }, null, 2)), contentType: "application/json" });
			await info.attach("final-ui.png", { body: await page.screenshot(), contentType: "image/png" });
		}
	});
}
