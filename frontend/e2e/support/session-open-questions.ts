import { expect, type Page, type Route } from "@playwright/test";
import type { components } from "../../src/api/schema";
import { installFakeAgent, type FakeAgentOptions } from "./fake-bridge";
import { openInspector } from "./open-inspector";

type Call = components["schemas"]["DecisionCallResponse"];
type Ledger = { calls: Call[]; failed?: boolean; held?: Promise<void> };

const HOST = "h_e2e";
const NOW = new Date("2026-12-20T16:42:00.000Z");
const API = "http://127.0.0.1:8080/api/v1";
const PROJECT = "paperkite";
const minutesAgo = (minutes: number) => new Date(NOW.getTime() - minutes * 60_000).toISOString();

export const PAPER_SIZE = "Which paper size should the recipe export use first?";
export const WITHOUT_PHOTOS = "Ship the export without photos?";

export function question(id: string, title: string, overrides: Partial<Call> = {}): Call {
	return {
		id, link: `ao://decisions/${id}`, state: "needs_you", stateLabel: "Needs you", title,
		context: "The recipe export has no default paper size yet. Both sizes print without cutting text.",
		options: [
			{ label: "A4", consequence: "The export ships today.", recommended: true },
			{ label: "Letter", consequence: "The margins need another print check." },
		],
		links: [], projectId: PROJECT, projectName: PROJECT, hostId: HOST, machineLabel: "This computer",
		ownerSessionId: "wren", ownerSessionName: "Wren", raisedAt: minutesAgo(2), retired: false,
		...overrides,
	};
}

async function routeLedger(page: Page, ledger: Ledger) {
	await page.route(`${API}/decision-peers`, (route) => route.fulfill({ json: { peers: [] } }));
	await page.route(`${API}/decision-sync/status`, (route) => route.fulfill({ json: { hostId: HOST, machineLabel: "This computer", peers: [], origins: [], conflicts: [] } }));
	await page.route(`${API}/decisions**`, async (route) => {
		const id = new URL(route.request().url()).pathname.split("/decisions/")[1];
		if (id === "board") {
			await ledger.held;
			if (ledger.failed) return route.fulfill({ status: 500, json: { error: "internal", code: "INTERNAL", message: "The ledger could not be read" } });
			const needsYouCount = ledger.calls.filter((call) => call.state === "needs_you").length;
			return route.fulfill({ json: { calls: ledger.calls, needsYouCount, servingHostId: HOST, doneSince: minutesAgo(7 * 24 * 60) } });
		}
		if (!id) return route.fulfill({ json: { calls: ledger.calls } });
		const call = ledger.calls.find((item) => item.id === id);
		if (!call) return route.fulfill({ status: 404, json: { error: "not_found", code: "DECISION_NOT_FOUND", message: "Unknown call" } });
		return route.fulfill({ json: { call, history: [{ id: `${id}-raised`, kind: "raised", writtenAt: call.raisedAt, hostId: HOST, authorKind: "session", authorSession: call.ownerSessionId }] } });
	});
}

const message = (id: string, sequence: number, role: "user" | "assistant", text: string, minutes: number) => ({
	kind: "message", id, turnId: "turn-1", sequence, revision: 0, role, origin: role === "user" ? "human" : "agent", text, streaming: false, createdAt: minutesAgo(minutes),
});

function wrenConversation(route: Route) {
	const path = new URL(route.request().url()).pathname;
	if (path.endsWith("/conversation")) {
		return route.fulfill({
			json: {
				conversationId: "conversation-wren", sessionId: "wren", harness: "codex", mode: "chat", controller: "ready",
				latestSequence: 2, oldestSequence: 1, hasMoreBefore: false,
				turns: [{ id: "turn-1", state: "completed", requestedAt: minutesAgo(4), startedAt: minutesAgo(4), completedAt: minutesAgo(1) }],
				messages: [
					message("user-1", 1, "user", "Wren, make the export start every recipe on a new page. Moss will check it on paper.", 4),
					message("agent-1", 2, "assistant", "The preview toolbar now sits above the canvas, and Moss can check the spacing at both widths.", 1),
				],
				activities: [], settings: {},
			},
		});
	}
	if (path.endsWith("/conversation/models")) return route.fulfill({ json: { models: [], selected: {} } });
	if (path.endsWith("/conversation/skills")) return route.fulfill({ json: { skills: [] } });
	if (path.endsWith("/workspace/files")) return route.fulfill({ json: { files: [], truncated: false } });
	return route.fulfill({ status: 404, json: { error: { code: "NOT_FOUND", message: "not found" } } });
}

export async function openSession(page: Page, ledger: Ledger, options: { identity?: FakeAgentOptions["identity"]; orchestrator?: FakeAgentOptions["orchestrator"]; parentSessionId?: string; height?: number; session?: string; theme?: "dark" | "light"; width?: number } = {}) {
	const theme = options.theme ?? "light";
	const session = options.session ?? "wren";
	await page.setViewportSize({ width: options.width ?? 1280, height: options.height ?? 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await page.clock.setFixedTime(NOW);
	await installFakeAgent(page, {
		projectId: PROJECT,
		projectName: PROJECT,
		expandProject: true,
		identity: options.identity,
		orchestrator: options.orchestrator,
		workers: [
			{ id: "wren", title: "Wren", mode: "chat", branch: "feat/recipe-export", status: "idle", activity: "idle", createdAt: minutesAgo(3), parentSessionId: options.parentSessionId },
			{ id: "moss", title: "Moss", mode: "chat", branch: "feat/print-check", createdAt: minutesAgo(8), parentSessionId: options.parentSessionId },
		],
	});
	await page.addInitScript((value) => {
		localStorage.setItem("ao.theme", value);
		localStorage.setItem("ao.windowTranslucency", "false");
	}, theme);
	await routeLedger(page, ledger);
	await page.route(`${API}/projects/*/overlaps*`, (route) => route.fulfill({ json: { projectId: PROJECT, overlaps: [], truncatedSessionIds: [], unresolvedBaseSessionIds: [], unavailableSessionIds: [] } }));
	await page.route(`${API}/sessions/wren/**`, wrenConversation);
	await page.goto(`/#/projects/${PROJECT}/sessions/${session}`);
	await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
	return openInspector(page);
}
