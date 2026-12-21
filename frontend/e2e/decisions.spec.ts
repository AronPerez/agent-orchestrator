import { expect, test, type Page } from "@playwright/test";
import type { components } from "../src/api/schema";
import { installFakeAgent, type FakeAgentController } from "./support/fake-bridge";

// Renderer integration for the Decisions page: the real decision API client,
// hooks, event transport, board, panel and search, against a small in-memory
// ledger behind the daemon's /api/v1/decisions routes. Ledger rules (state
// reduction, person-only writes, FTS ranking) are the daemon's and are covered
// by its own tests; this ledger only mirrors the transitions the page shows.

type Call = components["schemas"]["DecisionCallResponse"];
type Entry = components["schemas"]["DecisionEntryResponse"];

const HOST = "h_e2e";
const hour = 60 * 60 * 1000;
const iso = (msAgo: number) => new Date(Date.now() - msAgo).toISOString();

function call(id: string, title: string, overrides: Partial<Call> = {}): Call {
	return {
		id, link: `ao://decisions/${id}`, state: "needs_you", stateLabel: "Needs you", title,
		context: "Pick one so the session can continue.",
		options: [
			{ label: "Ship it", consequence: "Release today.", recommended: true },
			{ label: "Wait", consequence: "Release next week." },
		],
		links: [], projectId: "shop", projectName: "Shop", hostId: HOST, machineLabel: "mac-mini",
		ownerSessionId: `s-${id}`, ownerSessionName: `worker ${id}`, raisedAt: iso(3 * hour), retired: false,
		...overrides,
	};
}

class Ledger {
	calls = new Map<string, Call>();
	history = new Map<string, Entry[]>();
	failBoard = false;
	/** Reads of these calls wait for the promise before they are answered. */
	held = new Map<string, Promise<void>>();
	constructor(calls: Call[]) {
		for (const item of calls) {
			this.calls.set(item.id, item);
			const kind = item.state === "decided" ? "decided" : "raised";
			this.history.set(item.id, [{ id: `${item.id}-${kind}`, kind, text: kind === "decided" ? item.title : undefined, writtenAt: item.raisedAt, hostId: HOST, authorKind: "session", authorSession: item.ownerSessionId }]);
		}
	}
	board() {
		const doneSince = Date.now() - 7 * 24 * hour;
		const calls = [...this.calls.values()].filter((item) =>
			item.state === "needs_you" || item.state === "in_progress" || item.state === "decided" ||
			(item.state === "done" && !item.retired && Date.parse(item.outcomeAt ?? "") >= doneSince));
		return { calls, needsYouCount: calls.filter((item) => item.state === "needs_you").length, servingHostId: HOST, doneSince: new Date(doneSince).toISOString() };
	}
	search(q: string) {
		const words = q.toLowerCase();
		return [...this.calls.values()].filter((item) => item.title.toLowerCase().includes(words));
	}
	record(id: string, entry: Omit<Entry, "id" | "writtenAt" | "hostId">) {
		const entries = this.history.get(id)!;
		entries.push({ id: `${id}-${entries.length}`, writtenAt: new Date().toISOString(), hostId: HOST, ...entry });
	}
	answer(id: string, body: { choice: "option" | "other"; option?: number; note?: string }) {
		const item = this.calls.get(id)!;
		const chosenLabel = body.choice === "other" ? "Something else" : item.options[(body.option ?? 1) - 1]!.label;
		this.record(id, { kind: "answered", authorKind: "person", authorSurface: "desktop", choice: body.choice, option: body.option, note: body.note });
		Object.assign(item, { state: "in_progress", stateLabel: "In progress", choice: body.choice, option: body.option, chosenLabel, delivery: "pending", answeredAt: new Date().toISOString(), standingEntryId: `${id}-answer` });
		return item;
	}
	overrule(id: string, note: string) {
		const item = this.calls.get(id)!;
		this.record(id, { kind: "overruled", authorKind: "person", authorSurface: "desktop", note });
		Object.assign(item, { state: "in_progress", stateLabel: "In progress", note, delivery: "pending", answeredAt: new Date().toISOString(), standingEntryId: `${id}-overrule`, standingKind: "overruled" });
		return item;
	}
}

async function openDecisions(page: Page, ledger: Ledger, path = "/#/decisions", setup?: (page: Page) => Promise<void>) {
	await installFakeAgent(page, { projectId: "shop", projectName: "Shop", workers: [] });
	await page.route("http://127.0.0.1:8080/api/v1/decision-peers", (route) => route.fulfill({ json: { peers: [] } }));
	await page.route("http://127.0.0.1:8080/api/v1/decision-sync/status", (route) =>
		route.fulfill({ json: { hostId: HOST, machineLabel: "mac-mini", peers: [], origins: [], conflicts: [] } }));
	await setup?.(page);
	await page.route("http://127.0.0.1:8080/api/v1/decisions**", async (route) => {
		const url = new URL(route.request().url());
		const method = route.request().method();
		const segments = url.pathname.replace("/api/v1/decisions", "").split("/").filter(Boolean);
		if (method === "GET" && segments[0] === "board") {
			if (ledger.failBoard) {
				await route.fulfill({ status: 500, json: { error: "internal", code: "DECISION_BOARD_FAILED", message: "Unable to load decisions", requestId: "e2e-board" } });
				return;
			}
			await route.fulfill({ json: ledger.board() });
			return;
		}
		if (method === "GET" && segments.length === 0) {
			const q = url.searchParams.get("q");
			const calls = q ? ledger.search(q) : [...ledger.calls.values()].filter((item) => item.state === "needs_you");
			await route.fulfill({ json: { calls } });
			return;
		}
		const id = decodeURIComponent(segments[0] ?? "");
		const item = ledger.calls.get(id);
		if (!item) {
			await route.fulfill({ status: 404, json: { error: "not_found", code: "DECISION_NOT_FOUND", message: "Unknown call", requestId: "e2e-404" } });
			return;
		}
		if (method === "GET") {
			await ledger.held.get(id);
			await route.fulfill({ json: { call: item, history: ledger.history.get(id) } });
			return;
		}
		const body = route.request().postDataJSON() ?? {};
		if (segments[1] === "answer") await route.fulfill({ json: ledger.answer(id, body) });
		else if (segments[1] === "overrule") await route.fulfill({ json: ledger.overrule(id, body.note) });
		else if (segments[1] === "dismiss") {
			ledger.record(id, { kind: "dismissed", authorKind: "person", authorSurface: "desktop", note: body.note });
			await route.fulfill({ json: Object.assign(item, { state: "dismissed", stateLabel: "Dismissed" }) });
		} else await route.fulfill({ status: 400, json: { error: "bad_request", code: "UNSUPPORTED", message: "Not in this fake" } });
	});
	await page.goto(path);
}

