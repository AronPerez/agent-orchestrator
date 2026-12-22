import type { Page } from "@playwright/test";
import type { FakeAgentController } from "./fake-bridge";
import { openSession, PAPER_SIZE, question } from "./session-open-questions";

export const waitNote = "The printed copy needs a final check.";

export async function openWaitingSession(page: Page, target: "known" | "ended" | "unknown") {
	await page.addInitScript(({ state, note }) => {
		let controller: FakeAgentController | undefined;
		const existing = window.__aoFakeAgent;
		Object.defineProperty(window, "__aoFakeAgent", {
			configurable: true,
			get: () => controller,
			set: (value: FakeAgentController | undefined) => {
				controller = value;
				if (!value) return;
				const snapshot = value.snapshot.bind(value);
				value.snapshot = () => {
					const workspaces = snapshot() as Array<{ sessions: Array<{ id: string; isTerminated?: boolean; waitingOn?: { sessionId: string; reportId: string; note: string; since: string } }> }>;
					for (const workspace of workspaces) for (const session of workspace.sessions) {
						if (session.id === "wren") session.waitingOn = { sessionId: state === "unknown" ? "missing-worker" : "moss", reportId: "report-1", note, since: "2026-12-20T16:40:00.000Z" };
						if (session.id === "moss" && state === "ended") session.isTerminated = true;
					}
					return workspaces;
				};
			},
		});
		if (existing) window.__aoFakeAgent = existing;
	}, { state: target, note: waitNote });
	return openSession(page, { calls: [question("dec_paper", PAPER_SIZE)] });
}
