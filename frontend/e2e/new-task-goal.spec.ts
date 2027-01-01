import { expect, test, type Page } from "@playwright/test";
import { openNewTask, showNewSidebar, startInNewFolder } from "./support/new-task-goal";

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

test("leaving while a send waits for its project hands the text back, with nothing to confirm or send later @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, holdProject: true });
	try {
		fixture.releasePermissions();
		await expect.poll(() => fixture.projectLoaded).toBe(true);
		await fixture.task.fill("Add a size filter");
		await expect(fixture.sendButton).toBeEnabled();
		await fixture.task.press("Enter");
		await expect(fixture.task).not.toContainText("Add a size filter");
		// Home is a New task page of its own, open before the first one's wait has ended.
		await page.evaluate(() => { location.hash = "#/?project=storefront"; });
		await expect(fixture.task).toContainText("Add a size filter");
		await expect(fixture.task).toHaveAttribute("contenteditable", "true");
		await expect(page.getByText(/delivery wasn’t confirmed/)).toHaveCount(0);
		fixture.releaseProject();
		await expect(fixture.sendButton).toBeEnabled();
		expect(fixture.requests).toHaveLength(0);
		await expect(page.getByText(/delivery wasn’t confirmed/)).toHaveCount(0);
		expect(fixture.pageErrors).toEqual([]);
	} finally {
		fixture.releaseProject();
	}
});

test("ordinary Chat retry details must be saved before the first launch @T0", async ({ page, baseURL }, info) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, swarm: true });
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
	const warning = page.getByText("This exact draft and its recovery ID couldn’t be saved locally. Nothing was sent. Restore local storage and try again.", { exact: true });
	await expect(warning).toBeVisible();
	await expect(fixture.task).toHaveAttribute("contenteditable", "true");
	await expect(fixture.task).toContainText("Add a size filter");
	await expect(page.getByText("retained.txt", { exact: true }).first()).toBeVisible();
	expect(fixture.requests).toHaveLength(0);
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	const swarmOff = page.getByRole("button", { name: "Swarm mode is on. Turn it off" });
	await expect(swarmOff).toBeVisible();
	await expect(warning).toBeVisible();
	await swarmOff.click();
	await expect(warning).toBeVisible();
	await expect(fixture.task).toContainText("Add a size filter");
	await expect(page.getByText("retained.txt", { exact: true }).first()).toBeVisible();
	expect(fixture.requests).toHaveLength(0);
	const state = await page.evaluate(() => JSON.parse(localStorage.getItem("ao.chat.draft:new-chat%3Alocal") ?? "{}"));
	expect(state.composer.delivery).toBeUndefined();
	expect(state.composer.text).toBe("Add a size filter");
	await info.attach("ordinary-save-failure-boundary.json", { body: Buffer.from(JSON.stringify({ state, requests: fixture.requests })), contentType: "application/json" });
});

const PIXEL = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
const PICTURE = { name: "filter.png", mimeType: "image/png", buffer: Buffer.from(PIXEL, "base64") };
const TEXT = { name: "sizes.txt", mimeType: "text/plain", buffer: Buffer.from("Small, medium, large") };
const inline = (file: typeof TEXT) => ({ mimeType: file.mimeType, data: file.buffer.toString("base64") });
const NOT_SAVED = "This exact draft and its recovery ID couldn’t be saved locally. Nothing was sent. Restore local storage and try again.";

const attach = (page: Page, ...files: (typeof TEXT)[]) => page.locator('input[type="file"]').first().setInputFiles(files);
const removeButton = (page: Page, file: typeof TEXT) => page.getByRole("button", { name: `Remove ${file.name}`, exact: true });

/** The names of the files whose copies would survive a reload. */
const copies = (page: Page) => page.evaluate(async () => {
	if (!(await indexedDB.databases()).some(({ name }) => name === "ao-new-task-files")) return [];
	const answer = <T>(request: IDBRequest<T>) => new Promise<T>((resolve, reject) => {
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
	const database = await answer(indexedDB.open("ao-new-task-files"));
	const files = await answer(database.transaction("files").objectStore("files").getAll()) as { file: File }[];
	database.close();
	return files.map(({ file }) => file.name).sort();
});

type Copying = "works" | "waits" | "fails" | "deleted";
const setCopying = (page: Page, copying: Copying) => page.evaluate((next) => { (window as unknown as { __copying: Copying }).__copying = next; }, copying);

/** Starts the page with copies that wait, or that fail as they do on a full disk, until `setCopying`. "deleted" fails only the picked file itself, as the app does once it is gone from disk; a private browser context would not. */
const startCopying = (page: Page, copying: Copying) => page.addInitScript((initial) => {
	const state = window as unknown as { __copying: Copying };
	state.__copying = initial;
	const put = IDBObjectStore.prototype.put;
	let picked: File | undefined;
	IDBObjectStore.prototype.put = function (...args) {
		const request = put.apply(this, args);
		if (this.transaction.db.name !== "ao-new-task-files") return request;
		picked ??= args[0].file;
		const hold = () => { if (state.__copying === "waits") this.count().onsuccess = hold; };
		if (state.__copying === "fails" || (state.__copying === "deleted" && args[0].file === picked)) this.transaction.abort();
		else hold();
		return request;
	};
}, copying);

for (const file of [{ kind: "picture", ...PICTURE }, { kind: "text file", ...TEXT }]) {
	const { kind, ...upload } = file;
	test(`a ${kind} attached before the workspace is ready survives a reload and is retried once @T0`, async ({ page, baseURL }) => {
		const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
		fixture.releasePermissions();
		await fixture.task.fill("Add a size filter");
		await page.locator('input[type="file"]').first().setInputFiles(upload);
		const tile = page.getByRole("button", { name: `Remove ${file.name}`, exact: true });
		await expect(tile).toBeVisible();
		await expect(fixture.sendButton).toBeEnabled();
		await fixture.sendButton.click();
		const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
		await expect(retry).toBeEnabled();
		expect(fixture.requests).toHaveLength(1);
		expect(fixture.requests[0].attachments).toEqual([{ mimeType: file.mimeType, data: file.buffer.toString("base64") }]);
		await page.reload();
		await expect(fixture.task).toContainText("Add a size filter");
		await expect(retry).toBeEnabled();
		await retry.click();
		await expect.poll(() => fixture.requests.length).toBe(2);
		expect(fixture.rawRequests[1]).toBe(fixture.rawRequests[0]);
		expect(fixture.pageErrors).toEqual([]);
	});
}

test("files are retried after a reload in their order, a large one as the upload already made @T0", async ({ page, baseURL }) => {
	const large = { name: "catalog.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(10 * 1024 * 1024 + 1, 7) };
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await attach(page, TEXT, large, PICTURE);
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
	await expect(retry).toBeEnabled();
	expect(fixture.requests[0].attachments).toEqual([inline(TEXT), { mimeType: large.mimeType, uploadId: "goal-upload-1" }, inline(PICTURE)]);
	await page.reload();
	await retry.click();
	await expect.poll(() => fixture.requests.length).toBe(2);
	expect(fixture.rawRequests[1]).toBe(fixture.rawRequests[0]);
	expect(fixture.uploads).toEqual([{ bytes: large.buffer.length, uploadId: "goal-upload-1" }]);
	expect(fixture.pageErrors).toEqual([]);
});

test("files on an unsent new task come back after a reload and go with it @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await attach(page, PICTURE, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await page.reload();
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(page.locator(`img[src="data:image/png;base64,${PIXEL}"]`)).toBeVisible();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0].attachments).toEqual([inline(PICTURE), inline(TEXT)]);
	expect(fixture.pageErrors).toEqual([]);
});