const emitDecision = (page: Page, callId: string) =>
	page.evaluate((id) => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_updated", { callId: id }), callId);

test("decisions: the sidebar count opens what needs you, an answer moves on to the next, and live events refresh the board @T0", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_auth", "Which auth scheme for the proxy?", { streamSessionId: "nango", streamName: "Power BI and Nango" }),
		call("dec_node", "Drop Node 18?", { projectId: "orch", projectName: "agent-orchestrator", raisedAt: iso(20 * 60 * 1000) }),
		call("dec_retry", "Retry policy for webhooks", { state: "in_progress", stateLabel: "In progress", chosenLabel: "Ship it", delivery: "sent", deliveredToName: "worker 7", answeredAt: iso(hour) }),
		call("dec_done", "Where to store credentials?", { state: "done", stateLabel: "Done", chosenLabel: "Ship it", outcome: "Migrated to vault", outcomeAt: iso(5 * hour) }),
	]);
	await openDecisions(page, ledger, "/#/");

	// With calls waiting, the sidebar opens the list of them, longest-waiting first.
	const nav = page.getByRole("button", { name: "Decisions, needs you: 2" });
	await expect(nav).toContainText("2");
	await nav.click();
	await expect(page).toHaveURL(/#\/decisions\?view=needs/);
	const strip = page.getByRole("tablist", { name: "Decision tabs" });
	await expect(strip.getByRole("tab", { name: "Needs you 2" })).toHaveAttribute("aria-selected", "true");
	const waiting = page.getByRole("list", { name: "Calls that need you" });
	await expect(waiting.getByRole("listitem")).toHaveCount(2);
	await expect(waiting.getByRole("listitem").first()).toContainText("Which auth scheme for the proxy?");
	await expect(waiting.getByRole("listitem").first()).not.toContainText("Recommended: Ship it");

	// Opened from the list, the call fills the page; once answered, the next waiting call takes its place.
	await waiting.getByRole("button", { name: "Open Which auth scheme for the proxy?" }).click();
	await expect(page).toHaveURL(/view=needs&call=dec_auth|call=dec_auth&view=needs/);
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByRole("heading", { level: 2 })).toHaveText("Which auth scheme for the proxy?");
	await expect(panel.getByText("1/2", { exact: true })).toBeVisible();
	await panel.getByRole("button", { name: "Review Wait" }).click();
	await expect(panel.getByRole("heading", { name: "Review your answer" })).toBeVisible();
	await expect.poll(() => ledger.calls.get("dec_auth")?.state).toBe("needs_you");
	await expect(panel.getByText("The requesting session is unavailable. Your answer may be sent to the project orchestrator.")).toBeVisible();
	await expect(panel.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription("The requesting session is unavailable. Your answer may be sent to the project orchestrator.");
	await panel.getByRole("button", { name: "Send answer" }).click();
	await expect(page.getByRole("button", { name: "Decisions, needs you: 1" })).toBeVisible();
	await expect(page).toHaveURL(/call=dec_node/);
	await expect(panel.getByRole("heading", { level: 2 })).toHaveText("Drop Node 18?");
	await expect(panel.getByText("2/2", { exact: true })).toBeVisible();

	// The board shows where the answered call went.
	await strip.getByRole("tab", { name: "Board" }).click();
	const states = page.getByRole("list", { name: "Decision states" });
	await expect(states.getByRole("listitem")).toHaveText([/Needs you\s*1/, /In progress\s*2/, /Done\s*1/]);
	await expect(page.getByRole("region").first()).toHaveAttribute("aria-label", "agent-orchestrator");

	// Another surface delivers the answer; the page learns from the event alone.
	Object.assign(ledger.calls.get("dec_auth")!, { delivery: "sent", deliveredToName: "worker dec_auth" });
	ledger.record("dec_auth", { kind: "delivered", authorKind: "system", status: "sent", sessionName: "worker dec_auth" });
	await emitDecision(page, "dec_auth");
	await expect(page.getByRole("button", { name: /^Which auth scheme/ })).toContainText("Sent to worker dec_auth");
	// Opened again, the answered call is a receipt: where its answer went, and its history.
	await page.getByRole("button", { name: /^Which auth scheme/ }).click();
	await expect(panel.getByRole("heading", { level: 2 })).toHaveText("Which auth scheme for the proxy?");
	await expect(panel.getByRole("button", { name: "Change answer" })).toBeVisible();
	await expect(panel.locator("[data-decision-receipt]")).toContainText("Sent to worker dec_auth");
	await panel.getByRole("button", { name: "History" }).click();
	await expect(panel.getByRole("list", { name: "History" }).getByText("Answered: Wait")).toBeVisible();
	await expect(panel.getByRole("list", { name: "History" }).getByText("Sent to worker dec_auth")).toBeVisible();
});

for (const destination of ["List", "Board"]) {
	test(`decisions: switching to ${destination} during a receipt cancels the pending advance`, async ({ page }) => {
		const ledger = new Ledger([call("dec_a", "First question"), call("dec_b", "Second question")]);
		await page.clock.install();
		await openDecisions(page, ledger, destination === "List" ? "/#/decisions?call=dec_a" : "/#/decisions?view=list&call=dec_a");
		const panel = page.getByRole("complementary", { name: "Decision" });
		await panel.getByRole("button", { name: "Choose: Wait" }).click();
		const receipt = panel.locator("[data-decision-receipt]");
		await expect(receipt).toBeVisible();
		const tab = page.getByRole("tab", { name: destination, exact: true });
		await tab.click();
		await expect(tab).toHaveAttribute("aria-selected", "true");
		await page.clock.fastForward(1500);
		await expect(panel.getByRole("heading", { level: 2 })).toHaveText("First question");
		await expect(receipt).toBeVisible();
		await expect(page).toHaveURL(/call=dec_a/);
	});
}

test("decisions: Needs you counts consecutive answers from any starting row @P0", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_a", "First question", { raisedAt: iso(3 * hour) }),
		call("dec_b", "Second question", { raisedAt: iso(2 * hour) }),
		call("dec_c", "Third question", { raisedAt: iso(hour) }),
	]);
	await openDecisions(page, ledger, "/#/decisions?view=needs");
	await page.getByRole("button", { name: "Open Third question" }).click();
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByText("1/3", { exact: true })).toBeVisible();
	for (const [title, progress] of [["First question", "2/3"], ["Second question", "3/3"]]) {
		await panel.getByRole("button", { name: "Review Wait" }).click();
		await panel.getByRole("button", { name: "Send answer" }).click();
		await expect(panel.getByRole("heading", { level: 2 })).toHaveText(title);
		await expect(panel.getByText(progress, { exact: true })).toBeVisible();
	}
});

