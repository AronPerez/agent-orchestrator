import { expect, test, type Page } from "@playwright/test";
import { openNewTask, showNewSidebar, startInNewFolder } from "./support/new-task-goal";

type Fixture = Awaited<ReturnType<typeof losingEveryAnswer>>;
const started = (page: Page) => page.getByTestId("started-task-strip");
const waiting = (page: Page) => page.getByTestId("unsent-message-strip");
const approval = (page: Page) => page.getByRole("button", { name: "Approval policy for the next turn", exact: true });
const askForApproval = async (page: Page) => {
	await approval(page).click();
	await page.getByRole("menuitemradio", { name: /^Ask for approval/ }).click();
};

/** New task on a service that loses the answer to every start, and says what became of it when asked. With `refusal`, it refuses the first one instead. */
async function losingEveryAnswer(page: Page, refusal?: { code: string; message: string }) {
	const service: { says: "starting" | "started" | "none" | "unreachable" } = { says: "starting" };
	const fixture = await openNewTask(page, { refusal });
	const sent: Record<string, unknown>[] = [];
	await page.route("http://127.0.0.1:8080/api/v1/session-requests?**", (route) => {
		if (service.says === "unreachable") return route.abort("connectionrefused");
		const session = { id: fixture.workerId, projectId: "storefront", displayName: "Size filter for the product list" };
		return route.fulfill({ json: service.says === "started" ? { state: "started", session } : { state: service.says } });
	});
	await page.route(/\/api\/v1\/(orchestrators\/delegate|sessions)$/, (route) => {
		if (route.request().method() !== "POST") return route.fallback();
		sent.push(route.request().postDataJSON() as Record<string, unknown>);
		if (refusal && sent.length === 1) return route.fallback();
		return route.abort("connectionreset");
	});
	return {
		...fixture, service, sent,
		/** Sends what is on the page. Its answer is lost, and `says` is what the service then knows. */
		send: async (says: typeof service.says) => {
			const before = sent.length;
			service.says = says;
			await expect(fixture.sendButton).toBeEnabled();
			await fixture.sendButton.click();
			await expect.poll(() => sent.length).toBe(before + 1);
		},
	};
}

/** The first try may still be starting, or was refused, so its text is back in the box. */
async function firstTry(page: Page, goal = true, refusal?: { code: string; message: string }) {
	const fixture = await losingEveryAnswer(page, refusal);
	await fixture.task.click();
	await page.keyboard.type("Add a size filter");
	if (goal) {
		await fixture.goalButton.click();
		await page.keyboard.type("Ship the size filter");
		await fixture.limit.click();
		await page.getByRole("option", { name: "1 hour" }).click();
	}
	await fixture.send("starting");
	await expect(fixture.task).toHaveText("Add a size filter");
	return fixture;
}

const sameRequest = ({ sent }: Fixture) => expect(sent.at(-1)!.clientRequestId).toBe(sent[0]!.clientRequestId);
const kept = async (page: Page, { task }: Fixture) => {
	await expect(started(page)).toContainText("Already started", { timeout: 15_000 });
	await expect(task).toHaveText("Add a size filter");
};
const emptied = async (page: Page, { task }: Fixture) => {
	await expect(started(page)).toContainText("Already started", { timeout: 15_000 });
	await expect(task).toHaveText("");
};

const CHANGES = [
	{
		what: "goal", asks: { goal: "Ship the size filter and its tests" },
		change: (_page: Page, { goal }: Fixture) => goal.fill("Ship the size filter and its tests"),
		stays: (_page: Page, { goal }: Fixture) => expect(goal).toHaveValue("Ship the size filter and its tests"),
	},
	{
		what: "time limit", asks: { timeboxSeconds: 1800 },
		change: async (page: Page, { limit }: Fixture) => {
			await limit.click();
			await page.getByRole("option", { name: "30 minutes" }).click();
		},
		stays: (_page: Page, { limit }: Fixture) => expect(limit).toHaveText("30 minutes"),
	},
	{
		what: "approval setting", asks: { approvalMode: "accept-edits" },
		change: askForApproval,
		stays: (page: Page) => expect(approval(page)).toContainText("Ask for approval"),
	},
];