test("a removed file's copy goes at once, and the rest once the retried task starts @T0", async ({ page }) => {
	const fixture = await openNewTask(page, { loseFirstAnswer: true });
	await fixture.task.fill("Add a size filter");
	await attach(page, PICTURE, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	expect(await copies(page)).toEqual([PICTURE.name, TEXT.name]);
	await removeButton(page, PICTURE).click();
	await expect.poll(() => copies(page)).toEqual([TEXT.name]);
	await fixture.sendButton.click();
	const retry = page.getByRole("button", { name: "Retry message safely", exact: true });
	await expect(retry).toBeEnabled();
	await page.reload();
	await expect(retry).toBeEnabled();
	expect(await copies(page)).toEqual([TEXT.name]);
	await retry.click();
	await expect(page).toHaveURL(new RegExp(`/sessions/${fixture.workerId}`));
	expect(fixture.requests).toHaveLength(2);
	await expect.poll(() => copies(page)).toEqual([]);
});

test("a file the box keeps through a change of project keeps its copy @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await page.evaluate(() => { location.hash = "#/new?project=warehouse"; });
	await expect(page).toHaveURL(/project=warehouse/);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await page.reload();
	await expect(fixture.task).toContainText("Add a size filter");
	await expect(removeButton(page, TEXT)).toBeVisible();
	expect(await copies(page)).toEqual([TEXT.name]);
	expect(fixture.pageErrors).toEqual([]);
});

test("neither Send nor Enter sends a new task while its file is still being copied @T0", async ({ page, baseURL }) => {
	await startCopying(page, "waits");
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect(fixture.sendButton).toBeEnabled();
	await attach(page, TEXT);
	await expect(fixture.sendButton).toBeDisabled();
	await fixture.task.press("Enter");
	await fixture.task.pressSequentially(" for shoes");
	await expect(fixture.task).toContainText("Add a size filter for shoes");
	await page.waitForTimeout(300);
	expect(fixture.requests).toHaveLength(0);
	await setCopying(page, "works");
	await expect(fixture.sendButton).toBeEnabled();
	expect(fixture.requests).toHaveLength(0);
	await fixture.task.press("Enter");
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ brief: "Add a size filter for shoes", attachments: [inline(TEXT)] });
	expect(fixture.pageErrors).toEqual([]);
});

for (const press of ["Send", "Enter"]) {
	test(`${press} after a failed copy sends nothing and copies again, and the next one sends @T0`, async ({ page, baseURL }) => {
		await startCopying(page, "fails");
		const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
		const send = () => press === "Send" ? fixture.sendButton.click() : fixture.task.press("Enter");
		fixture.releasePermissions();
		await fixture.task.fill("Add a size filter");
		await attach(page, TEXT);
		await expect(removeButton(page, TEXT)).toBeVisible();
		await expect(fixture.sendButton).toBeEnabled();
		for (const copying of ["fails", "works"] as const) {
			await setCopying(page, copying);
			await send();
			await expect(page.getByText(NOT_SAVED)).toBeVisible();
			await expect(fixture.sendButton).toBeEnabled();
			await expect(fixture.task).toContainText("Add a size filter");
			await expect(removeButton(page, TEXT)).toBeVisible();
			await expect(page.getByText(TEXT.buffer.toString())).toBeVisible();
			expect(fixture.requests).toHaveLength(0);
			expect(await copies(page)).toEqual(copying === "fails" ? [] : [TEXT.name]);
		}
		await send();
		await expect.poll(() => fixture.requests.length).toBe(1);
		await expect(page.getByText(NOT_SAVED)).toHaveCount(0);
		expect(fixture.requests[0].attachments).toEqual([inline(TEXT)]);
		expect(fixture.pageErrors).toEqual([]);
	});
}

test("a file deleted from disk after its copy failed is copied from memory and sends @T0", async ({ page, baseURL }) => {
	await startCopying(page, "fails");
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await attach(page, TEXT);
	await expect(fixture.sendButton).toBeEnabled();
	await setCopying(page, "deleted");
	await fixture.sendButton.click();
	await expect(page.getByText(NOT_SAVED)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	expect(await copies(page)).toEqual([TEXT.name]);
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0].attachments).toEqual([inline(TEXT)]);
	expect(fixture.pageErrors).toEqual([]);
});

test("a file attached while the draft could not be saved goes on the second press @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! } });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect(fixture.sendButton).toBeEnabled();
	await page.evaluate(() => {
		const save = Storage.prototype.setItem;
		Storage.prototype.setItem = function (key, value) {
			if (key.startsWith("ao.chat.draft:")) throw new DOMException("Full", "QuotaExceededError");
			save.call(this, key, value);
		};
		(window as unknown as { __freeStorage: () => void }).__freeStorage = () => { Storage.prototype.setItem = save; };
	});
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect.poll(() => copies(page)).toEqual([]);
	await page.evaluate(() => (window as unknown as { __freeStorage: () => void }).__freeStorage());
	await fixture.sendButton.click();
	await expect(page.getByText(NOT_SAVED)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	expect(fixture.requests).toHaveLength(0);
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0].attachments).toEqual([inline(TEXT)]);
	expect(fixture.pageErrors).toEqual([]);
});

function expectGoalFiles(fixture: Awaited<ReturnType<typeof openNewTask>>, files: (typeof TEXT)[], from = 0) {
	const staged = fixture.staged.slice(from);
	expect(staged.map(({ upload }) => upload)).toEqual(files.map((file) => expect.objectContaining(inline(file))));
	for (const { path } of staged) expect(fixture.goals.at(-1)!.text).toContain(path);
}