test("decisions: the bell opens a waiting call over the page, an answer moves to the next, and the last one closes it", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_first", "Rotate the signing key now?", { raisedAt: iso(3 * hour) }),
		call("dec_second", "Pin the SDK to 4.2?", { raisedAt: iso(hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	const bell = page.locator("[data-telemetry-id='topbar.notifications']");
	await bell.click();
	const inbox = page.getByRole("group", { name: "Decisions needing you" });
	await expect(inbox.getByText("Recommended: Ship it").first()).toBeVisible();
	await inbox.getByRole("button", { name: "Open · 1 other option" }).first().click();

	// The call opens over the page, the longest-waiting first, and the bell closes.
	const overlay = page.getByRole("dialog", { name: "Decision 1 of 2" });
	await expect(overlay.getByRole("heading", { level: 2 })).toHaveText("Rotate the signing key now?");
	await expect(inbox).toHaveCount(0);
	await overlay.getByRole("button", { name: "Choose: Wait" }).click();
	// After the receipt, the other waiting call takes its place.
	await expect(page.getByRole("dialog").getByRole("heading", { level: 2 })).toHaveText("Pin the SDK to 4.2?");
	await page.getByRole("dialog").getByRole("button", { name: "Choose: Ship it" }).click();
	// The last one answered, the overlay closes and focus is back on the bell.
	await expect(page.getByRole("dialog")).toHaveCount(0);
	await expect(bell).toBeFocused();
	expect(ledger.calls.get("dec_first")!.chosenLabel).toBe("Wait");
	expect(ledger.calls.get("dec_second")!.chosenLabel).toBe("Ship it");
});

test("decisions: List keeps a filtered decision and its draft through keyboard navigation and resizing", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_first", "Which rollout?", { raisedAt: iso(3 * hour) }),
		call("dec_second", "Keep drafts?", { raisedAt: iso(hour) }),
		call("dec_done", "Completed decision", { state: "done", stateLabel: "Done", outcome: "Done", outcomeAt: iso(hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	await page.getByRole("tab", { name: "List", exact: true }).click();
	const rows = page.getByRole("list", { name: "List" }).getByRole("button");
	await expect(rows).toHaveCount(3);
	const filter = page.getByRole("combobox", { name: "Decision states" });
	await filter.click();
	await page.getByRole("option", { name: "Needs you" }).click();
	await expect(rows).toHaveCount(2);
	await expect(page).toHaveURL(/state=needs_you/);
	await filter.focus();
	await page.keyboard.press("Tab");
	await expect(rows.first()).toBeFocused();
	await page.keyboard.press("ArrowDown");
	await page.keyboard.press("Enter");
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByRole("heading", { level: 2 })).toHaveText("Keep drafts?");
	await panel.getByRole("button", { name: "Add a note" }).click();
	const note = page.getByLabel("Note for the session");
	await note.fill("Keep this draft");
	await panel.getByRole("button", { name: "Keep open" }).click();
	await page.setViewportSize({ width: 620, height: 900 });
	await expect(rows.first()).toBeHidden();
	await panel.getByRole("button", { name: "Back to list" }).click();
	await expect(rows.last()).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(note).toHaveValue("Keep this draft");
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect(rows.last()).toHaveAttribute("aria-current", "true");
	await expect(rows).toHaveCount(2);
	await expect(note).toHaveValue("Keep this draft");
});

test("decisions: search covers closed and old calls and opens them in the panel", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_live", "Auth retries"),
		call("dec_dismissed", "Auth vendor choice", { state: "dismissed", stateLabel: "Dismissed" }),
		call("dec_old", "Auth library", { state: "done", stateLabel: "Done", outcome: "Picked slog", outcomeAt: iso(30 * 24 * hour) }),
	]);
	await openDecisions(page, ledger);
	await expect(page.getByRole("button", { name: /^Auth retries/ })).toBeVisible();
	await expect(page.getByRole("button", { name: /^Auth library/ })).toHaveCount(0);

	await page.getByRole("button", { name: "Search all decisions" }).click();
	await page.getByRole("searchbox", { name: "Search all decisions" }).fill("auth");
	await expect(page).toHaveURL(/q=auth/);
	const results = page.getByRole("list", { name: "Search results" });
	await expect(results.getByRole("button")).toHaveCount(3);
	await results.getByRole("button", { name: /Auth library/ }).click();
	await expect(page.getByRole("complementary", { name: "Decision" }).getByRole("heading", { level: 2 })).toHaveText("Auth library");
	await expect(page).toHaveURL(/call=dec_old/);

	await page.getByRole("searchbox", { name: "Search all decisions" }).fill("zzz");
	await expect(page.getByText("No decisions match “zzz”")).toBeVisible();
	await page.getByRole("button", { name: "Clear search" }).click();
	await expect(page.getByRole("list", { name: "Decision states" })).toBeVisible();
});

test("decisions: keyboard alone moves between cards, opens one and closes it", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_a", "First question", { raisedAt: iso(5 * hour) }),
		call("dec_b", "Second question", { raisedAt: iso(2 * hour) }),
		call("dec_c", "In flight", { state: "in_progress", stateLabel: "In progress", chosenLabel: "Ship it", delivery: "pending", answeredAt: iso(hour) }),
	]);
	await openDecisions(page, ledger);
	const first = page.getByRole("button", { name: /^First question/ });
	await first.focus();
	await page.keyboard.press("ArrowDown");
	await expect(page.getByRole("button", { name: /^Second question/ })).toBeFocused();
	await page.keyboard.press("ArrowUp");
	await page.keyboard.press("ArrowRight");
	await expect(page.getByRole("button", { name: /^In flight/ })).toBeFocused();
	await page.keyboard.press("Enter");
	await expect(page).toHaveURL(/call=dec_c/);
	// Arrowing on shows the next card's details, here a card whose details were showing a moment ago.
	// They pass Escape on, so one press still closes the call.
	await page.keyboard.press("ArrowLeft");
	await expect(page.locator("[data-slot='tooltip-content']").filter({ hasText: "question" })).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(page).not.toHaveURL(/call=/);
	await expect(page.getByRole("complementary", { name: "Decision" })).toHaveCount(0);
	// That card's details went with the key. Focus is back on the opened card, which shows its own.
	await expect(page.locator("[data-slot='tooltip-content']").filter({ hasText: "question" })).toHaveCount(0);
	await expect(page.getByRole("button", { name: /^In flight/ })).toBeFocused();
});

test("decisions: a failed board load explains itself and recovers on retry", async ({ page }) => {
	const ledger = new Ledger([call("dec_a", "Recovered question")]);
	ledger.failBoard = true;
	await openDecisions(page, ledger);
	const alert = page.getByRole("alert").filter({ hasText: "Unable to load decisions" });
	await expect(alert).toContainText("Request e2e-board", { timeout: 10_000 });
	ledger.failBoard = false;
	await alert.getByRole("button", { name: "Retry" }).click();
	await expect(page.getByRole("button", { name: /^Recovered question/ })).toBeVisible();
});