for (const { what, asks, change, stays } of CHANGES) for (const reached of ["at once", "later"]) {
	test(`a changed ${what} stays when the first try had started and the service says so ${reached} @T0`, async ({ page }) => {
		const fixture = await firstTry(page);
		await change(page, fixture);
		await fixture.send(reached === "at once" ? "started" : "unreachable");
		expect(fixture.sent[1]).toMatchObject({ ...asks, brief: "Add a size filter" });
		sameRequest(fixture);
		if (reached === "later") {
			await expect(waiting(page)).toContainText("Checking if this started");
			fixture.service.says = "started";
		}
		await kept(page, fixture);
		await stays(page, fixture);
	});
}

test("the same task sent again leaves the box when it had started @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await fixture.send("started");
	expect(fixture.sent[1]).toEqual(fixture.sent[0]);
	await emptied(page, fixture);
});

test("a changed text stays when the first try had started @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await fixture.task.fill("Add a size filter and sort");
	await fixture.send("started");
	await expect(started(page)).toContainText("Already started");
	await expect(fixture.task).toHaveText("Add a size filter and sort");
});

for (const changed of [false, true]) test(`a task sent as Terminal and then as Chat ${changed ? "stays when its goal was changed" : "leaves the box when nothing was"} @T0`, async ({ page }) => {
	const fixture = await firstTry(page, true, { code: "CHAT_DRIVER_UNAVAILABLE", message: "Chat is unavailable" });
	await page.getByRole("button", { name: "Create as Terminal UI", exact: true }).click();
	await expect.poll(() => fixture.sent.length).toBe(2);
	// It may still be starting. Its text is back before the box is free, so wait for the goal field.
	await expect(fixture.goal).toBeEnabled({ timeout: 15_000 });
	await expect(fixture.task).toHaveText("Add a size filter");
	if (changed) await fixture.goal.fill("Ship the size filter and its tests");
	await fixture.send("started");
	const [, terminal, chat] = fixture.sent;
	expect(chat).toMatchObject({ brief: "Add a size filter", goal: changed ? "Ship the size filter and its tests" : "Ship the size filter" });
	expect(chat).not.toHaveProperty("mode");
	// The same request id too.
	expect(terminal).toEqual({ ...chat, mode: "tui", goal: "Ship the size filter" });
	await (changed ? kept : emptied)(page, fixture);
	if (changed) await expect(fixture.goal).toHaveValue("Ship the size filter and its tests");
});

test("a goal changed after a reload stays, also when the page is reloaded while it waits @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await page.reload();
	await expect(fixture.goal).toHaveValue("Ship the size filter");
	await fixture.goal.fill("Ship the size filter and its tests");
	await fixture.send("unreachable");
	sameRequest(fixture);
	await expect(waiting(page)).toContainText("Checking if this started");
	await page.reload();
	await expect(waiting(page)).toContainText("Checking if this started");
	fixture.service.says = "started";
	await kept(page, fixture);
	await expect(fixture.goal).toHaveValue("Ship the size filter and its tests");
});

test("the same task sent again after a reload leaves the box when it had started @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await page.reload();
	await expect(fixture.goal).toHaveValue("Ship the size filter");
	await fixture.send("started");
	sameRequest(fixture);
	await emptied(page, fixture);
});

test("a goal changed back still counts as changed, since the task may run with the one between @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await fixture.goal.fill("Ship the size filter and its tests");
	await fixture.send("starting");
	await expect(fixture.goal).toBeEnabled();
	await fixture.goal.fill("Ship the size filter");
	await fixture.send("started");
	expect(fixture.sent[2]).toEqual(fixture.sent[0]);
	await kept(page, fixture);
});