test("a swarm goal's file comes back after a reload and goes to the orchestrator once @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, swarm: true });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	await page.reload();
	await expect(removeButton(page, TEXT)).toBeVisible();
	const start = page.getByRole("button", { name: "Send and start swarm", exact: true });
	await expect(start).toBeEnabled();
	await start.click();
	await expect.poll(() => fixture.goals).toHaveLength(1);
	expectGoalFiles(fixture, [TEXT]);
	await expect.poll(() => copies(page)).toEqual([]);
	expect(fixture.requests).toHaveLength(0);
	expect(fixture.pageErrors).toEqual([]);
});

const workspaceFiles = (fixture: Awaited<ReturnType<typeof openNewTask>>) => Object.values(fixture.workspaces).map((files) => files.length);

const leaveNewTask = async (page: Page) => {
	await page.evaluate(() => { location.hash = "#/fleet"; });
	// Until Fleet has loaded, the page is only hidden.
	await expect(page.getByRole("combobox", { name: "Message the agent", includeHidden: true })).toHaveCount(0);
};

test("a file put in the workspace goes with the task after a reload @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect.poll(() => workspaceFiles(fixture)).toEqual([1]);
	await page.reload();
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ brief: "Add a size filter", attachments: [inline(TEXT)] });
	expect(fixture.pageErrors).toEqual([]);
});

test("an inline picture keeps its place beside a separate tile after a reload @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	const tile = { ...PICTURE, name: "other.png", buffer: Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64") };
	await attach(page, tile);
	await expect(removeButton(page, tile)).toBeVisible();
	await fixture.task.fill("Match this ");
	await attach(page, PICTURE);
	await expect(fixture.task.locator('[data-composer-token="image"]')).toBeVisible();
	await fixture.task.press("End");
	await fixture.task.pressSequentially("here");
	await expect.poll(() => workspaceFiles(fixture)).toEqual([2]);
	const [first, second] = fixture.workspaces["goal-workspace-1"];
	const draft = () => page.evaluate(() => JSON.parse(localStorage.getItem("ao.chat.draft:new-chat%3Alocal") ?? "{}").composer);
	await expect.poll(async () => (await draft())?.text).toBe(`Match this ${second.path} here`);
	await expect.poll(async () => (await draft())?.attachments).toMatchObject([{ path: first.path }, { path: second.path }]);
	await page.reload();
	await expect(page.getByRole("list", { name: "Attached files" }).locator(`img[src="data:image/png;base64,${inline(tile).data}"]`)).toBeVisible();
	await expect(fixture.task.locator('[data-composer-token="image"] img')).toHaveAttribute("src", `data:image/png;base64,${PIXEL}`);
	await expect(fixture.task).toHaveText("Match this Image 2 here");
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ brief: "Match this .ao/attachments/attachment-2.png here", attachments: [inline(tile), inline(PICTURE)] });
	expect(fixture.rawRequests[0]).not.toContain("goal-workspace-1");
	expect(fixture.pageErrors).toEqual([]);
});

/** New task after a reload with "Match this [picture] here" in the box. */
async function openWithHeldPicture(page: Page, options: Parameters<typeof openNewTask>[1]) {
	const fixture = await openNewTask(page, { workspace: true, ...options });
	fixture.releasePermissions();
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await fixture.task.fill("Match this ");
	await attach(page, PICTURE);
	await expect(fixture.task.locator('[data-composer-token="image"]')).toBeVisible();
	await fixture.task.press("End");
	await fixture.task.pressSequentially("here");
	await expect.poll(() => savedText(page)).toMatch(/ here$/);
	await page.reload();
	await expect(fixture.task).toHaveText("Match this Image 1 here");
	await expect(removeButton(page, PICTURE)).toBeVisible();
	return fixture;
}
const savedText = (page: Page): Promise<string | undefined> => page.evaluate(() => JSON.parse(localStorage.getItem("ao.chat.draft:new-chat%3Alocal") ?? "{}").composer?.text);

test("a draft with an inline picture that could not be saved keeps whole words, and its notice goes once it is saved @T0", async ({ page, baseURL }) => {
	const fixture = await openWithHeldPicture(page, { ordinaryReadiness: { baseURL: baseURL! } });
	await page.evaluate(() => {
		const setItem = Storage.prototype.setItem;
		Storage.prototype.setItem = function (key, value) {
			if (key.startsWith("ao.chat.draft:") && !("hasRoom" in window)) throw new DOMException("full", "QuotaExceededError");
			setItem.call(this, key, value);
		};
	});
	const notice = page.getByText("Draft couldn’t be saved. Keep this chat open or copy it before leaving.");
	await fixture.task.press("End");
	await fixture.task.pressSequentially(" now");
	await expect(notice).toBeVisible();
	await leaveNewTask(page);
	await page.evaluate(() => { Object.assign(window, { hasRoom: true }); location.hash = "#/new?project=storefront"; });
	await expect(fixture.task).toHaveText("Match this here now");
	await expect(removeButton(page, PICTURE)).toBeVisible();
	await expect(notice).toHaveCount(0);
	await page.reload();
	await expect(fixture.task).toHaveText("Match this here now");
	expect(fixture.pageErrors).toEqual([]);
});

for (const [what, brief, files] of [
	["deleted from the text", "Match this here", 1],
	["deleted from the text and undone", "Match this .ao/attachments/attachment-1.png here", 1],
	["deleted, undone and redone", "Match this here", 1],
	["cut and pasted behind the rest", "here Match this", 1],
	["removed by its tile and undone", "Match this here", 0],
] as const) {
	for (const reloaded of [false, true]) {
		test(`a picture kept over a reload and ${what} goes with the task as the box shows it${reloaded ? ", also after another reload" : ""} @T0`, async ({ page, baseURL }) => {
			const fixture = await openWithHeldPicture(page, { ordinaryReadiness: { baseURL: baseURL! } });
			const chip = fixture.task.locator('[data-composer-token="image"]');
			if (what.startsWith("cut")) {
				const cut = await fixture.task.evaluate(async (node) => {
					const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
					const words: Node[] = [];
					while (walker.nextNode()) words.push(walker.currentNode);
					const behind = words.find((word) => word.textContent === " here")!;
					getSelection()!.setBaseAndExtent(words[0], 0, behind, 1);
					// The editor hears of a new selection a moment later.
					await new Promise((heard) => setTimeout(heard, 200));
					const clipboardData = new DataTransfer();
					node.dispatchEvent(new ClipboardEvent("cut", { bubbles: true, cancelable: true, clipboardData }));
					return clipboardData.getData("text/plain");
				});
				expect(cut).toContain("Match this ");
				await expect(chip).toHaveCount(0);
				for (let left = "here".length; left > 0; left--) await fixture.task.press("ArrowRight");
				await fixture.task.pressSequentially(" ");
				await fixture.task.evaluate((node, text) => {
					const clipboardData = new DataTransfer();
					clipboardData.setData("text/plain", text);
					node.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData }));
				}, cut);
			} else {
				if (what.startsWith("removed")) await removeButton(page, PICTURE).click();
				else {
					await fixture.task.press("End");
					for (let left = " here".length; left > 0; left--) await fixture.task.press("ArrowLeft");
					await fixture.task.press("Backspace");
				}
				await expect(chip).toHaveCount(0);
				if (what.includes("undone")) await fixture.task.press("ControlOrMeta+z");
				if (what.includes("redone")) {
					await expect(chip).toHaveCount(1);
					await fixture.task.press("ControlOrMeta+Shift+z");
				}
			}
			await expect(chip).toHaveCount(brief.includes("attachment") ? 1 : 0);
			await expect(removeButton(page, PICTURE)).toHaveCount(files);
			await expect(fixture.task).not.toContainText("image-");
			await expect.poll(() => savedText(page)).not.toContain("image-");
			await page.waitForTimeout(500);
			if (reloaded) await page.reload();
			await expect(chip).toHaveCount(brief.includes("attachment") ? 1 : 0);
			await expect(removeButton(page, PICTURE)).toHaveCount(files);
			await expect(fixture.sendButton).toBeEnabled();
			await fixture.sendButton.click();
			await expect.poll(() => fixture.requests.length).toBe(1);
			expect(String(fixture.requests[0].brief).replace(/ +/g, " ").trim()).toBe(brief);
			expect(fixture.requests[0].attachments ?? []).toEqual(files ? [inline(PICTURE)] : []);
			expect(fixture.pageErrors).toEqual([]);
		});
	}
}

