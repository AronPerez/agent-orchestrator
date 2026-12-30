import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import { newChatDraftScope, readChatSessionDraft, writeChatComposerText } from "../lib/chat-drafts";
import { useUiStore } from "../stores/ui-store";
import type { ChatWorkspaceProps } from "./chat/ChatWorkspace";
import { NewChatPage } from "./NewChatPage";

const h = vi.hoisted(() => ({
	navigate: vi.fn(), launch: vi.fn(), loading: true, error: undefined as string | undefined,
	send: undefined as ChatWorkspaceProps["onSend"],
}));
vi.mock("@tanstack/react-router", () => ({
	useNavigate: () => h.navigate,
	useRouter: () => ({ preloadRoute: async () => undefined, history: { canGoBack: () => false } }),
}));
vi.mock("../lib/use-session-link-navigation", () => ({ useSessionLinkNavigation: () => () => true }));
vi.mock("./chat/ChatWorkspace", () => ({
	ChatWorkspace: ({ onSend }: ChatWorkspaceProps) => { h.send = onSend; return null; },
}));
vi.mock("./TaskComposer", () => ({
	useTaskLaunch: ({ managerSessionId }: { managerSessionId?: string }) => ({
		launch: h.launch, canSubmit: !h.loading && !h.error, projectLoading: h.loading, readinessPending: h.loading,
		remoteLoadError: h.error, effectiveInterface: "chat", agent: { value: "codex" }, chatModels: [],
		turnSettings: {}, launchSnapshot: () => ({ managerSessionId }), notePreparationUsed: vi.fn(),
	}),
}));

const scope = newChatDraftScope();
const brief = "Check receipts";
beforeEach(() => {
	window.localStorage.clear();
	vi.clearAllMocks();
	h.launch.mockResolvedValue("started");
	h.loading = true;
	h.error = undefined;
});

async function sendWhileLoading(managerId?: string, next?: string, error?: string) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
	const page = (manager?: string) => <QueryClientProvider client={client}><NewChatPage projectId="store" managerId={manager} /></QueryClientProvider>;
	writeChatComposerText(scope, brief);
	const { rerender } = render(page(managerId));
	let sent!: Promise<unknown>;
	act(() => { sent = Promise.resolve(h.send!(brief, undefined, "loading")).catch((reason: unknown) => reason); });
	expect(h.launch).not.toHaveBeenCalled();
	act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
	rerender(page(next));
	h.error = error;
	h.loading = false;
	rerender(page(next));
	let result: unknown;
	await act(async () => { result = await sent; });
	return result;
}

it.each([["release", undefined], [undefined, "release"]])("keeps the manager at Send (%s) when another task opens with %s", async (manager, next) => {
	await sendWhileLoading(manager, next);
	expect(h.launch).toHaveBeenCalledOnce();
	expect(h.launch.mock.calls[0]![1].replay.managerSessionId).toBe(manager);
});

it("returns a brief to its original manager when the project fails to load", async () => {
	const result = await sendWhileLoading("release", undefined, "Project lookup failed");
	expect(result).toMatchObject({ message: "Project lookup failed" });
	expect(h.launch).not.toHaveBeenCalled();
	expect(readChatSessionDraft(scope).composer.text).toBe(brief);
	expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ search: expect.objectContaining({ project: "store", manager: "release" }) }));
});