test("what stayed goes out as a task of its own, which is judged by itself @T0", async ({ page }) => {
	const fixture = await firstTry(page);
	await fixture.goal.fill("Ship the size filter and its tests");
	await fixture.send("started");
	await kept(page, fixture);

	await fixture.send("starting");
	const own = fixture.sent[2]!.clientRequestId as string;
	expect(own).not.toBe(fixture.sent[0]!.clientRequestId);
	await expect(fixture.task).toHaveText("Add a size filter");
	expect(await page.evaluate(() => Object.keys(JSON.parse(localStorage.getItem("ao.newTask.sentRequests.v1:local")!)))).toEqual([own]);
	await fixture.send("started");
	expect(fixture.sent[3]).toEqual(fixture.sent[2]);
	await emptied(page, fixture);
	expect(await page.evaluate(() => localStorage.getItem("ao.newTask.sentRequests.v1:local"))).toBe("{}");
});

for (const changed of [false, true]) test(`a task for a manager and a folder ${changed ? "stays when its folder was changed" : "leaves the box when both are the same"} @T0`, async ({ page }) => {
	const fixture = await losingEveryAnswer(page);
	await showNewSidebar(page);
	await page.goto("about:blank");
	await page.goto("/#/new?project=storefront&manager=release");
	await expect(page.getByRole("button", { name: "Manager: release. Clear manager", exact: true })).toBeVisible();
	await startInNewFolder(page, "Launch week");
	await fixture.task.click();
	await page.keyboard.type("Add a size filter");
	await fixture.send("starting");
	await expect(fixture.task).toHaveText("Add a size filter");
	await expect(page.getByRole("button", { name: "Folder: Launch week", exact: true })).toBeEnabled();
	if (changed) {
		await page.getByRole("button", { name: "Folder: Launch week", exact: true }).click();
		await page.getByRole("menuitem", { name: "New folder" }).click();
		await page.getByRole("textbox", { name: "Folder name" }).fill("Later");
		await page.keyboard.press("Enter");
		await expect(page.getByRole("button", { name: "Folder: Later", exact: true })).toBeEnabled();
	}
	await fixture.send("started");
	expect(fixture.sent[1]).toMatchObject({ managerSessionId: "release", folder: changed ? "Later" : "Launch week" });
	sameRequest(fixture);
	await (changed ? kept : emptied)(page, fixture);
});

test("a model list with only a Default entry that loads between the tries is no change @T0", async ({ page }) => {
	const fixture = await losingEveryAnswer(page);
	let release = () => {};
	const models = new Promise<void>((resolve) => { release = resolve; });
	let listed = 0;
	await page.route(/\/api\/v1\/agents\/codex\/models(\/refresh)?(\?.*)?$/, async (route) => {
		await models;
		listed++;
		return route.fulfill({ json: { agent: "codex", selectionMode: "catalog", models: [{ id: "default", label: "Default", isDefault: true }], allowCustom: false } });
	});
	await page.goto("about:blank");
	await page.goto("/#/new?project=storefront");
	await fixture.task.click();
	await page.keyboard.type("Add a size filter");
	await fixture.send("starting");
	expect(listed).toBe(0);
	await expect(fixture.task).toHaveText("Add a size filter");
	release();
	await expect.poll(() => listed).toBeGreaterThan(0);
	await fixture.send("started");
	expect(fixture.sent[1]).toEqual(fixture.sent[0]);
	await emptied(page, fixture);
});

for (const changed of [false, true]) test(`a standalone session ${changed ? "stays when its approval setting was changed" : "leaves the box when nothing was"} @T0`, async ({ page }) => {
	const fixture = await losingEveryAnswer(page);
	await page.goto("about:blank");
	await page.goto("/#/new?project=__standalone__");
	await fixture.task.click();
	await page.keyboard.type("Add a size filter");
	await fixture.send("starting");
	await expect(fixture.task).toHaveText("Add a size filter");
	if (changed) await askForApproval(page);
	await fixture.send("started");
	expect(fixture.sent[1]).toMatchObject({ kind: "worker", prompt: "Add a size filter" });
	sameRequest(fixture);
	await (changed ? kept : emptied)(page, fixture);
});