test("workers are suggested for the words around a picture kept over a reload @T0", async ({ page, baseURL }) => {
	const fixture = await openWithHeldPicture(page, { ordinaryReadiness: { baseURL: baseURL! }, swarm: true });
	const goals: string[] = [];
	await page.route("**/api/v1/projects/storefront/worker-suggestions", (route) => {
		goals.push(route.request().postDataJSON().goal);
		return route.fulfill({ json: { workers: [{ agent: "codex", task: "Look" }] } });
	});
	await page.route("**/api/v1/projects/storefront", (route) => route.fulfill({ json: { status: "ok", project: { id: "storefront", agent: "codex", config: { worker: { agent: "codex" } }, workerSuggestions: true } } }));
	await page.reload();
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	await fixture.task.press("End");
	await fixture.task.pressSequentially(" please");
	await expect.poll(() => goals.at(-1)).toBe("Match this here please");
	expect(fixture.pageErrors).toEqual([]);
});

test("the copy of a file put in the workspace goes once the file is removed or sent @T0", async ({ page }) => {
	const fixture = await openNewTask(page, { workspace: true });
	await fixture.task.fill("Add a size filter");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, PICTURE, TEXT);
	await expect.poll(() => copies(page)).toEqual([PICTURE.name, TEXT.name]);
	await removeButton(page, TEXT).click();
	await expect.poll(() => copies(page)).toEqual([PICTURE.name]);
	await fixture.sendButton.click();
	await expect(page).toHaveURL(new RegExp(`/sessions/${fixture.workerId}`));
	await expect.poll(() => copies(page)).toEqual([]);
});

test("a file put in the workspace stays there while the workspace lasts @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, TEXT);
	await expect.poll(() => workspaceFiles(fixture)).toEqual([1]);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await leaveNewTask(page);
	await page.evaluate(() => { location.hash = "#/new?project=storefront"; });
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0].taskPreparation).toBe("goal-workspace-1");
	expect(fixture.requests[0].brief).toContain(fixture.workspaces["goal-workspace-1"][0].path);
	expect(fixture.requests[0].attachments).toBeUndefined();
	expect(fixture.pageErrors).toEqual([]);
});

test("files put in the workspace go with the task after a return once the workspace is gone @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await fixture.task.fill("Match this ");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, PICTURE, TEXT);
	await expect.poll(() => workspaceFiles(fixture)).toEqual([2]);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await leaveNewTask(page);
	await page.evaluate(() => {
		const now = Date.now.bind(Date);
		Date.now = () => now() + 5 * 60_000;
		location.hash = "#/new?project=storefront";
	});
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ brief: "Match this .ao/attachments/attachment-1.png", attachments: [inline(PICTURE), inline(TEXT)] });
	expect(fixture.rawRequests[0]).not.toContain("goal-workspace-1");
	expect(fixture.pageErrors).toEqual([]);
});

for (const way of ["in the box", "after leaving New task"]) {
	test(`files put in one project's workspace go with a task for another project picked ${way} @T0`, async ({ page, baseURL }) => {
		const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
		fixture.releasePermissions();
		await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
		await page.waitForTimeout(500);
		const tile = { ...PICTURE, name: "other.png", buffer: Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64") };
		await attach(page, tile);
		await expect(removeButton(page, tile)).toBeVisible();
		await fixture.task.fill("Match this ");
		await attach(page, PICTURE, TEXT);
		await expect(fixture.task.locator('[data-composer-token="image"]')).toBeVisible();
		await fixture.task.press("End");
		await fixture.task.pressSequentially("here");
		await expect.poll(() => workspaceFiles(fixture)).toEqual([3]);
		await expect(removeButton(page, TEXT)).toBeVisible();
		if (way === "after leaving New task") await leaveNewTask(page);
		await page.evaluate(() => { location.hash = "#/new?project=warehouse"; });
		await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(2);
		await page.waitForTimeout(500);
		await expect(removeButton(page, TEXT)).toBeVisible();
		const picture = fixture.task.locator('[data-composer-token="image"] img');
		await expect(picture).toHaveAttribute("src", `data:image/png;base64,${PIXEL}`);
		for (const project of ["storefront", "warehouse"]) {
			const previous = await fixture.task.evaluateHandle((node) => node);
			await page.evaluate((id) => { location.hash = "#/new?project=" + id; }, project);
			await previous.waitForElementState("hidden");
			await expect(picture).toHaveAttribute("src", `data:image/png;base64,${PIXEL}`);
			await expect(fixture.task).toHaveText("Match this Image 2 here");
			await expect(page.getByRole("list", { name: "Attached files" }).locator(`img[src="data:image/png;base64,${inline(tile).data}"]`)).toBeVisible();
		}
		await expect(fixture.sendButton).toBeEnabled();
		await fixture.sendButton.click();
		await expect.poll(() => fixture.requests.length).toBe(1);
		expect(fixture.requests[0]).toMatchObject({ projectId: "warehouse", brief: "Match this .ao/attachments/attachment-2.png here", taskPreparation: "goal-workspace-2", attachments: [inline(tile), inline(PICTURE), inline(TEXT)] });
		expect(fixture.rawRequests[0]).not.toContain("goal-workspace-1");
		expect(fixture.pageErrors).toEqual([]);
	});
}

test("a file still being put in the workspace, and what was just typed, go along to another project @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await fixture.task.fill("Match this ");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, PICTURE);
	await expect.poll(() => workspaceFiles(fixture)).toEqual([1]);
	let finishUpload = () => {};
	const upload = new Promise<void>((resolve) => { finishUpload = resolve; });
	await page.route("**/api/v1/sessions/goal-workspace-1/attachments", async (route) => { await upload; await route.fallback(); });
	const uploading = page.waitForRequest("**/api/v1/sessions/goal-workspace-1/attachments");
	await attach(page, TEXT);
	await uploading;
	// The box saves typing after a moment; the project changes before that.
	await fixture.task.pressSequentially("today");
	await page.evaluate(() => { location.hash = "#/new?project=warehouse"; });
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(2);
	finishUpload();
	await expect.poll(() => workspaceFiles(fixture)).toEqual([2, 0]);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ projectId: "warehouse", brief: "Match this .ao/attachments/attachment-1.png today", attachments: [inline(PICTURE), inline(TEXT)] });
	expect(fixture.rawRequests[0]).not.toContain("goal-workspace-1");
	expect(fixture.pageErrors).toEqual([]);
});

