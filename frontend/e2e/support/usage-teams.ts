import { expect, type Page } from "@playwright/test";
import type { components } from "../../src/api/schema";
import type { WorkspaceSession, WorkspaceSummary } from "../../src/renderer/types/workspace";
import { installFakeAgent } from "./fake-bridge";

type Report = components["schemas"]["UsageReportResponse"];

/** One made-up session; `reported` is its usage by day, so every total adds up from the same numbers. */
export type UsageSession = {
	id: string;
	title: string;
	project: string;
	orchestrator?: boolean;
	parent?: string;
	createdAt?: string;
	replyAt?: string;
	reported?: Record<string, { cents: number; tokens: number }>;
};

const API = "http://127.0.0.1:8080/api/v1";
const DAY = 86_400_000;
export const NOW = new Date("2026-12-20T18:00:00.000Z");
const TODAY = Date.parse("2026-12-20T00:00:00.000Z");

function reportOf(sessions: UsageSession[], days: number, offset: number, projectId: string | null): Report {
	const until = TODAY + DAY - days * offset * DAY;
	const since = until - days * DAY;
	const periods = Array.from({ length: days }, (_, index) => new Date(since + index * DAY).toISOString().slice(0, 10));
	const rows: Report["rows"] = [];
	const used: Report["sessions"] = [];
	for (const session of sessions) {
		if (projectId && session.project !== projectId) continue;
		const inWindow = Object.entries(session.reported ?? {}).filter(([day]) => periods.includes(day));
		if (inWindow.length === 0) continue;
		for (const [period, { cents, tokens }] of inWindow) {
			const inputTokens = Math.round(tokens * 0.8);
			const inputCostNanos = Math.floor(cents / 2) * 1e7;
			rows.push({
				period, harness: "codex", model: "gpt-6.1-sol", speed: "standard", events: 1, pricedEvents: 1,
				inputTokens, cacheReadTokens: 0, cacheWriteTokens: 0, outputTokens: tokens - inputTokens,
				inputCostNanos, cacheReadCostNanos: 0, cacheWriteCostNanos: 0, outputCostNanos: cents * 1e7 - inputCostNanos,
				costNanos: cents * 1e7, premiumNanos: 0, cacheSavingsNanos: 0,
			});
		}
		used.push({
			sessionId: session.id, projectId: session.project, harness: "codex", title: session.title, events: inWindow.length, pricedEvents: inWindow.length,
			costNanos: inWindow.reduce((sum, [, usage]) => sum + usage.cents, 0) * 1e7, tokens: inWindow.reduce((sum, [, usage]) => sum + usage.tokens, 0),
			lastUsedAt: `${inWindow[inWindow.length - 1]![0]}T12:00:00.000Z`,
		});
	}
	return {
		days, resolution: "day", timeZone: "UTC", since: new Date(since).toISOString(), until: new Date(until).toISOString(), periods, rows,
		sessions: used.sort((a, b) => b.costNanos - a.costNanos || a.sessionId.localeCompare(b.sessionId)),
	};
}

function workspacesOf(sessions: UsageSession[], projects: Record<string, string>): WorkspaceSummary[] {
	return Object.entries(projects).map(([id, name]) => ({
		id, name, path: `/repos/${name}`, type: "main", orchestratorAgent: "codex",
		sessions: sessions.filter((session) => session.project === id).map((session): WorkspaceSession => ({
			id: session.id, title: session.title, workspaceId: id, workspaceName: name, provider: "codex",
			kind: session.orchestrator ? "orchestrator" : "worker", mode: "tui", terminalHandleId: `${session.id}/terminal_0`,
			branch: session.orchestrator ? "main" : `session/${session.id}`, status: "idle", kanbanColumn: "building",
			parentSessionId: session.parent, createdAt: session.createdAt ?? "2026-12-15T09:00:00.000Z",
			updatedAt: session.replyAt ?? "2026-12-20T12:00:00.000Z", replyAt: session.replyAt ?? "2026-12-20T12:00:00.000Z", prs: [],
		})),
	}));
}

/** Opens Usage > Spend, grouped by session, over a made-up report with a fixed clock and no motion. */
export async function openUsageBySession(
	page: Page,
	sessions: UsageSession[],
	projects: Record<string, string>,
	options: { theme?: "dark" | "light"; width?: number; height?: number } = {},
) {
	const theme = options.theme ?? "dark";
	await page.setViewportSize({ width: options.width ?? 1280, height: options.height ?? 900 });
	await page.emulateMedia({ reducedMotion: "reduce", colorScheme: theme });
	await page.clock.setFixedTime(NOW);
	await installFakeAgent(page);
	await page.addInitScript(({ theme, workspaces }) => {
		localStorage.setItem("ao.theme", theme);
		localStorage.setItem("ao.windowTranslucency", "false");
		window.__aoFakeAgent!.snapshot = () => structuredClone(workspaces);
	}, { theme, workspaces: workspacesOf(sessions, projects) });
	await page.route(`${API}/usage/prices`, (route) => route.fulfill({ json: { overrides: [], models: [] } }));
	await page.route(`${API}/usage/report?**`, (route) => {
		const query = new URL(route.request().url()).searchParams;
		return route.fulfill({ json: reportOf(sessions, Number(query.get("days") ?? 7), Number(query.get("offset") ?? 0), query.get("projectId")) });
	});
	await page.goto("/#/usage?view=spend");
	await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
	await page.getByRole("button", { name: /Group by/ }).click();
	await page.getByRole("menuitem", { name: "Session", exact: true }).click();
	await expect(page.getByRole("columnheader", { name: "Session" })).toBeVisible();
}

export const breakdown = (page: Page) => page.getByRole("region", { name: "Breakdown" });
export const rows = (page: Page) => breakdown(page).getByRole("table").locator("tbody tr");