test("decisions: a narrow window puts each stream's name above its row", async ({ page }) => {
	await page.setViewportSize({ width: 820, height: 800 });
	const ledger = new Ledger([call("dec_a", "Narrow question", { streamSessionId: "epic", streamName: "Checkout epic" })]);
	await openDecisions(page, ledger);
	const name = page.locator("[data-slot='decision-row-name']").filter({ hasText: "Checkout epic" });
	const card = page.getByRole("button", { name: /^Narrow question/ });
	await expect(card).toBeVisible();
	const nameBox = (await name.boundingBox())!;
	const cardBox = (await card.boundingBox())!;
	expect(nameBox.y + nameBox.height).toBeLessThanOrEqual(cardBox.y + 1);
});

test("decisions: a decision made for the person has its own lane and can be overruled with a note", async ({ page }) => {
	const decided = (id: string, title: string, overrides: Partial<Call> = {}): Call => call(id, title, {
		state: "decided", stateLabel: "Decided for you", options: [], context: "It repeats #11, which is further along.",
		decided: { key: "pr_hygiene", undo: "Reopen #12; its branch is kept.", verify: "One open PR remains for the ticket.", carriedOut: false },
		...overrides,
	});
	const ledger = new Ledger([
		decided("dec_close", "Closed the duplicate pull request #12"),
		decided("dec_label", "Labelled stale issues", { decided: { undo: "Remove the stale label.", carriedOut: true, carriedOutAt: iso(hour), outsidePolicy: "kind_reserved" } }),
	]);
	await openDecisions(page, ledger);
	await expect(page.getByRole("heading", { name: "No decisions yet" })).toHaveCount(0);
	const states = page.getByRole("list", { name: "Decision states" });
	await expect(states.getByRole("listitem")).toHaveText([/Needs you\s*0/, /Decided for you\s*2/, /In progress\s*0/, /Done\s*0/]);
	await expect(page.getByRole("button", { name: /^Labelled stale issues/ })).toContainText("Carried out");

	await page.getByRole("button", { name: /^Closed the duplicate/ }).click();
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByText("Reopen #12; its branch is kept.")).toBeVisible();
	await expect(panel.getByText("One open PR remains for the ticket.")).toBeVisible();
	await panel.getByRole("button", { name: "Overrule" }).click();
	await expect(panel.getByText("Say what to do instead.")).toBeVisible();
	await panel.getByRole("textbox", { name: "What to do instead" }).fill("Keep both open.");
	await panel.getByRole("button", { name: "Overrule" }).click();
	await expect(states.getByRole("listitem")).toHaveText([/Needs you\s*0/, /Decided for you\s*1/, /In progress\s*1/, /Done\s*0/]);
	await panel.getByRole("button", { name: "History" }).click();
	await expect(panel.getByRole("list", { name: "History" }).getByText(/Overruled/)).toBeVisible();
	await expect(panel.getByRole("button", { name: "Record outcome" })).toBeVisible();
	await expect(panel.getByRole("button", { name: "Send decision" })).toHaveCount(0);
});