test("a target that takes no files says so and keeps them, and they go with the next project's task @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, cloudWithoutFiles: true });
	fixture.releasePermissions();
	await fixture.task.fill("Match this ");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, PICTURE, TEXT);
	await expect.poll(() => workspaceFiles(fixture)).toEqual([2]);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await page.evaluate(() => { location.hash = "#/new?project=__cloud_standalone__"; });
	await expect(page.getByText("File attachments are not supported for cloud tasks yet.")).toBeVisible();
	await expect(removeButton(page, PICTURE)).toBeVisible();
	await expect(removeButton(page, TEXT)).toBeVisible();
	await fixture.task.press("Enter");
	await expect(fixture.task).toHaveText("Match this Image 1");
	expect(fixture.requests).toHaveLength(0);
	await page.evaluate(() => { location.hash = "#/new?project=warehouse"; });
	await expect(page.getByText("File attachments are not supported for cloud tasks yet.")).toHaveCount(0);
	await expect(fixture.sendButton).toBeEnabled();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ projectId: "warehouse", brief: "Match this .ao/attachments/attachment-1.png", attachments: [inline(PICTURE), inline(TEXT)] });
	expect(fixture.pageErrors).toEqual([]);
});

test("a file whose contents cannot be read back stays named after a switch, and Send says why it waits @T0", async ({ page, baseURL }) => {
	await startCopying(page, "fails");
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, TEXT);
	await expect.poll(() => workspaceFiles(fixture)).toEqual([1]);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await page.evaluate(() => { location.hash = "#/new?project=warehouse"; });
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(2);
	const unavailable = page.getByText("The files are not durably available. Nothing was sent.");
	await expect(unavailable).toBeVisible();
	await expect(removeButton(page, TEXT)).toBeVisible();
	await fixture.task.press("Enter");
	await page.waitForTimeout(500);
	await expect(fixture.task).toHaveText("Add a size filter");
	await expect(unavailable).toBeVisible();
	expect(fixture.requests).toHaveLength(0);
	await removeButton(page, TEXT).click();
	await fixture.sendButton.click();
	await expect.poll(() => fixture.requests.length).toBe(1);
	expect(fixture.requests[0]).toMatchObject({ projectId: "warehouse", brief: "Add a size filter" });
	expect(fixture.requests[0].attachments).toBeUndefined();
	expect(fixture.pageErrors).toEqual([]);
});

test("a swarm goal's file put in the workspace goes to the orchestrator after a reload @T0", async ({ page, baseURL }) => {
	const fixture = await openNewTask(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, swarm: true });
	fixture.releasePermissions();
	await fixture.task.fill("Add a size filter");
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await expect.poll(() => workspaceFiles(fixture)).toEqual([1]);
	await page.reload();
	await expect(removeButton(page, TEXT)).toBeVisible();
	const start = page.getByRole("button", { name: "Send and start swarm", exact: true });
	await expect(start).toBeEnabled();
	await start.click();
	await expect.poll(() => fixture.goals).toHaveLength(1);
	expectGoalFiles(fixture, [TEXT]);
	await expect.poll(() => copies(page)).toEqual([]);
	expect(fixture.requests).toHaveLength(0);
	expect(fixture.pageErrors).toEqual([]);
});

const workerTasks = (page: Page) => page.getByTestId("swarm-worker-rows").locator("textarea");

type SwarmGoal = Awaited<ReturnType<typeof sendSwarmGoal>>;

/** Sends a swarm goal with files, and stops where the service has it but has not answered. */
const sendSwarmGoal = async (page: Page, { worker, ...options }: NonNullable<Parameters<typeof openNewTask>[1]> & { worker?: string }, text: string, ...files: (typeof TEXT)[]) => {
	const fixture = await openNewTask(page, { swarm: true, ...options });
	fixture.releasePermissions();
	await fixture.task.fill(text);
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	if (worker) {
		await page.getByRole("button", { name: "Add worker" }).click();
		await workerTasks(page).fill(worker);
	}
	if (options.workspace) await expect.poll(() => Object.keys(fixture.workspaces)).toHaveLength(1);
	await page.waitForTimeout(500);
	await attach(page, ...files);
	for (const file of files) await expect(removeButton(page, file)).toBeVisible();
	if (options.workspace) await expect.poll(() => workspaceFiles(fixture)).toEqual([files.length]);
	const start = page.getByRole("button", { name: "Send and start swarm", exact: true });
	await expect(start).toBeEnabled();
	await start.click();
	await expect.poll(() => fixture.goalWaits).toBe(true);
	if (options.firstGoal !== "files refused") expectGoalFiles(fixture, files);
	expect((await copies(page)).sort()).toEqual(files.map(({ name }) => name).sort());
	return Object.assign(fixture, { start });
};

/** The goal in the box goes to the orchestrator with these files, and leaves no copies. */
const sendsAgain = async (page: Page, fixture: SwarmGoal, ...files: (typeof TEXT)[]) => {
	const [staged, goals] = [fixture.staged.length, fixture.goals.length];
	for (const file of files) await expect(removeButton(page, file)).toBeVisible();
	await expect(fixture.start).toBeEnabled();
	await fixture.start.click();
	await expect.poll(() => fixture.goals.length).toBe(goals + 1);
	expectGoalFiles(fixture, files, staged);
	expect(JSON.stringify(fixture.goals.at(-1))).not.toContain("goal-workspace-1");
	await expect.poll(() => copies(page)).toEqual([]);
	expect(fixture.pageErrors).toEqual([]);
};

