import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { A2UI_CHAT_CATALOG_ID, A2uiChatContext, type A2uiChat } from "../../../lib/a2ui";
import type { WorkspaceSession } from "../../../types/workspace";

const mocks = vi.hoisted(() => ({ toSession: vi.fn(), toDecision: vi.fn(), browser: vi.fn() }));
vi.mock("../../../lib/navigate-to-session", () => ({ useNavigateToSession: () => mocks.toSession }));
vi.mock("../../../lib/use-decision-link-navigation", () => ({ useDecisionLinkNavigation: () => mocks.toDecision }));
vi.mock("../../../lib/external-link-policy", async (importOriginal) => ({ ...await importOriginal<typeof import("../../../lib/external-link-policy")>(), openLinkInSystemBrowser: mocks.browser }));
// The chat session's source-control summary, which can know a PR its `prs` list does not yet.
vi.mock("../../../hooks/useSessionScmSummary", async (importOriginal) => ({
	...await importOriginal<typeof import("../../../hooks/useSessionScmSummary")>(),
	useSessionScmSummary: () => ({ data: { prs: [{ number: 500, state: "open", url: "https://api.github.com/repos/acme/app/pulls/500", htmlUrl: "https://github.com/acme/app/pull/500", mergeability: {} }] } }),
}));
vi.mock("../../../lib/use-session-link-navigation", () => ({
	useSessionLinkSource: () => ({
		ready: true, isLoading: false, isError: false,
		workspaces: [{ id: "app", sessions: [{ id: "app-48", workspaceId: "app", prs: [{ url: "https://github.com/acme/app/pull/331", number: 331 }] }] }],
	}),
}));

import { useUiStore } from "../../../stores/ui-store";
import A2uiSurfaceRow from "./A2uiSurfaceRow";

const refs = [
	["session", "app-48"], ["session", "gone-7"], ["decision", "dec_1a2b"], ["artifact", "report.md"], ["artifact", "missing.md"],
	["file", "src/main.go"], ["file", "src/nowhere.go"], ["pullRequest", "acme/app#331"], ["pullRequest", "acme/app#999"], ["pullRequest", "acme/app#500"], ["branch", "feat/cache-lock"],
] as const;

const surface = {
	title: "Things", surfaceId: "things", catalogId: A2UI_CHAT_CATALOG_ID,
	messages: [
		{ version: "1.0", createSurface: { surfaceId: "things", catalogId: A2UI_CHAT_CATALOG_ID } },
		{ version: "1.0", updateComponents: { surfaceId: "things", components: [
			{ id: "root", component: "Column", children: refs.map((_, index) => `r${index}`) },
			...refs.map(([kind, ref], index) => ({ id: `r${index}`, component: "EntityLink", kind, ref })),
		] } },
	],
};

const openFile = vi.fn();
const openPullRequest = vi.fn(() => true);
const chat: A2uiChat = {
	session: { id: "app-1", workspaceId: "app", prs: [], artifactFiles: [{ path: "report.md" }] } as unknown as WorkspaceSession,
	filePaths: ["src/main.go"],
	openFile,
	openPullRequest,
};

beforeEach(() => {
	vi.clearAllMocks();
	useUiStore.setState({ workspaceFileOpenRequest: null });
});

describe("A2UI entity references", () => {
	it("opens what the app knows, and leaves the rest as labels", async () => {
		render(<A2uiChatContext.Provider value={chat}><A2uiSurfaceRow activityId="act-1" surface={surface} /></A2uiChatContext.Provider>);
		await screen.findByText("app-48");
		// Nothing but navigation: one button per reference the app can open.
		expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual(["app-48", "dec_1a2b", "report.md", "src/main.go", "acme/app#331", "acme/app#500"]);

		await userEvent.click(screen.getByRole("button", { name: "app-48" }));
		expect(mocks.toSession).toHaveBeenCalledWith("app", "app-48", undefined);
		await userEvent.click(screen.getByRole("button", { name: "dec_1a2b" }));
		expect(mocks.toDecision).toHaveBeenCalledWith("ao://decisions/dec_1a2b");
		await userEvent.click(screen.getByRole("button", { name: "report.md" }));
		expect(useUiStore.getState().workspaceFileOpenRequest).toMatchObject({ sessionId: "app-1", path: "report.md", source: "artifact" });
		await userEvent.click(screen.getByRole("button", { name: "src/main.go" }));
		expect(openFile).toHaveBeenCalledWith("src/main.go");
		await userEvent.click(screen.getByRole("button", { name: "acme/app#331" }));
		expect(openPullRequest).toHaveBeenCalledWith("https://github.com/acme/app/pull/331");
		expect(mocks.browser).not.toHaveBeenCalled();
		// Known only from the summary, and opened by its web address, not the API's.
		await userEvent.click(screen.getByRole("button", { name: "acme/app#500" }));
		expect(openPullRequest).toHaveBeenLastCalledWith("https://github.com/acme/app/pull/500");
	});

	it("never offers a file the list does not hold, even when another has its name", async () => {
		// Opening an unlisted path falls back to a file of the same name elsewhere,
		// so a cut-short list proves nothing about the paths it left out.
		const elsewhere = { ...chat, filePaths: ["old/main.go"] };
		render(<A2uiChatContext.Provider value={elsewhere}><A2uiSurfaceRow activityId="act-1" surface={surface} /></A2uiChatContext.Provider>);
		await screen.findByRole("button", { name: "app-48" });
		expect(screen.queryByRole("button", { name: "src/main.go" })).toBeNull();
		expect(screen.queryByRole("button", { name: "src/nowhere.go" })).toBeNull();
	});

	it("opens a known pull request in the system browser when the chat has no view for it", async () => {
		render(<A2uiChatContext.Provider value={{ ...chat, openPullRequest: undefined }}><A2uiSurfaceRow activityId="act-1" surface={surface} /></A2uiChatContext.Provider>);
		await userEvent.click(await screen.findByRole("button", { name: "acme/app#331" }));
		expect(mocks.browser).toHaveBeenCalledWith("https://github.com/acme/app/pull/331");
	});
});