test("decisions: a call another machine owns says where it waits, and the footer tells sync freshness", async ({ page }) => {
	const remote = call("dec_far", "Cache for the laptop build?", {
		hostId: "h_laptop", machineLabel: "laptop", state: "in_progress", stateLabel: "In progress",
		chosenLabel: "Ship it", delivery: "pending", answeredAt: iso(hour),
	});
	const ledger = new Ledger([remote]);
	const laptop = { hostId: "h_laptop", label: "laptop", direction: "outbound" as const, state: "linked_in_sync" as const, inSync: true, clockAheadMs: 0, lastSuccessAt: iso(30_000) };
	let status: components["schemas"]["DecisionSyncStatusResponse"] = {
		hostId: HOST, machineLabel: "mac-mini", conflicts: [],
		peers: [laptop], origins: [{ hostId: "h_laptop", machineLabel: "laptop", lastHeardAt: iso(30_000) }],
	};
	await openDecisions(page, ledger, "/#/decisions", async (p) => {
		await p.route("http://127.0.0.1:8080/api/v1/decision-sync/status", (route) => route.fulfill({ json: status }));
	});

	const card = page.getByRole("button", { name: /^Cache for the laptop build/ });
	await expect(card).toContainText("Not delivered yet · waiting for laptop");
	const footer = page.getByTestId("decision-sync-footer");
	await expect(footer).toHaveText("In sync with laptop");

	// The laptop goes quiet, then stops accepting this computer.
	status = { ...status, peers: [{ ...laptop, state: "revoked" }], origins: [{ hostId: "h_laptop", machineLabel: "laptop", lastHeardAt: iso(3 * hour) }] };
	await page.evaluate(() => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_sync_updated", { hostId: "h_laptop" }));
	await expect(footer).toHaveText("laptop no longer accepts this computer. Turn Sync decisions off and on again.");
	await expect(card).toContainText("Not delivered yet · laptop last heard 3 hours ago");

	// The laptop's delivery arrives by sync.
	Object.assign(remote, { delivery: "sent", deliveredToName: "worker far" });
	await emitDecision(page, "dec_far");
	await expect(card).toContainText("Sent to worker far");
});

test("decisions: streams fold to their counts, folds survive a reload, and Done keeps its newest three with the rest in the archive", async ({ page }) => {
	const done = (n: number) => call(`dec_done${n}`, `Finished ${n}`, {
		state: "done", stateLabel: "Done", chosenLabel: "Ship it", outcome: `Shipped ${n}`, answeredAt: iso((n + 1) * hour), outcomeAt: iso(n * hour),
	});
	const ledger = new Ledger([
		call("dec_a", "Stream question", { streamSessionId: "epic", streamName: "Checkout epic" }),
		call("dec_b", "Project question"),
		...[1, 2, 3, 4, 5].map(done),
	]);
	await openDecisions(page, ledger);

	const toggle = page.getByRole("group", { name: "Checkout epic" }).getByRole("button", { name: /Checkout epic/ });
	await expect(toggle).toHaveAttribute("aria-expanded", "true");
	await toggle.click();
	await expect(toggle).toHaveAttribute("aria-expanded", "false");
	await expect(page.getByRole("button", { name: /^Stream question/ })).toHaveCount(0);
	await expect(page.getByRole("group", { name: "Checkout epic" }).getByTestId("decision-fold-count").first()).toHaveText("1");

	await page.reload();
	await expect(page.getByRole("button", { name: /^Project question/ })).toBeVisible();
	await expect(page.getByRole("group", { name: "Checkout epic" }).getByRole("button", { name: /Checkout epic/ })).toHaveAttribute("aria-expanded", "false");

	// The board draws the three newest; the rest are in the archive, which opens at this stream.
	await expect(page.getByRole("button", { name: /^Finished/ })).toHaveCount(3);
	await page.getByRole("button", { name: "2 more" }).click();
	const archive = page.getByRole("dialog", { name: "Done decisions" });
	await expect(archive.getByRole("gridcell")).toHaveCount(5);
	await archive.getByRole("combobox", { name: "Search done decisions" }).fill("Finished 5");
	await expect(archive.getByRole("gridcell")).toHaveCount(1);
	await page.keyboard.press("Enter");
	await expect(archive).toHaveCount(0);
	await expect(page).toHaveURL(/call=dec_done5/);
	// The opened decision is past the cap, and the board shows it all the same.
	await expect(page.getByRole("button", { name: /^Finished 5/ })).toHaveAttribute("aria-current", "true");
	await page.getByRole("complementary", { name: "Decision" }).getByRole("button", { name: "Close decision" }).click();

	await page.getByRole("button", { name: "Collapse all" }).click();
	await expect(page.locator("[data-decision-card]")).toHaveCount(0);
	await page.getByRole("button", { name: "Expand all" }).click();
	await expect(page.getByRole("button", { name: /^Stream question/ })).toBeVisible();
});

test("decisions: the project and stream list narrows the board, survives a reload, and hides", async ({ page }) => {
	const cloud = { projectId: "cloud", projectName: "skyvern-cloud" };
	const ledger = new Ledger([
		call("dec_shop", "Shop question"),
		call("dec_wide", "Cloud question", cloud),
		call("dec_epic", "Epic question", { ...cloud, streamSessionId: "epic", streamName: "Checkout epic" }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	const list = page.getByRole("tree", { name: "Projects and streams" });
	const states = page.getByRole("list", { name: "Decision states" });
	await expect(list.getByRole("treeitem", { name: /^All projects/ })).toHaveAttribute("aria-selected", "true");
	await expect(states.getByRole("listitem").first()).toHaveText(/Needs you\s*3/);

	await list.getByRole("treeitem", { name: /^skyvern-cloud/ }).click();
	await expect(page).toHaveURL(/project=cloud/);
	await expect(page.getByRole("button", { name: /^Cloud question/ })).toBeVisible();
	await expect(page.getByRole("button", { name: /^Shop question/ })).toHaveCount(0);
	await expect(states.getByRole("listitem").first()).toHaveText(/Needs you\s*2/);

	await list.getByRole("treeitem", { name: /^Checkout epic/ }).click();
	await expect(page).toHaveURL(/stream=/);
	await expect(page.getByRole("button", { name: /^Cloud question/ })).toHaveCount(0);

	await page.reload();
	await expect(page.getByRole("button", { name: /^Epic question/ })).toBeVisible();
	await expect(list.getByRole("treeitem", { name: /^Checkout epic/ })).toHaveAttribute("aria-selected", "true");

	// The keyboard alone goes back to every project.
	await list.getByRole("treeitem", { name: /^Checkout epic/ }).focus();
	await page.keyboard.press("Home");
	await page.keyboard.press("Enter");
	await expect(page).not.toHaveURL(/project=/);
	await expect(page.getByRole("button", { name: /^Shop question/ })).toBeVisible();

	await page.getByRole("button", { name: "Hide project list" }).click();
	await expect(list).toHaveCount(0);
	await page.reload();
	await expect(page.getByRole("button", { name: /^Shop question/ })).toBeVisible();
	await expect(list).toHaveCount(0);
	await page.getByRole("button", { name: "Show project list" }).click();
	await expect(list).toBeVisible();

	// A pane too narrow for both keeps the board and drops the list.
	await page.setViewportSize({ width: 620, height: 800 });
	await expect(list).toBeHidden();
	await expect(page.getByRole("button", { name: /^Shop question/ })).toBeVisible();
});

test("decisions: a decision kept open becomes a tab that fills the page, keeps what was typed, and asks before discarding it", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_a", "First question", { raisedAt: iso(5 * hour) }),
		call("dec_b", "Second question", { raisedAt: iso(2 * hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	const strip = page.getByRole("tablist", { name: "Decision tabs" });
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List"]);

	// View one beside the board, start a note, then keep it open.
	await page.getByRole("button", { name: /^First question/ }).click();
	await panel.getByRole("button", { name: "Add a note" }).click();
	await panel.getByRole("textbox", { name: "Note for the session" }).fill("ship it dark");
	await panel.getByRole("button", { name: "Keep open" }).click();
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List", "First question"]);
	await expect(panel.getByRole("textbox", { name: "Note for the session" })).toHaveValue("ship it dark");

	// Its tab fills the page; the board's tab brings the board back as it was.
	await strip.getByRole("tab", { name: "First question" }).click();
	await expect(page).toHaveURL(/tab=dec_a/);
	await expect(page.getByRole("group", { name: "Decisions board" })).toBeHidden();
	await expect(panel.getByRole("heading", { level: 2 })).toHaveText("First question");
	await expect(panel.getByRole("textbox", { name: "Note for the session" })).toHaveValue("ship it dark");
	await strip.getByRole("tab", { name: "Board" }).click();
	await expect(page).not.toHaveURL(/tab=/);
	await expect(page.getByRole("button", { name: /^Second question/ })).toBeVisible();
	await expect(panel.getByRole("textbox", { name: "Note for the session" })).toHaveValue("ship it dark");

	// A second one is kept from the keyboard, and the tabs survive a reload.
	await page.getByRole("button", { name: /^Second question/ }).focus();
	await page.keyboard.press("Shift+Enter");
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List", "First question", "Second question"]);
	await page.reload();
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List", "First question", "Second question"]);

	// Closing a tab with unsent text asks first; one without does not.
	await strip.getByRole("tab", { name: "Second question" }).click();
	await panel.getByRole("button", { name: "Add a note" }).click();
	await panel.getByRole("textbox", { name: "Note for the session" }).fill("not sent yet");
	await page.getByRole("button", { name: "Close Second question" }).click();
	const confirm = page.getByRole("dialog", { name: "Close this decision?" });
	await confirm.getByRole("button", { name: "Cancel" }).click();
	await expect(panel.getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");
	await page.getByRole("button", { name: "Close First question" }).click();
	await expect(confirm).toHaveCount(0);
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List", "Second question"]);
	await page.getByRole("button", { name: "Close Second question" }).click();
	await confirm.getByRole("button", { name: "Close and discard" }).click();
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List"]);
	await expect(page.getByRole("button", { name: /^First question/ })).toBeVisible();
});

test("decisions: overflowing tabs stay reachable, a hidden list still names its filter, and the last tab hands focus back to the board", async ({ page }) => {
	const cloud = { projectId: "cloud", projectName: "skyvern-cloud" };
	const calls = Array.from({ length: 12 }, (_, index) => call(`dec_${index + 1}`, `Question number ${index + 1}`, index % 2 ? cloud : {}));
	const ledger = new Ledger(calls);
	await page.setViewportSize({ width: 1000, height: 800 });
	await openDecisions(page, ledger, "/#/decisions", async (target) => {
		await target.addInitScript((ids) => {
			// Twelve decisions kept open, seeded once so later reloads keep what the test did.
			if (window.sessionStorage.getItem("e2e-tabs-seeded")) return;
			window.sessionStorage.setItem("e2e-tabs-seeded", "1");
			window.localStorage.setItem("ao.decisions.open-tabs.v1", JSON.stringify(ids));
		}, calls.map((item) => item.id));
	});
	const strip = page.getByRole("tablist", { name: "Decision tabs" });
	const tab = (n: number) => strip.getByRole("tab", { name: `Question number ${n}`, exact: true });
	await expect(strip.getByRole("tab")).toHaveCount(15);

	// More tabs than fit: the last one starts out of sight, and both the keyboard and the pointer reach it.
	await expect(tab(12)).not.toBeInViewport();
	await strip.getByRole("tab", { name: "Board" }).focus();
	await page.keyboard.press("End");
	await expect(tab(12)).toBeFocused();
	await expect(tab(12)).toBeInViewport();
	await tab(1).click();
	await expect(page).toHaveURL(/tab=dec_1(?!\d)/);
	await tab(12).click();
	await expect(page).toHaveURL(/tab=dec_12/);
	await expect(tab(12)).toBeInViewport();
	await strip.getByRole("tab", { name: "Board" }).click();

	// A narrowed board keeps saying what it is narrowed to once the list gives way, and offers the way back.
	const list = page.getByRole("tree", { name: "Projects and streams" });
	const chip = page.getByRole("button", { name: "Showing skyvern-cloud. Show all projects" });
	await list.getByRole("treeitem", { name: /^skyvern-cloud/ }).click();
	await expect(page).toHaveURL(/project=cloud/);
	await expect(chip).toBeHidden();
	await page.setViewportSize({ width: 620, height: 800 });
	await expect(list).toBeHidden();
	await expect(chip).toBeVisible();
	await chip.click();
	await expect(page).not.toHaveURL(/project=/);
	await expect(chip).toHaveCount(0);
	await page.setViewportSize({ width: 1000, height: 800 });

	// Closing every tab from the keyboard: focus walks back along the strip, then lands on the last decision's card.
	await tab(12).focus();
	for (let remaining = 12; remaining > 1; remaining -= 1) {
		await page.keyboard.press("Delete");
		await expect(tab(remaining - 1)).toBeFocused();
	}
	await page.keyboard.press("Delete");
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List"]);
	await expect(page.getByRole("button", { name: /^Question number 1(?!\d)/ })).toBeFocused();
});

test("decisions: the done archive moves one selection through its grid as laid out and widens past its stream", async ({ page }) => {
	const epic = { streamSessionId: "epic", streamName: "Checkout epic" };
	const done = (id: string, title: string, n: number, extra: Partial<Call> = {}) => call(id, title, {
		state: "done", stateLabel: "Done", chosenLabel: "Ship it", outcome: `Outcome of ${title}`, answeredAt: iso((n + 1) * hour), outcomeAt: iso(n * hour), ...extra,
	});
	const ledger = new Ledger([
		call("dec_open", "Open question", epic),
		...[1, 2, 3, 4, 5, 6, 7].map((n) => done(`epic_${n}`, `Epic done ${n}`, n, epic)),
		done("wide_1", "Project done", 8),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	await page.getByRole("group", { name: "Checkout epic" }).getByRole("button", { name: "4 more" }).click();
	const archive = page.getByRole("dialog", { name: "Done decisions" });
	const field = archive.getByRole("combobox", { name: "Search done decisions" });
	const selected = archive.locator("[role='gridcell'][aria-selected='true']");
	await expect(archive.getByRole("gridcell")).toHaveCount(7);
	await expect(field).toBeFocused();
	await expect(selected).toContainText("Epic done 1");

	// Three or more to a row at this width: Right steps one card, Down one row in the same column.
	const columns = await archive.getByRole("grid").evaluate((grid) => getComputedStyle(grid).gridTemplateColumns.split(" ").length);
	expect(columns).toBeGreaterThanOrEqual(3);
	await page.keyboard.press("ArrowRight");
	await expect(selected).toContainText("Epic done 2");
	await page.keyboard.press("ArrowDown");
	await expect(selected).toContainText(`Epic done ${2 + columns}`);
	await page.keyboard.press("Home");
	await expect(selected).toContainText("Epic done 1");
	await expect(field).toBeFocused();

	// The chip widens it to every stream; the pointer takes the selection when it moves.
	await archive.getByRole("button", { name: "Showing Shop: Checkout epic. Show every done decision" }).click();
	await expect(archive.getByRole("gridcell")).toHaveCount(8);
	await archive.getByRole("button", { name: /^Project done/ }).hover();
	await expect(selected).toContainText("Project done");
	await archive.getByRole("button", { name: /^Project done/ }).click();
	await expect(archive).toHaveCount(0);
	await expect(page.getByRole("complementary", { name: "Decision" }).getByRole("heading", { level: 2 })).toHaveText("Project done");
});

test("decisions: closing the done archive returns focus to its button, or to the chosen card when that button is gone", async ({ page }) => {
	const epic = { streamSessionId: "epic", streamName: "Checkout epic" };
	const done = (n: number) => call(`epic_${n}`, `Epic done ${n}`, {
		state: "done", stateLabel: "Done", chosenLabel: "Ship it", outcome: `Outcome ${n}`, answeredAt: iso((n + 1) * hour), outcomeAt: iso(n * hour), ...epic,
	});
	// Four done: three on the board and one behind "1 more".
	const ledger = new Ledger([call("dec_open", "Open question", epic), ...[1, 2, 3, 4].map(done)]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	const more = page.getByRole("button", { name: "1 more" });
	const archive = page.getByRole("dialog", { name: "Done decisions" });

	await more.focus();
	await page.keyboard.press("Enter");
	await expect(archive.getByRole("combobox", { name: "Search done decisions" })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(archive).toHaveCount(0);
	await expect(more).toBeFocused();

	// Choosing the one that was out of sight puts it on the board, so nothing is left behind "more".
	await page.keyboard.press("Enter");
	await page.keyboard.press("End");
	await expect(archive.locator("[role='gridcell'][aria-selected='true']")).toContainText("Epic done 4");
	await page.keyboard.press("Enter");
	await expect(archive).toHaveCount(0);
	await expect(page).toHaveURL(/call=epic_4/);
	await expect(more).toHaveCount(0);
	await expect(page.getByRole("button", { name: /^Epic done 4/ })).toBeFocused();
});

test("decisions: cancelling the discard prompt returns focus to that tab, and the last tab closed over a search hands focus to its result", async ({ page }) => {
	const ledger = new Ledger([
		call("dec_a", "Auth retries", { raisedAt: iso(5 * hour) }),
		call("dec_b", "Billing limits", { raisedAt: iso(2 * hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger);
	const strip = page.getByRole("tablist", { name: "Decision tabs" });
	const panel = page.getByRole("complementary", { name: "Decision" });
	const confirm = page.getByRole("dialog", { name: "Close this decision?" });
	const tab = strip.getByRole("tab", { name: "Billing limits" });

	// A kept decision with unsent text: closing it asks first.
	await page.getByRole("button", { name: /^Billing limits/ }).focus();
	await page.keyboard.press("Shift+Enter");
	await tab.click();
	await panel.getByRole("button", { name: "Add a note" }).click();
	await panel.getByRole("textbox", { name: "Note for the session" }).fill("not sent yet");

	// Backing out, by Escape or by Cancel, puts focus on the tab that was asked about.
	await tab.focus();
	await page.keyboard.press("Delete");
	await expect(confirm).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(confirm).toHaveCount(0);
	await expect(tab).toBeFocused();
	await page.getByRole("button", { name: "Close Billing limits" }).click();
	await confirm.getByRole("button", { name: "Cancel" }).click();
	await expect(confirm).toHaveCount(0);
	await expect(tab).toBeFocused();
	await expect(panel.getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");

	// Search results take the board's place. Closing the last tab over them lands on that decision's result.
	await page.getByRole("searchbox", { name: "Search all decisions" }).or(page.getByRole("button", { name: "Search all decisions" })).click();
	await page.getByRole("searchbox", { name: "Search all decisions" }).fill("limits");
	await expect(page).toHaveURL(/q=limits/);
	const result = page.getByRole("list", { name: "Search results" }).getByRole("button", { name: /Billing limits/ });
	await expect(result).toBeVisible();
	await tab.focus();
	await page.keyboard.press("Delete");
	await confirm.getByRole("button", { name: "Close and discard" }).click();
	await expect(strip.getByRole("tab")).toHaveText([/^Needs you/, "Board", "List"]);
	await expect(result).toBeFocused();
});


test("decisions: keeps one draft through resize and returns to the right row @P0", async ({ page }) => {
	const ledger = new Ledger([
		call("D01", "Choose a delivery window", { ownerSessionId: "session-example-0123456789", ownerSessionName: "Delivery worker", raisedAt: iso(5 * hour) }),
		call("D02", "Choose a retry interval", { ownerSessionId: "session-example-9876543210", ownerSessionName: "Queue worker", raisedAt: iso(2 * hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	let posts = 0;
	page.on("request", (request) => { if (request.method() === "POST" && request.url().includes("/api/v1/decisions")) posts++; });
	await openDecisions(page, ledger, "/#/decisions?view=needs");
	await page.getByRole("button", { name: "Open Choose a delivery window" }).click();
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByRole("heading", { name: "Choose a delivery window" })).toBeVisible();
	await panel.getByRole("button", { name: "Review Ship it, recommended" }).click();
	await panel.getByRole("button", { name: "Add a note (optional)" }).click();
	await page.getByLabel("Note for the session (optional)").fill("Check returns");
	await page.setViewportSize({ width: 620, height: 900 });
	const list = page.getByRole("list", { name: "Calls that need you" });
	await expect(list).toBeHidden();
	await panel.getByRole("button", { name: / session · / }).click();
	await expect(page.getByText("session-example-0123456789", { exact: true }).filter({ visible: true })).toBeVisible();
	await expect(page.getByLabel("Note for the session (optional)")).toHaveValue("Check returns");
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect(list).toBeVisible();
	await expect(page.getByLabel("Note for the session (optional)")).toHaveValue("Check returns");
	await list.getByRole("button", { name: "Open Choose a retry interval" }).click();
	await list.getByRole("button", { name: "Open Choose a delivery window" }).click();
	await expect(page.getByLabel("Note for the session (optional)")).toHaveValue("Check returns");
	await expect(page.getByRole("region", { name: "Review your answer" })).toHaveCount(1);
	await panel.getByRole("button", { name: "Close decision" }).click();
	await expect(list.getByRole("button", { name: "Open Choose a delivery window" })).toBeFocused();
	await list.getByRole("button", { name: "Open Choose a retry interval" }).click();
	await panel.getByRole("button", { name: "Close decision" }).click();
	await expect(list.getByRole("button", { name: "Open Choose a retry interval" })).toBeFocused();
	await page.getByRole("button", { name: "Close Choose a delivery window" }).click();
	await page.getByRole("dialog", { name: "Close this decision?" }).getByRole("button", { name: "Close and discard" }).click();

	const container = page.locator("[data-decision-needs-container]");
	const inset = await page.evaluate(() => window.innerWidth - document.querySelector("[data-decision-needs-container]")!.getBoundingClientRect().width);
	await list.getByRole("button", { name: "Open Choose a delivery window" }).click();
	await page.setViewportSize({ width: Math.round(760 + inset), height: 900 });
	await expect.poll(() => container.evaluate((el) => el.getBoundingClientRect().width)).toBe(760);
	await expect(list).toBeHidden();
	await page.setViewportSize({ width: Math.round(761 + inset), height: 900 });
	await expect.poll(() => container.evaluate((el) => el.getBoundingClientRect().width)).toBe(761);
	await expect(list).toBeVisible();
	await panel.getByRole("button", { name: "Close decision" }).click();
	await page.setViewportSize({ width: 620, height: 900 });
	const firstRow = list.getByRole("button", { name: "Open Choose a delivery window" });
	await firstRow.focus();
	await page.keyboard.press("Enter");
	await expect(list).toBeHidden();
	await expect.poll(() => panel.evaluate((el) => el.contains(document.activeElement))).toBe(true);
	for (let index = 0; index < 8; index++) {
		await page.keyboard.press("Tab");
		await expect.poll(() => page.evaluate(() => document.querySelector("[data-decision-needs-container] > main")?.contains(document.activeElement))).toBe(false);
	}
	expect(posts).toBe(0);
});


test("decisions: wraps long titles and session IDs at narrow and wide widths @P0", async ({ page }) => {
	const title = "ShippingWindowExample".repeat(7);
	const id = "session-cobalt-2490".repeat(7);
	const ledger = new Ledger([call("D-long", title, { ownerSessionId: id })]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger, "/#/decisions?view=needs");
	const button = page.getByRole("button", { name: `Open ${title}` });
	await button.focus();
	await page.keyboard.press("Enter");
	const panel = page.getByRole("complementary", { name: "Decision" });
	await expect(panel.getByRole("heading", { name: title })).toBeVisible();
	// A narrow view keeps the details, and with them the id, behind one line, which stays open once opened.
	await page.setViewportSize({ width: 620, height: 900 });
	await panel.getByRole("button", { name: / session · / }).click();
	for (const width of [1440, 1024, 1000, 760, 620, 360, 320]) {
		await page.setViewportSize({ width, height: 900 });
		await expect.poll(() => panel.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
		await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
		await expect(panel.getByText(id, { exact: true }).filter({ visible: true })).toHaveCount(1);
		const queue = page.getByRole("list", { name: "Calls that need you" });
		// Read together: the queue comes and goes as the resize settles.
		await expect.poll(async () => await queue.getByText(id, { exact: true }).filter({ visible: true }).count() === (await queue.isVisible() ? 1 : 0)).toBe(true);
	}
});

test("decisions: the request's details sit beside the question when wide and behind one line when narrow @P0", async ({ page }) => {
	const ledger = new Ledger([
		call("D-link", "Should the board link stay visible?", { links: [{ label: "Comparison", url: "https://example.com/comparison" }], recommendWhy: "You can find the board later." }),
		call("D-plain", "Which delivery window?", { raisedAt: iso(hour) }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger, "/#/decisions?view=needs&call=D-link");
	const panel = page.getByRole("complementary", { name: "Decision" });
	const details = panel.getByRole("region", { name: "Request details" });
	const options = panel.getByRole("list", { name: "Options" });
	const toggle = panel.getByRole("button", { name: / session · / });
	await expect(details).toBeVisible();
	await expect(toggle).toBeHidden();
	const beside = async () => {
		const [left, right] = await Promise.all([options.boundingBox(), details.boundingBox()]);
		return right!.x >= left!.x + left!.width && right!.y < left!.y + left!.height;
	};
	await expect.poll(beside).toBe(true);
	await expect(panel.getByRole("link", { name: /Comparison/ })).toBeVisible();
	await expect(panel.getByText("You can find the board later.")).toBeHidden();

	// The question's own column comes first by keyboard.
	await panel.getByRole("heading", { level: 2 }).focus();
	await page.keyboard.press("Tab");
	await expect(panel.getByRole("button", { name: "Review Ship it, recommended" })).toBeFocused();

	await page.keyboard.press("Enter");
	const review = panel.getByRole("region", { name: "Review your answer" });
	await expect(review.getByText("You can find the board later.")).toBeVisible();
	await expect(options).toHaveCount(0);
	await expect(details).toBeVisible();
	await review.getByRole("button", { name: "Back to choices" }).click();
	await expect(panel.getByRole("button", { name: "Review Ship it, recommended" })).toBeFocused();

	await page.setViewportSize({ width: 620, height: 900 });
	await expect(details).toBeHidden();
	await expect(toggle).toHaveAttribute("aria-expanded", "false");
	await toggle.click();
	await expect(details).toBeVisible();
	await expect(panel.getByRole("link", { name: /Comparison/ })).toBeVisible();

	// A call with nothing attached keeps the same column.
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.getByRole("button", { name: "Open Which delivery window?" }).click();
	await expect(details).toBeVisible();
	await expect(panel.getByRole("region", { name: "Supporting material" })).toHaveCount(0);
	await expect.poll(beside).toBe(true);
});

test("decisions: options stack in the board's side panel and sit side by side in Needs you @P0", async ({ page }) => {
	const two = [{ label: "Ship it", consequence: "Release today.", recommended: true }, { label: "Wait", consequence: "Release next week." }];
	const ledger = new Ledger([
		call("D-two", "Choose one of two?", { options: two }),
		call("D-four", "Choose one of four?", { raisedAt: iso(hour), options: [...two, { label: "Split it", consequence: "Release half." }, { label: "Drop it", consequence: "Release nothing." }] }),
	]);
	await page.setViewportSize({ width: 1440, height: 900 });
	const columns = () => page.getByRole("complementary", { name: "Decision" }).getByRole("list", { name: "Options" }).getByRole("listitem").evaluateAll((items) => new Set(items.map((item) => Math.round(item.getBoundingClientRect().x))).size);
	await openDecisions(page, ledger, "/#/decisions?call=D-two");
	await expect.poll(columns).toBe(1);
	for (const [path, expected] of [["/#/decisions?call=D-four", 1], ["/#/decisions?view=needs&call=D-two", 2], ["/#/decisions?view=needs&call=D-four", 2]] as const) {
		await page.goto(path);
		await expect.poll(columns).toBe(expected);
	}
});

test("decisions: Details appears only while the context is cut, and stays open through a review @P0", async ({ page }) => {
	const context = "The first part of the context fits on one line.\n\nThe second part also fits on one line when there is room.";
	const ledger = new Ledger([call("D-short", "Choose a delivery window?", { context })]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger, "/#/decisions?view=needs&call=D-short");
	const panel = page.getByRole("complementary", { name: "Decision" });
	const details = panel.getByRole("button", { name: "Details", exact: true });
	await expect(panel.getByText("The second part also fits")).toBeVisible();
	await expect(details).toHaveCount(0);
	await page.setViewportSize({ width: 360, height: 900 });
	await expect(details).toHaveAttribute("aria-expanded", "false");
	await details.click();
	await panel.getByRole("button", { name: "Review Wait" }).click();
	await panel.getByRole("button", { name: "Back to choices" }).click();
	await expect(details).toHaveAttribute("aria-expanded", "true");
	await page.setViewportSize({ width: 1440, height: 900 });
	await expect(details).toHaveCount(0);
});

test("decisions: Details appears when a linked decision's title loads late and cuts the context @P0", async ({ page }) => {
	const done = { state: "done", stateLabel: "Done", outcomeAt: iso(hour) } as const;
	const ledger = new Ledger([
		call("D-late", "Choose a delivery window?", { context: "The board stays either way.\n\nAfter ao://decisions/dec_early and ao://decisions/dec_late the link goes." }),
		call("dec_early", "Pick a day", done),
		call("dec_late", "Move the weekly summary to the first working day of the month", done),
	]);
	let release!: () => void;
	ledger.held.set("dec_late", new Promise<void>((resolve) => { release = resolve; }));
	await page.setViewportSize({ width: 1440, height: 900 });
	await openDecisions(page, ledger, "/#/decisions?view=needs&call=D-late");
	const panel = page.getByRole("complementary", { name: "Decision" });
	const context = panel.getByRole("paragraph").filter({ hasText: "The board stays either way." });
	const details = panel.getByRole("button", { name: "Details", exact: true });
	// One title is already in place, so the late one adds a line without making the cut box taller.
	await expect(context).toContainText("Pick a day");
	await expect(context).toContainText("dec_late");
	await expect(details).toHaveCount(0);
	release();
	await expect(context).toContainText("Move the weekly summary");
	await expect(details).toHaveAttribute("aria-expanded", "false");
	await details.click();
	await expect(details).toHaveAttribute("aria-expanded", "true");
	expect(await context.evaluate((element) => element.parentElement!.scrollHeight - element.parentElement!.clientHeight)).toBeLessThanOrEqual(1);
});