test("a swarm goal refused while away comes back with its files after its workspace is gone @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, firstGoal: "refused" }, "Match this ", PICTURE, TEXT);
	await leaveNewTask(page);
	fixture.releaseGoal();
	await page.evaluate(() => {
		const now = Date.now.bind(Date);
		Date.now = () => now() + 5 * 60_000;
		location.hash = "#/new?project=storefront";
	});
	await expect(page.getByText("The goal was refused")).toBeVisible();
	await expect(fixture.task).toHaveText("Match this");
	await fixture.task.fill("Match this today");
	await sendsAgain(page, fixture, PICTURE, TEXT);
	expect(fixture.goals.at(-1)!.text).toContain("Match this today");
});

for (const workspace of [true, false]) for (const end of ["a reload", "a quit"]) {
	test(`a swarm goal cut short by ${end} comes back with its file${workspace ? " from the workspace" : ""} @T0`, async ({ page, baseURL }) => {
		const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace, firstGoal: "files refused" }, "Add a size filter", TEXT);
		// A page that reloads still puts the goal back as it goes; one that is quit saves nothing more.
		if (end === "a quit") await page.evaluate(() => { Storage.prototype.setItem = () => {}; });
		await page.reload();
		await expect(fixture.task).toHaveText("Add a size filter");
		await sendsAgain(page, fixture, TEXT);
	});
}

test("a swarm goal's file comes back again after a restart that could not save the box @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, firstGoal: "files refused", worker: "Write the tests" }, "Add a size filter", TEXT);
	await page.evaluate(() => { Storage.prototype.setItem = () => {}; });
	await page.addInitScript(() => {
		const setItem = Storage.prototype.setItem;
		Storage.prototype.setItem = function (key, value) {
			if (key.startsWith("ao.chat.draft:") && !("hasRoom" in window)) throw new DOMException("full", "QuotaExceededError");
			setItem.call(this, key, value);
		};
	});
	for (let restart = 0; restart < 2; restart++) {
		await page.reload();
		await expect(fixture.task).toHaveText("Add a size filter");
		await expect(removeButton(page, TEXT)).toBeVisible();
		await expect(workerTasks(page)).toHaveValue("Write the tests");
		await page.waitForTimeout(500);
		expect(await copies(page)).toEqual([TEXT.name]);
	}
	await page.evaluate(() => { Object.assign(window, { hasRoom: true }); });
	await sendsAgain(page, fixture, TEXT);
});

/** Drafts and worker rows can no longer be saved, until the page is told it `hasRoom`. */
const fillStorage = (page: Page) => page.evaluate(() => {
	const setItem = Storage.prototype.setItem;
	Storage.prototype.setItem = function (key, value) {
		if ((key.startsWith("ao.chat.draft:") || key.startsWith("ao.swarm.workers.")) && !("hasRoom" in window)) throw new DOMException("full", "QuotaExceededError");
		setItem.call(this, key, value);
	};
});

test("a refused swarm goal is in the box once when New task is left and opened again while the box cannot be saved @T0", async ({ page, baseURL }) => {
	const PRICES = { ...TEXT, name: "prices.txt" };
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, firstGoal: "refused", worker: "Write the tests" }, "Add a size filter", TEXT, PRICES);
	await fillStorage(page);
	fixture.releaseGoal();
	await expect(page.getByText("The goal was refused")).toBeVisible();
	await fixture.task.fill("Add a filter by size");
	await removeButton(page, PRICES).click();
	for (let visit = 0; visit < 2; visit++) {
		await page.waitForTimeout(500);
		await leaveNewTask(page);
		await page.evaluate(() => { location.hash = "#/new?project=storefront"; });
		await expect(removeButton(page, TEXT)).toBeVisible();
		await expect(removeButton(page, PRICES)).toHaveCount(0);
		await expect(fixture.task).toHaveText("Add a filter by size");
		await expect(workerTasks(page)).toHaveValue("Write the tests");
		await expect.poll(() => copies(page)).toEqual([TEXT.name]);
	}
	await page.evaluate(() => { Object.assign(window, { hasRoom: true }); });
	await sendsAgain(page, fixture, TEXT);
	expect(fixture.goals.at(-1)!.text).not.toContain("Add a size filter");
	expect(String(fixture.goals.at(-1)!.text).split("Write the tests")).toHaveLength(2);
});

test("a refused swarm goal keeps its file when storage has room for the box's longer text but not for the file's name @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, firstGoal: "refused" }, "Add a size filter", TEXT);
	// Saved while there is room.
	await fixture.task.fill("Later");
	await expect.poll(() => page.evaluate(() => localStorage.getItem("ao.chat.draft:new-chat%3Alocal"))).toContain("Later");
	await page.evaluate(() => {
		const setItem = Storage.prototype.setItem;
		const used = () => Object.entries({ ...localStorage }).reduce((sum, [key, value]) => sum + key.length + value.length, 0);
		// The refused goal, and a draft of only its text: what is typed since fills the rest of the goal's room but for 60 characters.
		const { orchestratorId: _orchestratorId, text: _text, ...goal } = Object.values(JSON.parse(localStorage.getItem("ao.newTask.swarm.v1")!))[0] as Record<string, unknown>;
		const refused = JSON.stringify({ "local:storefront": { ...goal, back: { error: "The goal was refused" } } }).length - 2;
		const later = localStorage.getItem("ao.chat.draft:new-chat%3Alocal")!;
		const draft = JSON.stringify({ schemaVersion: 3, sessionId: "new-chat:local", incarnation: "new-chat:local", composer: { revision: 9, text: "Add a size filter\n\n", attachments: [] } }).length - later.length;
		Object.assign(window, { typed: "x".repeat(refused - draft - 60), stored: [later] });
		let room = 0;
		Storage.prototype.setItem = function (key, value) {
			if (key === "ao.newTask.swarm.v1" && value.includes('"back"') && !room) {
				setItem.call(this, key, value);
				room = used();
				(window as unknown as { stored: string[] }).stored.push(value);
				return;
			}
			const before = this.getItem(key);
			if (key.startsWith("ao.chat.draft:") && !room) throw new DOMException("full", "QuotaExceededError");
			setItem.call(this, key, value);
			if (!room || used() <= room) return;
			if (before === null) this.removeItem(key);
			else setItem.call(this, key, before);
			throw new DOMException("full", "QuotaExceededError");
		};
	});
	await fixture.task.fill(await page.evaluate(() => (window as unknown as { typed: string }).typed));
	await page.waitForTimeout(500);
	fixture.releaseGoal();
	await expect(page.getByText("The goal was refused")).toBeVisible();
	await page.waitForTimeout(1000);
	expect(await copies(page)).toEqual([TEXT.name]);
	// Both the earlier draft and the goal are stored as they were.
	const { stored, now } = await page.evaluate(() => ({
		stored: (window as unknown as { stored: string[] }).stored,
		now: ["ao.chat.draft:new-chat%3Alocal", "ao.newTask.swarm.v1"].map((key) => localStorage.getItem(key)),
	}));
	expect(now).toEqual(stored);
	await page.reload();
	await expect(fixture.task).toContainText("Add a size filter");
	await expect(fixture.task).toContainText("Later");
	await sendsAgain(page, fixture, TEXT);
});

