import { expect, type Page } from "@playwright/test";
import type { components } from "../../src/api/schema";
import { installFakeAgent, type FakeAgentController } from "./fake-bridge";
import { waitingCalls } from "./decisions-queue";

// The Needs you call view over a small ledger that takes answers, for what the
// page shows once one is saved. Its clock is the test's, so the moment before
// the next question opens lasts as long as a check needs.

type Call = components["schemas"]["DecisionCallResponse"];

const HOST = "h_e2e";
const NOW = new Date("2026-12-20T16:42:00.000Z");
const API = "http://127.0.0.1:8080/api/v1";

export type AnsweringOptions = {
	theme?: "dark" | "light";
	width?: number;
	/** The requester has stopped, so its answer cannot go straight to it. */
	stopped?: boolean;
	/** When another machine that owns a call was last heard from. */
	heardAt?: string;
};

/** Opens the first of `calls` from the list. `calls` is the ledger: answers and outcomes change it in place. */
export async function openAnswering(page: Page, calls: Call[], options: AnsweringOptions = {}) {
	const theme = options.theme ?? "dark";
	await page.setViewportSize({ width: options.width ?? 1440, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await page.clock.install({ time: NOW });
	await installFakeAgent(page, {
		projectId: "storefront", projectName: "storefront-catalogue",
		workers: [{ id: "A14", title: "Atlas", isTerminated: options.stopped ?? false }],
	});
	await page.addInitScript((value) => {
		localStorage.setItem("ao.theme", value);
		localStorage.setItem("ao.windowTranslucency", "false");
	}, theme);
	const others = calls.filter((call) => call.hostId !== HOST).map((call) => ({ hostId: call.hostId, machineLabel: call.machineLabel, lastHeardAt: options.heardAt ?? NOW.toISOString() }));
	await page.route(`${API}/decision-peers`, (route) => route.fulfill({ json: { peers: [] } }));
	await page.route(`${API}/decision-sync/status`, (route) => route.fulfill({ json: { hostId: HOST, machineLabel: "Studio", peers: [], origins: others, conflicts: [] } }));
	await page.route(`${API}/decisions**`, async (route) => {
		const [id, action] = new URL(route.request().url()).pathname.split("/decisions/")[1]?.split("/") ?? [];
		const waiting = calls.filter((call) => call.state === "needs_you");
		if (id === "board") return route.fulfill({ json: { calls, needsYouCount: waiting.length, servingHostId: HOST, doneSince: "2026-12-13T16:42:00.000Z" } });
		if (!id) return route.fulfill({ json: { calls: waiting } });
		const call = calls.find((item) => item.id === id)!;
		if (route.request().method() === "GET") {
			return route.fulfill({ json: { call, history: [{ id: `${id}-raised`, kind: "raised", writtenAt: call.raisedAt, hostId: call.hostId, authorKind: "session", authorSession: call.ownerSessionId }] } });
		}
		const body = route.request().postDataJSON() as Partial<Call> & { text?: string };
		if (action === "answer") {
			Object.assign(call, {
				state: "in_progress", stateLabel: "In progress", choice: body.choice, option: body.option, note: body.note, delivery: "pending",
				chosenLabel: body.choice === "other" ? "Something else" : call.options[(body.option ?? 1) - 1]!.label,
				answeredAt: NOW.toISOString(), standingEntryId: `${id}-answer-${body.option ?? "other"}`,
			});
		} else if (action === "outcome") {
			Object.assign(call, { state: "done", stateLabel: "Done", outcome: body.text, outcomeAt: NOW.toISOString() });
		}
		return route.fulfill({ json: call });
	});
	await page.goto("/#/decisions?view=needs");
	await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
	await page.getByRole("button", { name: `Open ${calls[0]!.title}`, exact: true }).click();
	await expect(page.getByRole("complementary", { name: "Decision" }).getByRole("heading", { level: 2 })).toHaveText(calls[0]!.title);
}

/** Waiting calls the one live session asked, on the computer in use. */
export const askedBy = (titles: string[]) => waitingCalls(titles).map((call) => ({ ...call, ownerSessionId: "A14", machineLabel: "Studio" }));

/** Another surface or the daemon changed a call; the page learns from the event alone. */
export async function changeCall(page: Page, call: Call, change: Partial<Call>) {
	Object.assign(call, change);
	await page.evaluate((id) => (window as unknown as { __aoFakeAgent: FakeAgentController }).__aoFakeAgent.emitCdc("decision_updated", { callId: id }), call.id);
}
