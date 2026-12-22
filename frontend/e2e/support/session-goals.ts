import type { Page } from "@playwright/test";
import { installFakeAgent } from "./fake-bridge";

export const listGoal = "One\r\nTwo\r\nThree\r\n\r\nFour\r\nFive\r\nSix";
export const shortLinesGoal = "A\nB\nC\nD";

export async function installSessionGoals(page: Page) {
	await page.addInitScript(({ list, short }) => {
		let controller: typeof window.__aoFakeAgent;
		const existing = window.__aoFakeAgent;
		Object.defineProperty(window, "__aoFakeAgent", {
			configurable: true,
			get: () => controller,
			set: (value: typeof window.__aoFakeAgent) => {
				controller = value;
				if (!value) return;
				const snapshot = value.snapshot.bind(value);
				value.snapshot = () => {
					const workspaces = snapshot() as Array<{ sessions: Array<{ id: string; goal?: string }> }>;
					for (const workspace of workspaces) for (const session of workspace.sessions) {
						if (session.id === "goal-list") session.goal = list;
						if (session.id === "goal-short-lines") session.goal = short;
						if (session.id === "goal-word") session.goal = "x".repeat(1000);
						if (session.id === "goal-short") session.goal = "Check the notes.";
					}
					return workspaces;
				};
			},
		});
		if (existing) window.__aoFakeAgent = existing;
	}, { list: listGoal, short: shortLinesGoal });
	await installFakeAgent(page, { workers: [
		{ id: "goal-list", title: "List goal" },
		{ id: "goal-short-lines", title: "Short lines" },
		{ id: "goal-word", title: "Long word" },
		{ id: "goal-short", title: "Short goal" },
	] });
}