test("a refused swarm goal's picture still goes once its workspace is gone while the box cannot be saved @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, firstGoal: "refused" }, "Match this ", PICTURE);
	await fillStorage(page);
	fixture.releaseGoal();
	await expect(page.getByText("The goal was refused")).toBeVisible();
	await expect(removeButton(page, PICTURE)).toBeVisible();
	await leaveNewTask(page);
	await page.evaluate(() => {
		const now = Date.now.bind(Date);
		Date.now = () => now() + 5 * 60_000;
		location.hash = "#/new?project=storefront";
	});
	await expect(removeButton(page, PICTURE)).toBeVisible();
	await page.evaluate(() => { Object.assign(window, { hasRoom: true }); });
	await sendsAgain(page, fixture, PICTURE);
});

test("a refused swarm goal's file leaves no copy once it is taken out of the box @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, firstGoal: "refused" }, "Add a size filter", TEXT);
	fixture.releaseGoal();
	await expect(page.getByText("The goal was refused")).toBeVisible();
	await expect(removeButton(page, TEXT)).toBeVisible();
	expect(await copies(page)).toEqual([TEXT.name]);
	await removeButton(page, TEXT).click();
	await expect.poll(() => copies(page)).toEqual([]);
});

test("a swarm goal that arrives while New task is closed leaves no copies @T0", async ({ page, baseURL }) => {
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, firstGoal: "taken" }, "Add a size filter", TEXT);
	await leaveNewTask(page);
	expect(await copies(page)).toEqual([TEXT.name]);
	fixture.releaseGoal();
	await expect.poll(() => copies(page)).toEqual([]);
	expect(fixture.goals).toHaveLength(1);
});

test("a swarm goal with a lost answer is found after a reload, sends no file twice and leaves no copies @T0", async ({ page, baseURL }) => {
	let recorded = false;
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, firstGoal: "lost", goalRecorded: () => recorded }, "Add a size filter", TEXT);
	fixture.releaseGoal();
	await expect(page.getByTestId("unsent-message-strip")).toContainText("Add a size filter");
	expect(await copies(page)).toEqual([TEXT.name]);
	recorded = true;
	await page.reload();
	await expect.poll(() => copies(page)).toEqual([]);
	await expect(removeButton(page, TEXT)).toHaveCount(0);
	expect(fixture.goals).toHaveLength(1);
	expect(fixture.staged).toHaveLength(1);
});

test("another window opened during Undo leaves a thrown away swarm goal its copies @T0", async ({ page, baseURL, context }) => {
	await page.clock.install();
	const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, firstGoal: "lost" }, "Add a size filter", TEXT);
	fixture.releaseGoal();
	const waiting = page.getByTestId("unsent-message-strip");
	const other = await context.newPage();
	await openNewTask(other);
	await page.clock.pauseAt(Date.now() + 1_000);
	await waiting.getByRole("button", { name: "Discard" }).click();
	await expect(waiting).toContainText("discarded");
	await other.reload();
	await expect(other.getByRole("combobox", { name: "Message the agent" })).toBeVisible();
	await page.clock.runFor(500);
	expect(await copies(page)).toEqual([TEXT.name]);
	await waiting.getByRole("button", { name: "Undo" }).click();
	await expect(waiting).toContainText("Add a size filter");
	expect(await copies(page)).toEqual([TEXT.name]);
});

for (const end of ["is thrown away", "is thrown away and the app quits", "is brought back and sent"]) {
	test(`a swarm goal that never arrived ${end}, and leaves no copies @T0`, async ({ page, baseURL }) => {
		const fixture = await sendSwarmGoal(page, { ordinaryReadiness: { baseURL: baseURL! }, workspace: true, firstGoal: "lost" }, "Add a size filter", TEXT);
		fixture.releaseGoal();
		const waiting = page.getByTestId("unsent-message-strip");
		await waiting.getByRole("button", { name: "Discard" }).click();
		await expect(waiting).toContainText("discarded");
		expect(await copies(page)).toEqual([TEXT.name]);
		if (end.endsWith("quits")) {
			// It starts again on another page.
			await page.evaluate(() => { location.hash = "#/fleet"; });
			await page.reload();
		}
		if (end.endsWith("sent")) {
			await waiting.getByRole("button", { name: "Undo" }).click();
			await waiting.getByRole("button", { name: "Retry" }).click();
			await expect.poll(() => fixture.goals.length).toBe(2);
			expect(fixture.goals[1]).toEqual(fixture.goals[0]);
		}
		await expect.poll(() => copies(page), { timeout: 10_000 }).toEqual([]);
		await expect(waiting).toHaveCount(0);
		expect(fixture.staged).toHaveLength(1);
	});
}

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

for (const reloads of [false, true]) test(`a start that got no answer never locks the box, and comes back with its file${reloads ? " after a reload" : ""} @T0`, async ({ page }) => {
	let found: "started" | "none" | "unreachable" = "unreachable";
	const { requests, workerId, task, sendButton } = await openNewTask(page, { loseFirstAnswer: true, lookup: () => found });
	await task.click();
	await page.keyboard.type("Add a size filter");
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await sendButton.click();

	// The service cannot be asked yet: the text waits above a box that is free.
	const waiting = page.getByTestId("unsent-message-strip");
	await expect(waiting).toContainText("Checking if this started");
	await expect(waiting).toContainText("Add a size filter");
	await expect(waiting.getByRole("button", { name: "Retry" })).toHaveCount(0);
	await expect(page.getByText("wasn\u2019t confirmed")).toHaveCount(0);
	await expect(removeButton(page, TEXT)).toHaveCount(0);
	await task.click();
	await page.keyboard.type("Fix the header");
	await expect(task).toHaveText("Fix the header");
	await waiting.getByRole("button", { name: "Discard" }).click();
	await expect(waiting).toContainText("Discarded");
	await waiting.getByRole("button", { name: "Undo" }).click();
	await attach(page, PICTURE);
	await expect(removeButton(page, PICTURE)).toBeVisible();
	if (reloads) await page.reload();
	await expect(waiting).toContainText("Checking if this started");
	await expect(task).toHaveText("Fix the header");

	// It never started: it comes back above the newer text, and goes out under the same request.
	found = "none";
	await expect(task).toContainText("Add a size filter");
	await expect(task).toContainText("Fix the header");
	await expect(waiting).toHaveCount(0);
	await sendButton.click();
	await expect.poll(() => requests.length).toBe(2);
	expect(requests[1]).toMatchObject({ brief: "Add a size filter\n\nFix the header", clientRequestId: requests[0].clientRequestId, attachments: [inline(TEXT), inline(PICTURE)] });
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
});

