import { expect, type Page } from "@playwright/test";
import type { components } from "../../src/api/schema";
import { installFakeAgent } from "./fake-bridge";

// The Needs you list over a small read-only ledger, with a fixed clock and no
// motion, so what a row looks like and where it sits can be measured.

type Call = components["schemas"]["DecisionCallResponse"];

const HOST = "h_e2e";
const NOW = new Date("2026-12-20T16:42:00.000Z");
const API = "http://127.0.0.1:8080/api/v1";

/**
 * Waiting calls, the longest-waiting first, as the list shows them. Where each
 * came from is long enough to wrap once the list shares the page with a request.
 */
export function waitingCalls(titles: string[]): Call[] {
	return titles.map((title, index) => ({
		id: `Q${index + 1}`, link: `ao://decisions/Q${index + 1}`, state: "needs_you", stateLabel: "Needs you", title,
		context: "The empty state is ready. Suggestions would need a second query.",
		options: [
			{ label: "Keep the empty state", consequence: "The filter ships today.", recommended: true },
			{ label: "Show suggestions", consequence: "A second query comes first." },
		],
		links: [], projectId: "storefront", projectName: "storefront-catalogue", hostId: HOST, machineLabel: "This computer",
		ownerSessionId: index % 2 ? "A37" : "A14", ownerSessionName: "Atlas",
		raisedAt: new Date(NOW.getTime() - (400 - index) * 60_000).toISOString(), retired: false,
	}));
}

export async function openQueue(page: Page, calls: Call[], options: { theme?: "dark" | "light"; width?: number; path?: string } = {}) {
	const theme = options.theme ?? "dark";
	await page.setViewportSize({ width: options.width ?? 1440, height: 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await page.clock.setFixedTime(NOW);
	await installFakeAgent(page, { projectId: "storefront", projectName: "storefront-catalogue", workers: [] });
	await page.addInitScript((value) => {
		localStorage.setItem("ao.theme", value);
		localStorage.setItem("ao.windowTranslucency", "false");
	}, theme);
	await page.route(`${API}/decision-peers`, (route) => route.fulfill({ json: { peers: [] } }));
	await page.route(`${API}/decision-sync/status`, (route) => route.fulfill({ json: { hostId: HOST, machineLabel: "This computer", peers: [], origins: [], conflicts: [] } }));
	await page.route(`${API}/decisions**`, (route) => {
		const id = new URL(route.request().url()).pathname.split("/decisions/")[1];
		if (id === "board") return route.fulfill({ json: { calls, needsYouCount: calls.length, servingHostId: HOST, doneSince: NOW.toISOString() } });
		if (!id) return route.fulfill({ json: { calls } });
		const call = calls.find((item) => item.id === id);
		if (!call) return route.fulfill({ status: 404, json: { error: "not_found", code: "DECISION_NOT_FOUND", message: "Unknown call" } });
		return route.fulfill({ json: { call, history: [{ id: `${id}-raised`, kind: "raised", writtenAt: call.raisedAt, hostId: HOST, authorKind: "session", authorSession: call.ownerSessionId }] } });
	});
	await page.goto(options.path ?? "/#/decisions?view=needs");
	await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
}

export const queue = (page: Page) => page.getByRole("list", { name: "Calls that need you" });
export const panel = (page: Page) => page.getByRole("complementary", { name: "Decision" });