test("a manager's approval fallback waits for Swarm to turn off @T0", async ({ page }) => {
	const refusal = {
		code: "SESSION_MODE_UNSUPPORTED",
		message: "This provider cannot satisfy the selected approval policy",
		details: { missingCapabilities: ["approvals"], allowedApprovalModes: ["bypass-permissions"] },
	};
	const { requests, workerId, task, sendButton } = await openNewTask(page, { swarm: true, refusal });
	await page.goto("/#/new?project=storefront&manager=release");
	const chip = page.getByRole("button", { name: "Manager: release. Clear manager" });
	const fallback = page.getByRole("button", { name: "Start without approvals" });
	const reason = page.getByText(refusal.message, { exact: true });
	await expect(chip).toBeVisible();
	await task.fill("Add a size filter");
	await sendButton.click();
	await expect(fallback).toBeEnabled();
	await expect(reason).toBeVisible();
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("menuitem", { name: /Start swarm/ }).click();
	await expect(chip).toBeHidden();
	await expect(fallback).toBeHidden();
	await expect(reason).toBeHidden();
	await page.getByRole("button", { name: "Swarm mode is on. Turn it off" }).click();
	await expect(chip).toBeVisible();
	await expect(reason).toBeVisible();
	await fallback.click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
	expect(requests).toHaveLength(2);
	expect(requests[1]).toMatchObject({ managerSessionId: "release", approvalMode: "bypass-permissions" });
});

test("a start for a manager that got no answer comes back on Home with its manager and file, also when the manager has closed @T0", async ({ page }) => {
	// Until the page is opened again the service is too old to say, so the send stays as it was saved.
	let found: "none" | undefined;
	const { requests, task, sendButton } = await openNewTask(page, { loseFirstAnswer: true, lookup: () => found! });
	const refused: Record<string, unknown>[] = [];
	await page.route("http://127.0.0.1:8080/api/v1/orchestrators/delegate", (route) => {
		if (requests.length === 0) return route.fallback();
		refused.push(route.request().postDataJSON() as Record<string, unknown>);
		return route.fulfill({ status: 409, json: { error: "conflict", code: "MANAGER_CLOSED", message: "Session release is closed. Name an open manager." } });
	});
	await page.evaluate(() => { location.hash = "#/new?project=storefront&manager=release"; });
	const chip = page.getByRole("button", { name: "Manager: release. Clear manager", exact: true });
	await expect(chip).toBeVisible();
	await task.click();
	await page.keyboard.type("Add a size filter");
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await sendButton.click();
	await expect(page.getByRole("button", { name: "Retry message safely", exact: true })).toBeEnabled();
	await expect(chip).toHaveCount(0);

	found = "none";
	await page.goto("about:blank");
	await page.goto("/#/");
	await expect(task).toHaveText("Add a size filter");
	await expect(chip).toBeEnabled();
	await expect(removeButton(page, TEXT)).toBeVisible();

	await expect(sendButton).toBeEnabled();
	await sendButton.click();
	await expect(page.getByText("release is closed. Clear the manager to start this task without one.")).toHaveCount(1);
	expect(refused).toHaveLength(1);
	expect(refused[0]).toMatchObject({ managerSessionId: "release", clientRequestId: requests[0].clientRequestId, attachments: [inline(TEXT)] });
	await expect(chip).toBeEnabled();
	await expect(task).toHaveText("Add a size filter");
	await expect(removeButton(page, TEXT)).toBeVisible();

	// Another place to start in lets go of the manager only.
	await page.getByRole("button", { name: /^Project: / }).click();
	await page.getByRole("menuitem", { name: "Standalone session" }).click();
	await expect(chip).toHaveCount(0);
	await expect(task).toHaveText("Add a size filter");
	await expect(removeButton(page, TEXT)).toBeVisible();
});

test("the manager that comes back with a text leaves the folder picked meanwhile @T0", async ({ page }) => {
	let found: "unreachable" | "none" = "unreachable";
	const { requests, task, sendButton } = await openNewTask(page, { loseFirstAnswer: true, lookup: () => found });
	await showNewSidebar(page);
	await page.goto("about:blank");
	await page.goto("/#/new?project=storefront&manager=release");
	const chip = page.getByRole("button", { name: "Manager: release. Clear manager", exact: true });
	await expect(chip).toBeVisible();
	await task.click();
	await page.keyboard.type("Add a size filter");
	await sendButton.click();
	await expect.poll(() => requests.length).toBe(1);
	await page.goto("about:blank");
	await page.goto("/#/new?project=storefront");
	await expect(task).toBeEditable();
	await expect(chip).toHaveCount(0);
	await startInNewFolder(page, "Launch week");

	found = "none";
	await expect(task).toHaveText("Add a size filter");
	await expect(chip).toBeEnabled();
	await expect(page.getByRole("button", { name: "Folder: Launch week" })).toBeEnabled();
	await expect(sendButton).toBeEnabled();
	await sendButton.click();
	await expect.poll(() => requests.length).toBe(2);
	expect(requests[1]).toMatchObject({ clientRequestId: requests[0].clientRequestId, managerSessionId: "release", folder: "Launch week" });
	expect(requests[0]).not.toHaveProperty("folder");
});

test("a start that got no answer but went through is named, and opens @T0", async ({ page }) => {
	const { requests, workerId, task, sendButton } = await openNewTask(page, { loseFirstAnswer: true, lookup: () => "started" });
	await task.click();
	await page.keyboard.type("Add a size filter");
	await attach(page, TEXT);
	await expect(removeButton(page, TEXT)).toBeVisible();
	await sendButton.click();
	const started = page.getByTestId("started-task-strip");
	await expect(started).toContainText("Already started");
	await expect(started).toContainText("Size filter for the product list");
	await expect(task).toHaveText("");
	await expect(removeButton(page, TEXT)).toHaveCount(0);
	await expect(task).toHaveAttribute("contenteditable", "true");
	expect(requests).toHaveLength(1);
	await started.getByRole("button", { name: "Open" }).click();
	await expect(page).toHaveURL(new RegExp(`sessions/${workerId}`));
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
