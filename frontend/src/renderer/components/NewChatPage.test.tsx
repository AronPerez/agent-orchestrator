import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";
import type { ReactElement } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { originalAttachmentName } from "../lib/chat-attachment-names";
import { beginChatComposerMutation, cancelChatComposerMutation, clearAcceptedChatComposer, clearRejectedChatComposerDelivery, markChatComposerDeliveryAccepted, newChatDraftScope, prepareChatComposerDelivery, readChatSessionDraft, writeChatComposerText } from "../lib/chat-drafts";
import type { FileAttachmentPayload } from "../hooks/useFileAttachments";
import type { ChatComposerHandle } from "./chat/ChatComposer";
import type { DelegateTaskBody, TaskLaunchOptions } from "./TaskComposer";
import type { LaunchOutcome } from "../lib/launch-outcome";
import { takeComposerHandoff, watchComposerHandoff } from "../lib/chat-context-bus";
import { REPORT_PROBLEM_PROMPT } from "../lib/report-problem";
import type { ApprovalMode, ChatModel } from "../types/conversation";
import { rememberChatSettingsTemplate } from "../lib/chat-settings-template";
import type { AgentSwitchProps, PickerSource } from "./chat/AgentSwitchPicker";
import type { ChatWorkspaceProps } from "./chat/ChatWorkspace";
import { NewChatPage } from "./NewChatPage";
import { sessionFoldersQueryKey } from "../hooks/useSessionFolders";
import { NEW_TASK_GOAL_KEY, useNewTaskGoalStore } from "../stores/new-task-goal-store";
import { useUiStore } from "../stores/ui-store";
import type { SwarmBox } from "./swarm/SwarmBoxContext";
import { useSwarmStore } from "./swarm/swarm-request";
import { TooltipProvider } from "./ui/tooltip";
import { publishSavedRemoteHosts } from "../lib/saved-remote-hosts";
import { rememberStandaloneAgent } from "../lib/cloud-standalone-agents";
import * as launchRequests from "../lib/new-task-launch-requests";
import { CLOUD_STANDALONE_WORKSPACE_ID, STANDALONE_WORKSPACE_ID } from "../types/workspace";

const h = vi.hoisted(() => ({
	navigate: vi.fn(),
	launch: vi.fn(),
	launchFallback: vi.fn(),
	chooseTurnSettings: vi.fn(),
	switchAgent: vi.fn(),
	noteBriefTyped: vi.fn(),
	briefTyped: false,
	fallbackAction: undefined as string | undefined,
	isCloudProject: false,
	error: undefined as string | undefined,
	status: undefined as string | undefined,
	errorAction: undefined as { label: string; onClick: () => void; input?: { label: string; value: string; onChange: (value: string) => void } } | undefined,
	remoteLoadError: undefined as string | undefined,
	remoteLoadErrorAction: undefined as { label: string; onClick: () => void } | undefined,
	canSubmit: true,
	readinessPending: false,
	projectLoading: false,
	agentPicked: false,
	replay: { agent: "codex", model: "gpt-6", effort: "high", approvalMode: undefined as string | undefined, mode: undefined as string | undefined },
	workspace: undefined as ChatWorkspaceProps | undefined,
	swarm: undefined as SwarmBox | undefined,
	harness: "codex",
	chatModels: [{ id: "gpt-6", displayName: "GPT-6", default: true }] as ChatModel[],
	model: "gpt-6",
	approvalMode: "auto" as ApprovalMode,
	approvalModes: undefined as ApprovalMode[] | undefined,
	modelWarning: undefined as string | undefined,
	modelWarningRetries: true,
	offering: { ready: false, loaded: false, org: undefined as { id: string } | undefined, features: [] as string[], maxAttachmentBytes: undefined as number | undefined },
	workspaces: [] as Array<Record<string, unknown>>,
	remoteWorkspaces: [] as Array<Record<string, unknown>>,
	remoteHostWorkspaceQuery: vi.fn(),
	preparedSessionId: "",
	swarmRoutes: false,
	showTray: false,
	managerTitle: undefined as ((id: string) => string) | undefined,
	// An older service, which cannot say what became of a send.
	outcome: { kind: "unknown" } as LaunchOutcome,
	autoCompact: undefined as { value?: "200k" | "1m" | "off"; beforeStart?: boolean; onChange: (value?: "200k" | "1m" | "off") => void } | undefined,
}));

vi.mock("@tanstack/react-router", () => ({
	useNavigate: () => h.navigate,
	useRouter: () => ({ preloadRoute: async () => undefined, history: { canGoBack: () => false, back: vi.fn() } }),
}));
// In-app link navigation is tested on its own (app-links, chat-app-links e2e).
vi.mock("../lib/use-session-link-navigation", () => ({ useSessionLinkNavigation: () => () => true }));
// What the settings bar's agent and model picker is given; the picker is tested on its own.
const modelPicker = vi.hoisted(() => ({ current: undefined as PickerSource | undefined, agentSwitch: undefined as AgentSwitchProps | undefined, autoCompact: undefined as { kind?: string; value?: string; title?: string; onChange: (value?: "200k" | "1m" | "off") => void } | undefined }));
vi.mock("./chat/AgentSwitchPicker", async (original) => ({
	...await original<typeof import("./chat/AgentSwitchPicker")>(),
	AgentModelPicker: ({ current, agentSwitch, autoCompact }: { current: PickerSource; agentSwitch?: AgentSwitchProps; autoCompact?: typeof modelPicker.autoCompact }) => {
		modelPicker.current = current;
		modelPicker.agentSwitch = agentSwitch;
		modelPicker.autoCompact = autoCompact;
		return null;
	},
}));
vi.mock("../lib/launch-outcome", () => ({ askLaunchOutcome: async () => h.outcome }));
vi.mock("./settings/MobileDevicesSection", () => ({ mobileDevicesQueryKey: ["mobile-devices"], fetchDevices: async () => [] }));
vi.mock("./chat/ChatWorkspace", async () => {
	const { useContext } = await import("react");
	const { SwarmBoxContext } = await import("./swarm/SwarmBoxContext");
	const { LaunchCheckContext } = await import("./chat/LaunchCheckContext");
	const { OptionMenu, OptionMenuContent, OptionMenuTrigger } = await import("./ui/option-menu");
	return {
		ChatWorkspace: (props: ChatWorkspaceProps) => {
			h.workspace = props;
			const swarm = useContext(SwarmBoxContext);
			h.swarm = swarm;
			return (
				<>
					{props.composerFields}{props.draftNotice}{h.showTray ? props.composerTray : null}
					{swarm?.menuItem ? (
						<OptionMenu>
							<OptionMenuTrigger aria-label="Add">+</OptionMenuTrigger>
							<OptionMenuContent>{swarm.menuItem}</OptionMenuContent>
						</OptionMenu>
					) : null}
					{swarm?.on ? swarm.rows : null}
					{swarm?.strip}
					{useContext(LaunchCheckContext)?.strip}
				</>
			);
		},
	};
});
vi.mock("./TaskComposer", () => ({
	isTaskPreparationAlive: () => true,
	useTaskLaunch: ({ managerSessionId, managerTitle }: { managerSessionId?: string; managerTitle?: (id: string) => string }) => (h.managerTitle = managerTitle, {
		launch: h.launch,
		launchFallback: h.launchFallback,
		fallbackAction: h.fallbackAction,
		fallbackLabel: "Create as Terminal UI",
		error: h.error,
		status: h.status,
		errorAction: h.errorAction,
		remoteLoadError: h.remoteLoadError,
		remoteLoadErrorAction: h.remoteLoadErrorAction,
		submitMode: undefined,
		isCloudProject: h.isCloudProject,
		canSubmit: h.canSubmit,
		readinessPending: h.readinessPending,
		projectLoading: h.projectLoading,
		agentPicked: h.agentPicked,
		catalogProjectId: "proj-1",
		launchSnapshot: (terminal = false) => ({ ...h.replay, ...(managerSessionId ? { managerSessionId } : {}), ...(terminal ? { branch: null, mode: "tui" } : {}) }),
		effectiveInterface: "chat",
		refreshModels: async () => undefined,
		notePreparationUsed: () => undefined,
		preparedSessionId: h.preparedSessionId,
		modelWarning: h.modelWarning,
		modelWarningRetries: h.modelWarningRetries,
		chatModels: h.chatModels,
		turnSettings: { model: h.model, reasoningEffort: "high", approvalMode: h.approvalMode },
		approvalModes: h.approvalModes,
		chooseTurnSettings: h.chooseTurnSettings,
		switchAgent: h.switchAgent,
		noteBriefTyped: h.noteBriefTyped,
		briefTyped: h.briefTyped,
		autoCompact: h.autoCompact,
		agent: { value: h.harness },
		model: {},
		effort: {},
		showEffort: false,
		renderAgentControl: () => null,
		renderModelControl: () => null,
		renderEffortControl: () => null,
	}),
}));
vi.mock("../hooks/useCloudOffering", () => ({ useCloudOffering: () => h.offering }));
// Which routes the service has is tested with the swarm itself.
vi.mock("./swarm/useSwarmAvailability", () => ({
	useSwarmAvailability: ({ enabled }: { enabled: boolean }) =>
		({ availability: h.swarmRoutes && enabled ? "ready" : "never", terminal: false, confirm: async () => undefined }),
}));
vi.mock("../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ data: h.workspaces, cloudSources: { own: "ready", shared: "ready" } }),
	useCloudProjectsQuery: () => ({ data: [], isPending: false }),
	useRemoteWorkspaces: () => ({ data: h.remoteWorkspaces, pendingHostIds: [], failedHostIds: [], loadedSessionHostIds: h.remoteWorkspaces.flatMap((workspace: { hostId?: string }) => workspace.hostId ?? []) }),
	useRemoteHostWorkspacesQuery: (_hostId: string, options: { enabled?: boolean }) => {
		h.remoteHostWorkspaceQuery(options);
		return { data: h.remoteWorkspaces };
	},
	workspaceQueryKeyForHost: () => ["workspaces"],
}));

const draftScope = { sessionId: "new-chat:local", incarnation: "new-chat:local" };
let resetTerminalComposer: (() => void) | undefined;

function installTerminalComposer(files: () => FileAttachmentPayload[] = () => []) {
	const ref = h.workspace!.composerRef!;
	const previous = ref.current;
	let activeMutation: ReturnType<typeof beginChatComposerMutation>;
	const settled = vi.fn();
	const submit = vi.fn(async () => {
		const mutation = beginChatComposerMutation(draftScope);
		expect(mutation).toBeDefined();
		if (!mutation) return;
		activeMutation = mutation;
		try {
			const composer = readChatSessionDraft(draftScope).composer;
			const prepared = prepareChatComposerDelivery(draftScope, {
				kind: "send", optimistic: true, clientMessageId: composer.delivery?.clientMessageId ?? crypto.randomUUID(),
				requestText: composer.delivery?.requestText ?? composer.text.trim(), composerText: composer.text, attachments: [],
			});
			expect(prepared.ok).toBe(true);
			if (!prepared.ok) return;
			const delivery = prepared.mutation;
			try {
				await h.workspace!.onSend!(delivery.requestText, files(), delivery.clientMessageId);
			} catch (error) {
				if (!prepared.recovered && (error as { code?: string } | null)?.code === "TASK_CREATE_FAILED") clearRejectedChatComposerDelivery(draftScope, delivery.clientMessageId, delivery.revision);
				return;
			}
			const accepted = markChatComposerDeliveryAccepted(draftScope, delivery.clientMessageId, delivery.revision);
			expect(accepted.ok).toBe(true);
			if (!accepted.ok) return;
			const cleared = clearAcceptedChatComposer(draftScope, delivery.revision);
			expect(cleared.ok && cleared.cleared).toBe(true);
			settled();
		} finally {
			cancelChatComposerMutation(draftScope, mutation);
			activeMutation = undefined;
		}
	});
	const handle: ChatComposerHandle = {
		submit, focus: vi.fn(), isEmpty: () => !readChatSessionDraft(draftScope).composer.text,
		setDraft: (text) => { writeChatComposerText(draftScope, text); }, takeDraft: () => undefined,
	};
	ref.current = handle;
	resetTerminalComposer = () => {
		if (activeMutation) cancelChatComposerMutation(draftScope, activeMutation);
		if (ref.current === handle) ref.current = previous;
	};
	return { submit, settled };
}

afterEach(() => {
	resetTerminalComposer?.();
	resetTerminalComposer = undefined;
});

function renderPage(hostId?: string) {
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	let mount = 0;
	const page = (projectId: string) => <QueryClientProvider client={queryClient}><NewChatPage key={mount} projectId={projectId} hostId={hostId} /></QueryClientProvider>;
	const { rerender, unmount } = render(page("proj-1"), { wrapper: TooltipProvider });
	return Object.assign(queryClient, {
		unmount,
		showProject: (projectId: string) => rerender(page(projectId)),
		refresh: () => rerender(page("proj-1")),
		remount: () => { mount += 1; rerender(page("proj-1")); },
	});
}

beforeEach(() => {
	h.readinessPending = false;
	h.projectLoading = false;
	h.agentPicked = false;
	window.localStorage.removeItem("ao.newTask.pendingLaunch.v1");
	h.navigate.mockReset();
	h.launch.mockReset();
	h.launchFallback.mockReset();
	h.chooseTurnSettings.mockReset();
	h.switchAgent.mockReset();
	h.noteBriefTyped.mockReset();
	h.briefTyped = false;
	h.fallbackAction = undefined;
	h.isCloudProject = false;
	h.error = undefined;
	h.status = undefined;
	h.errorAction = undefined;
	h.remoteLoadError = undefined;
	h.remoteLoadErrorAction = undefined;
	h.canSubmit = true;
	h.replay = { agent: "codex", model: "gpt-6", effort: "high", approvalMode: undefined, mode: undefined };
	h.workspace = undefined;
	h.harness = "codex";
	h.chatModels = [{ id: "gpt-6", displayName: "GPT-6", default: true }];
	h.model = "gpt-6";
	modelPicker.current = undefined;
	modelPicker.autoCompact = undefined;
	h.autoCompact = undefined;
	h.approvalMode = "auto";
	h.approvalModes = undefined;
	h.modelWarning = undefined;
	h.modelWarningRetries = true;
	h.offering = { ready: false, loaded: false, org: undefined, features: [], maxAttachmentBytes: undefined };
	h.workspaces = [{ id: "proj-1", name: "Project", kind: "project", sessions: [] }];
	h.remoteWorkspaces = [];
	h.remoteHostWorkspaceQuery.mockReset();
	h.preparedSessionId = "";
	h.swarmRoutes = false;
	h.showTray = false;
	h.outcome = { kind: "unknown" };
	useSwarmStore.setState({ requests: {}, busy: {}, looked: {}, sent: {}, discarded: {}, on: {}, workers: {} });
	useNewTaskGoalStore.setState({ drafts: {} });
	window.localStorage.clear();
});

describe("NewChatPage", () => {
	it("waits for a project to load before sending the brief, goal and time limit once", async () => {
		h.canSubmit = false;
		h.readinessPending = true;
		h.projectLoading = true;
		h.launch.mockResolvedValue("sess-1");
		useNewTaskGoalStore.getState().setDraft("local", { goal: "Finish the report", timeboxSeconds: 7200 });
		const page = renderPage();
		expect(h.workspace!.canSendDraft!()).toBe(true);
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-loading")); void sent.catch(() => undefined); });
		expect(h.launch).not.toHaveBeenCalled();
		expect(useNewTaskGoalStore.getState().drafts.local).toEqual({ goal: "Finish the report", timeboxSeconds: 7200 });
		expect(h.workspace!.localEchos).toEqual([expect.objectContaining({ text: "Review the report" })]);
		expect(screen.getByRole("textbox", { name: "Goal" })).toHaveValue("Finish the report");
		expect(screen.getByRole("textbox", { name: "Goal" })).toBeDisabled();
		expect(screen.getByRole("combobox", { name: "Time limit" })).toHaveTextContent("2 hours");
		expect(screen.getByRole("combobox", { name: "Time limit" })).toBeDisabled();
		expect(h.workspace!.canSendDraft!()).toBe(false);
		h.canSubmit = true;
		h.readinessPending = false;
		h.projectLoading = false;
		act(() => page.refresh());
		await act(async () => { await sent; });
		expect(h.launch).toHaveBeenCalledOnce();
		expect(h.launch).toHaveBeenCalledWith("Review the report", expect.objectContaining({
			clientRequestId: "cid-loading",
			replay: expect.objectContaining({ goal: "Finish the report", timeboxSeconds: 7200 }),
		}));
	});

	it("calls the agent unknown only while the project loads and none was picked", () => {
		h.projectLoading = true;
		const page = renderPage();
		expect(h.workspace!.openingAgentUnknown).toBe(true);
		h.agentPicked = true;
		act(() => page.refresh());
		expect(h.workspace!.openingAgentUnknown).toBe(false);
		h.agentPicked = false;
		h.projectLoading = false;
		act(() => page.refresh());
		expect(h.workspace!.openingAgentUnknown).toBe(false);
	});

	it("does not admit a second send while the project is loading", async () => {
		h.canSubmit = false;
		h.readinessPending = true;
		h.projectLoading = true;
		h.launch.mockResolvedValue("sess-1");
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-once")); void sent.catch(() => undefined); });
		const secondAllowed = h.workspace!.canSendDraft!();
		if (secondAllowed) void Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-again")).catch(() => undefined);
		expect(secondAllowed).toBe(false);
		h.canSubmit = true;
		h.projectLoading = false;
		act(() => page.refresh());
		await act(async () => { await sent; });
		expect(h.launch).toHaveBeenCalledOnce();
	});

	it("returns a project load failure to the waiting send", async () => {
		h.canSubmit = false;
		h.readinessPending = true;
		h.projectLoading = true;
		writeChatComposerText(draftScope, "Review the report");
		useNewTaskGoalStore.getState().setDraft("local", { goal: "Finish the report", timeboxSeconds: 7200 });
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-error")).catch((error: unknown) => error); });
		h.remoteLoadError = "Project lookup failed";
		h.readinessPending = false;
		h.projectLoading = false;
		act(() => page.refresh());
		let result: unknown;
		await act(async () => { result = await sent; });
		expect(result).toMatchObject({ message: "Project lookup failed" });
		expect(h.launch).not.toHaveBeenCalled();
		expect(readChatSessionDraft(draftScope).composer.text).toBe("Review the report");
		expect(screen.getByRole("textbox", { name: "Goal" })).toHaveValue("Finish the report");
		expect(screen.getByRole("textbox", { name: "Goal" })).toBeEnabled();
		expect(screen.getByRole("combobox", { name: "Time limit" })).toHaveTextContent("2 hours");
		expect(screen.getByRole("combobox", { name: "Time limit" })).toBeEnabled();
	});

	it("returns the existing timeout when the project does not load in ten seconds", async () => {
		vi.useFakeTimers();
		try {
			h.canSubmit = false;
			h.readinessPending = true;
			h.projectLoading = true;
			writeChatComposerText(draftScope, "Review the report");
			useNewTaskGoalStore.getState().setDraft("local", { goal: "Finish the report", timeboxSeconds: 7200 });
			renderPage();
			let settled = false;
			let result: unknown;
			act(() => {
				void Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-timeout"))
					.catch((error: unknown) => { result = error; }).finally(() => { settled = true; });
			});
			await act(async () => { await vi.advanceTimersByTimeAsync(9_900); });
			expect(settled).toBe(false);
			await act(async () => { await vi.advanceTimersByTimeAsync(100); });
			expect(settled).toBe(true);
			expect(result).toMatchObject({ message: "Unable to start task" });
			expect(h.launch).not.toHaveBeenCalled();
			expect(readChatSessionDraft(draftScope).composer.text).toBe("Review the report");
			expect(screen.getByRole("textbox", { name: "Goal" })).toHaveValue("Finish the report");
			expect(screen.getByRole("textbox", { name: "Goal" })).toBeEnabled();
			expect(screen.getByRole("combobox", { name: "Time limit" })).toHaveTextContent("2 hours");
			expect(screen.getByRole("combobox", { name: "Time limit" })).toBeEnabled();
		} finally {
			vi.useRealTimers();
		}
	});

	it.each(["failure", "timeout"])("restores an optimistically sent brief after a project load %s", async (reason) => {
		vi.useFakeTimers();
		try {
			h.canSubmit = false;
			h.readinessPending = true;
			h.projectLoading = true;
			writeChatComposerText(draftScope, "Review the report");
			useNewTaskGoalStore.getState().setDraft("local", { goal: "Finish the report", timeboxSeconds: 7200 });
			const page = renderPage();
			const composer = installTerminalComposer();
			let sent!: Promise<void>;
			act(() => { sent = composer.submit(); });
			expect(readChatSessionDraft(draftScope).composer.text).toBe("");
			if (reason === "failure") {
				h.remoteLoadError = "Project lookup failed";
				h.projectLoading = false;
				act(() => page.refresh());
			}
			await act(async () => { await vi.advanceTimersByTimeAsync(reason === "failure" ? 100 : 10_000); await sent; });
			expect(readChatSessionDraft(draftScope).composer.text).toBe("Review the report");
			expect(useNewTaskGoalStore.getState().drafts.local).toEqual({ goal: "Finish the report", timeboxSeconds: 7200 });
			expect(h.launch).not.toHaveBeenCalled();
		} finally {
			vi.useRealTimers();
		}
	});

	it.each(["leave", "change project"])("starts nothing if the user chooses to %s while the project loads", async (change) => {
		h.canSubmit = false;
		h.readinessPending = true;
		h.projectLoading = true;
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace!.onSend!("Review the report", undefined, "cid-left")).catch((error: unknown) => error); });
		h.canSubmit = true;
		h.projectLoading = false;
		act(() => { if (change === "leave") page.unmount(); else page.showProject("proj-2"); });
		await act(async () => { await sent; });
		expect(h.launch).not.toHaveBeenCalled();
	});

	it("loads remote workspace metadata on a direct host visit", () => {
		h.remoteWorkspaces = [{ id: "proj-1", name: "Project", kind: "project", path: "C:\\work\\repo", sessions: [] }];
		renderPage("studio");
		expect(h.remoteHostWorkspaceQuery).toHaveBeenCalledWith({ enabled: true, subscribed: true });
		expect(h.workspace?.filePathsCaseInsensitive).toBe(true);
	});

	it("uses a commands hint for Cloud tasks and leaves the local skills hint unchanged", () => {
		h.isCloudProject = true;
		const page = renderPage();
		expect(h.workspace?.skills).toEqual([]);
		expect(h.workspace?.emptyComposerPlaceholder).toBe("Ask anything, / for commands, @ for context");

		h.isCloudProject = false;
		page.refresh();
		expect(h.workspace?.emptyComposerPlaceholder).toBeUndefined();
	});

	it("moves off a Cloud standalone agent's project once it knows it: a shared one to the Scratchpad, the person's own to a new agent", () => {
		h.workspaces = [
			{ id: "proj-1", name: "Project", kind: "project", sessions: [] },
			{ id: "agent-shared", name: "Their agent", kind: "cloud", standaloneAgent: true, shared: { source: "link" }, sessions: [] },
			{ id: "agent-1", name: "My agent", kind: "cloud", standaloneAgent: true, sessions: [] },
		];
		const page = renderPage();
		expect(h.navigate).not.toHaveBeenCalled();
		page.showProject("agent-shared");
		expect(h.navigate).toHaveBeenLastCalledWith({ to: "/new", search: { project: undefined, host: undefined }, replace: true });
		page.showProject("agent-1");
		expect(h.navigate).toHaveBeenLastCalledWith({ to: "/new", search: { project: CLOUD_STANDALONE_WORKSPACE_ID, host: undefined }, replace: true });
	});

	it("offers Retry beside a model notice only when reading the list again can clear it", () => {
		h.modelWarning = "Couldn't load Orchestrator Cloud's models for Codex.";
		renderPage();
		expect(screen.getByText("Couldn't load Orchestrator Cloud's models for Codex.")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
		cleanup();
		h.modelWarning = "This project's model, gpt-x, isn't available to your Codex account on Orchestrator Cloud, so its tasks use the default. Change it in Project settings.";
		h.modelWarningRetries = false;
		renderPage();
		expect(screen.getByText(/isn't available to your Codex account on Orchestrator Cloud/)).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
	});
	it("passes the prepared session id as assetSessionId instead of the synthetic draft id", () => {
		const page = renderPage();
		expect(h.workspace?.assetSessionId).toBe("");
		h.preparedSessionId = "proj-1-42";
		page.refresh();
		expect(h.workspace?.assetSessionId).toBe("proj-1-42");
	});

	it("counts an edit of the brief as typing, not a restored draft", () => {
		writeChatComposerText(draftScope, "Fix the build");
		const page = renderPage();
		act(() => h.workspace?.onComposerInput?.("Fix the build", 13));
		expect(h.noteBriefTyped).not.toHaveBeenCalled();
		act(() => {
			writeChatComposerText(draftScope, "Fix the lint");
			useUiStore.setState((state) => ({ newChatDraftRevision: state.newChatDraftRevision + 1 }));
		});
		act(() => h.workspace?.onComposerInput?.("Fix the lint", 12));
		expect(h.noteBriefTyped).not.toHaveBeenCalled();
		act(() => h.workspace?.onComposerInput?.("Fix the builds", 14));
		expect(h.noteBriefTyped).toHaveBeenCalledTimes(1);
		h.briefTyped = true;
		page.refresh();
		expect(h.workspace?.onComposerInput).toBeUndefined();
	});

	it("shows a confirmed branch choice as status before the next send", () => {
		h.status = "Branch fix/login selected for your next task.";
		renderPage();
		expect(screen.getByRole("status").textContent).toContain("fix/login");
		expect(screen.queryByRole("alert")).toBeNull();
	});
	it("creates the session on first send and hands its brief to the session chat", async () => {
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		const queryClient = renderPage();
		expect(h.workspace?.draftSettings).toBeTruthy();

		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		// While the session is created the brief is already the user's turn; only the
		// project picker leaves, and the agent, model, and effort hold still.
		expect(h.workspace?.localEchos).toEqual([expect.objectContaining({ clientMessageId: "cid-1", text: "Fix the build" })]);
		expect(h.workspace?.draftSettings).toEqual(expect.objectContaining({ props: expect.objectContaining({
			harness: "codex",
			settings: { model: "gpt-6", reasoningEffort: "high", approvalMode: "auto" },
		}) }));
		expect(h.workspace?.openingStartedAt).toEqual(expect.any(String));
		await waitFor(() => expect(h.launch).toHaveBeenCalledWith("Fix the build", {
			clientRequestId: "cid-1",
			replay: { agent: "codex", model: "gpt-6", effort: "high", approvalMode: undefined, mode: undefined },
			beforeRequest: expect.any(Function),
		}));

		await act(async () => {
			resolve("sess-1");
			await sent;
		});
		expect(queryClient.getQueryData(["session-launch-settings", "sess-1"])).toEqual(expect.objectContaining({
			harness: "codex",
			settings: { model: "gpt-6", reasoningEffort: "high", approvalMode: "auto" },
		}));
		expect(queryClient.getQueryData(["session-opening-started", "sess-1"])).toEqual(expect.any(String));
		expect(queryClient.getQueryData(["conversation-local-echos"])).toEqual({
			"sess-1": [expect.objectContaining({ clientMessageId: "cid-1", text: "Fix the build", opening: true })],
		});
		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "sess-1" },
			replace: true,
		}));
	});

	it("hands a follow-up typed while the session is created to the session's composer", async () => {
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		renderPage();
		// The box takes typing while the session is created, as its placeholder says.
		expect(h.workspace?.followUpWhileOpening).toBe(true);
		const takeDraft = vi.fn(() => ({ text: "Also add tests", send: true }));
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft };

		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await act(async () => {
			resolve("sess-1");
			await sent;
		});

		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ params: { projectId: "proj-1", sessionId: "sess-1" } })));
		expect(takeDraft).toHaveBeenCalledOnce();
		expect(takeComposerHandoff("sess-1")).toEqual({ text: "Also add tests", send: true });
	});

	it("keeps a follow-up typed while a refused brief started, below the brief it returns", async () => {
		h.launch.mockRejectedValue(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
		renderPage();
		const setDraft = vi.fn();
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft, takeDraft: () => ({ text: "Also add tests", send: true }) };

		await act(async () => {
			// The composer puts the refused brief back as the send rejects.
			await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => {
				writeChatComposerText(draftScope, "Fix the build");
			});
		});

		await waitFor(() => expect(setDraft).toHaveBeenCalledWith("Fix the build\n\nAlso add tests"));
		expect(h.navigate).not.toHaveBeenCalled();
		expect(takeComposerHandoff("sess-1")).toBeUndefined();
	});

	it("keeps a Cloud task's box shut while it starts: its session takes no follow-up from here", () => {
		h.isCloudProject = true;
		renderPage();
		expect(h.workspace?.followUpWhileOpening).toBe(false);
	});

	it("starts a cloud project's task on the page, with its approval mode and without attachments", async () => {
		h.isCloudProject = true;
		h.launch.mockResolvedValue("cloud-sess-1");
		const queryClient = renderPage();
		const queryClientEchos = () => queryClient.getQueryData(["conversation-local-echos"]);
		// No hand-over to the old dialog: the page stays and offers the same composer.
		expect(h.navigate).not.toHaveBeenCalled();
		expect(h.workspace?.holdAttachments).toBe(false);
		expect(h.workspace?.skills).toEqual([]);
		// The settings bar (inside the draft's fragment) offers the approval mode.
		expect(h.workspace?.draftSettings).toEqual(expect.objectContaining({ props: { children: expect.objectContaining({ props: expect.objectContaining({ showApprovalMode: true }) }) } }));
		await act(async () => { await h.workspace?.onSend?.("Fix the build", undefined, "cid-1"); });
		expect(h.launch).toHaveBeenCalledWith("Fix the build", expect.objectContaining({ clientRequestId: "cid-1" }));
		// A cloud session opens on its own surface, so no local echo is seeded for it.
		expect(queryClientEchos()).toBeUndefined();
		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ params: { projectId: "proj-1", sessionId: "cloud-sess-1" } })));
	});

	it("offers a Cloud session beside the local one where Cloud starts standalone agents", async () => {
		const user = userEvent.setup();
		// The project picker sits in the composer's tray.
		const openPicker = async () => {
			cleanup();
			render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId={STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
			const tray = h.workspace?.composerTray;
			cleanup();
			render(<QueryClientProvider client={new QueryClient()}>{tray}</QueryClientProvider>);
			await user.click(screen.getByRole("button", { name: "Project: Standalone session" }));
		};
		await openPicker();
		expect(await screen.findByRole("menuitem", { name: "Standalone session" })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Cloud session" })).toBeNull();

		h.offering = { ready: true, loaded: true, org: { id: "org-1" }, features: ["share", "standalone_agents"], maxAttachmentBytes: undefined };
		await openPicker();
		await user.click(await screen.findByRole("menuitem", { name: "Cloud session" }));
		expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ to: "/new", search: expect.objectContaining({ project: CLOUD_STANDALONE_WORKSPACE_ID }) }));
	});

	it("filters V2 orchestrators by machine and opens the remote copy of a local project ID", async () => {
		const user = userEvent.setup();
		const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
		client.setQueryData(["settings"], { orchestratorMode: "v2" });
		const project = { id: "app", name: "repo", sessions: [], identity: { name: "Atlas", setUp: true, color: "violet" } };
		h.workspaces = [project, { ...project, id: "cloud-app", kind: "cloud", identity: { ...project.identity, name: "Nova" } }];
		h.remoteWorkspaces = [{ ...project, hostId: "studio" }];
		render(<QueryClientProvider client={client}><NewChatPage projectId="app" /></QueryClientProvider>);
		const tray = h.workspace?.composerTray;
		cleanup();
		render(<QueryClientProvider client={client}>{tray}</QueryClientProvider>);
		await user.click(screen.getByRole("button", { name: "Orchestrator: Atlas" }));
		expect(screen.getAllByRole("menuitem", { name: /Atlas/ })).toHaveLength(2);
		expect(screen.getByRole("menuitem", { name: /Nova/ })).toBeInTheDocument();
		await user.click(screen.getByRole("menuitem", { name: /Machine/ }));
		fireEvent.click(await screen.findByRole("menuitemradio", { name: "studio" }));
		expect(screen.queryByRole("menuitem", { name: /Nova/ })).toBeNull();
		expect(h.navigate).not.toHaveBeenCalled();
		await user.click(screen.getByRole("menuitem", { name: /Atlas/ }));
		expect(h.navigate).toHaveBeenCalledWith({ to: "/new", search: { host: "studio", project: "app" }, replace: true });
	});

	it("starts a standalone session or a new project on a saved machine, and shows one it can't reach as offline", async () => {
		const user = userEvent.setup();
		const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
		client.setQueryData(["settings"], { orchestratorMode: "v2" });
		publishSavedRemoteHosts([
			{ hostId: "studio", label: "Studio", status: "connected" },
			{ hostId: "old", label: "Old Mac", status: "offline", failureReason: "incompatible" },
		]);
		render(<QueryClientProvider client={client}><NewChatPage projectId={STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
		const tray = h.workspace?.composerTray;
		cleanup();
		render(<QueryClientProvider client={client}>{tray}</QueryClientProvider>);
		expect(screen.getByRole("button", { name: "Orchestrator: Standalone session" })).toHaveTextContent("This computer");
		const filterTo = async (name: string) => {
			await user.click(screen.getByRole("button", { name: "Orchestrator: Standalone session" }));
			await user.click(screen.getByRole("menuitem", { name: /Machine/ }));
			fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(name) }));
		};
		await filterTo("Old Mac");
		expect(screen.getByRole("menuitem", { name: /Standalone session.*Old Mac · Offline/ })).toHaveAttribute("aria-disabled", "true");
		expect(screen.getByText("Orchestrator versions are incompatible. Update Orchestrator on this computer and the remote host.")).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Create new" })).toBeNull();
		await user.keyboard("{Escape}{Escape}");
		await filterTo("Studio");
		await user.click(screen.getByRole("menuitem", { name: /Standalone session/ }));
		expect(h.navigate).toHaveBeenCalledWith({ to: "/new", search: { host: "studio", project: STANDALONE_WORKSPACE_ID }, replace: true });
		await filterTo("Studio");
		await user.click(screen.getByRole("menuitem", { name: "Create new" }));
		expect(useUiStore.getState().createProjectHostId).toBe("studio");
		publishSavedRemoteHosts([]);
	});

	it("lists the person's Cloud projects beside local ones from a local start, most recently active first", async () => {
		const user = userEvent.setup();
		h.workspaces = [
			{ id: "idle-1", name: "Idle repo", kind: "project", sessions: [] },
			{ id: "proj-1", name: "Local repo", kind: "project", sessions: [{ id: "s-1", updatedAt: "2026-11-30T00:00:00Z", lastInteractionAt: "2026-11-20T00:00:00Z" }] },
			{ id: "cloud-1", name: "Cloud repo", kind: "cloud", sessions: [{ id: "s-2", updatedAt: "2026-11-25T00:00:00Z", createdAt: "2026-11-25T00:00:00Z" }] },
			// Shared from another organization: a new task cannot launch there.
			{ id: "cloud-shared", name: "Their repo", kind: "cloud", shared: { source: "link" }, sessions: [{ id: "s-3", updatedAt: "2026-11-28T00:00:00Z" }] },
		];
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId={STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
		const tray = h.workspace?.composerTray;
		cleanup();
		render(<QueryClientProvider client={new QueryClient()}>{tray}</QueryClientProvider>);
		await user.click(screen.getByRole("button", { name: "Project: Standalone session" }));
		await screen.findByRole("menuitem", { name: "Local repo" });
		// By accessible name: an avatar's letter tile is hidden from it, and a Cloud
		// project's name ends with its Cloud mark.
		const items = screen.getAllByRole("menuitem");
		const order = [/^Standalone session$/, /^Cloud repo/, /^Local repo$/, /^Idle repo$/].map((name) => items.indexOf(screen.getByRole("menuitem", { name })));
		expect(order).toEqual([...order].sort((left, right) => left - right));
		expect(screen.queryByRole("menuitem", { name: /^Their repo/ })).toBeNull();
	});

	// A Cloud session of its own takes files as a project's task does: they
	// ride the first message of its Chat session.
	it("offers files on a Cloud project's task and on a Cloud session where the control plane takes them", () => {
		h.isCloudProject = true;
		h.offering = { ready: true, loaded: true, org: { id: "org-1" }, features: ["attachments", "standalone_agents"], maxAttachmentBytes: 25 * 1024 * 1024 };
		renderPage();
		expect(h.workspace?.holdAttachments).toBe(true);
		expect(h.workspace?.cloudAttachments).toEqual({ maxBytes: 25 * 1024 * 1024 });
		expect(h.workspace?.attachmentsRefusal).toBeUndefined();
		cleanup();
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId={CLOUD_STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
		expect(h.workspace?.holdAttachments).toBe(true);
		expect(h.workspace?.cloudAttachments).toEqual({ maxBytes: 25 * 1024 * 1024 });
		expect(h.workspace?.attachmentsRefusal).toBeUndefined();
	});

	it("says why a Cloud session takes no files where the control plane takes none", () => {
		h.isCloudProject = true;
		h.offering = { ready: true, loaded: true, org: { id: "org-1" }, features: ["standalone_agents"], maxAttachmentBytes: undefined };
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId={CLOUD_STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
		expect(h.workspace?.cloudAttachments).toBeUndefined();
		// A draft that brought files from another target keeps them, with why this one takes none.
		expect(h.workspace?.attachmentsRefusal).toBe("File attachments are not supported for cloud tasks yet.");
	});

	// A send whose answer was lost keeps the files it went with until its
	// outcome is known, even if the target stopped taking files meanwhile:
	// its retry carries them under the same request, and only a new send
	// meets the refusal.
	it("keeps a pending send's files held, without the refusal, until its outcome is known", async () => {
		h.isCloudProject = true;
		h.offering = { ready: true, loaded: true, org: { id: "org-1" }, features: [], maxAttachmentBytes: undefined };
		const page = renderPage();
		expect(h.workspace?.holdAttachments).toBe(false);
		expect(h.workspace?.attachmentsRefusal).toBe("Files can't start a task in this Cloud project yet. Remove them to continue.");
		prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Read this", composerText: "Read this", attachments: [] });
		h.launch.mockRejectedValue(new TypeError("Failed to fetch"));
		await act(async () => {
			await Promise.resolve(h.workspace?.onSend?.("Read this", [{ mimeType: "text/plain", data: "aGk=" }], "cid-1")).catch(() => undefined);
		});
		page.refresh();
		expect(h.workspace?.holdAttachments).toBe(true);
		expect(h.workspace?.attachmentsRefusal).toBeUndefined();
	});

	it("opens a new Cloud standalone agent on the project the control plane made for it", async () => {
		h.isCloudProject = true;
		h.launch.mockImplementation(async () => {
			rememberStandaloneAgent("agent-sess-1", "agent-1");
			return "agent-sess-1";
		});
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId={CLOUD_STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);
		await act(async () => { await h.workspace?.onSend?.("Fix the build", undefined, "cid-1"); });
		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "agent-1", sessionId: "agent-sess-1" },
		})));
	});

	it("takes attachments before a workspace exists and uploads them with the task", async () => {
		h.launch.mockResolvedValue("sess-1");
		renderPage();
		expect(h.workspace?.holdAttachments).toBe(true);
		const files = [
			{ mimeType: "image/png", data: "iVBORw==", name: "shot.png" },
			{ mimeType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", data: "UEsDBA==", name: "brief.docx" },
			{ mimeType: "text/plain", data: "aGk=" },
		];

		await act(async () => { await h.workspace?.onSend?.("What is this?", files, "cid-1"); });

		expect(h.launch).toHaveBeenCalledWith("What is this?", expect.objectContaining({ clientRequestId: "cid-1", attachments: files }));
		expect(originalAttachmentName(".ao/attachments/attachment-1.png", "sess-1")).toBe("shot.png");
		expect(originalAttachmentName(".ao/attachments/attachment-2.docx", "sess-1")).toBe("brief.docx");
		expect(originalAttachmentName(".ao/attachments/attachment-3.txt", "sess-1")).toBeUndefined();
		expect(originalAttachmentName(".ao/attachments/attachment-1.png", "sess-2")).toBeUndefined();
	});

	it("takes the session's top bar from the send until the page returns the brief or closes", async () => {
		useUiStore.setState({ newChatSending: false });
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValueOnce(new Promise<string>((_, fail) => { refuse = fail; }));
		renderPage().showProject(STANDALONE_WORKSPACE_ID);
		expect(useUiStore.getState().newChatSending).toBe(false);
		expect(useUiStore.getState().startingStandaloneTitle).toBeUndefined();

		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => undefined); });
		// Set before the first message paints, so it lands where the session shows it.
		expect(useUiStore.getState().newChatSending).toBe(true);
		expect(useUiStore.getState().startingStandaloneTitle).toBe("Fix the build");
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		await act(async () => {
			refuse(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
			await sent;
		});
		expect(useUiStore.getState().newChatSending).toBe(false);
		expect(useUiStore.getState().startingStandaloneTitle).toBeUndefined();

		// Leaving mid-send gives the bar back too.
		h.launch.mockReturnValueOnce(new Promise<string>(() => undefined));
		act(() => { void Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-2")).catch(() => undefined); });
		expect(useUiStore.getState().newChatSending).toBe(true);
		cleanup();
		expect(useUiStore.getState().newChatSending).toBe(false);
		expect(useUiStore.getState().startingStandaloneTitle).toBeUndefined();
	});

	it("returns a refused brief to the composer and restores the selectors", async () => {
		h.launch.mockRejectedValue(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
		renderPage();
		let outcome: unknown;
		await act(async () => {
			outcome = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(outcome).toMatchObject({ message: "Agent is not installed", code: "TASK_CREATE_FAILED", hideInSwarm: true });
		expect(h.workspace?.localEchos).toBeUndefined();
		expect(h.workspace?.draftSettings).toBeTruthy();
		expect(h.navigate).not.toHaveBeenCalled();
	});

	it("clears a typed model refusal so the next send uses the reviewed choice", async () => {
		h.launch.mockRejectedValueOnce(Object.assign(new Error("Review the agent default and start again"), { name: "TaskCreateError", code: "UNSUPPORTED_MODEL" }))
			.mockResolvedValueOnce("sess-2");
		renderPage();
		let refusal: unknown;
		await act(async () => {
			refusal = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(refusal).toMatchObject({ code: "TASK_CREATE_FAILED" });
		expect(JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}")).toEqual({});
		h.replay = { ...h.replay, model: "agent-default" };
		await act(async () => { await h.workspace?.onSend?.("Fix the build", undefined, "cid-2"); });
		expect(h.launch).toHaveBeenNthCalledWith(2, "Fix the build", expect.objectContaining({
			clientRequestId: "cid-2",
			replay: expect.objectContaining({ model: "agent-default" }),
		}));
	});

	it("shows the new branch input after a primary send conflict", async () => {
		h.launch.mockRejectedValue(new Error("Branch is in use"));
		const page = renderPage();
		await act(async () => {
			await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => undefined);
		});
		const chooseBranch = vi.fn();
		h.error = "That branch is open in another worktree.";
		h.errorAction = {
			label: "Choose new branch",
			onClick: chooseBranch,
			input: {
				label: "New branch name",
				value: "",
				onChange: (value) => {
					if (h.errorAction?.input) h.errorAction.input.value = value;
					page.refresh();
				},
			},
		};
		act(() => page.refresh());
		expect(screen.getByRole("alert")).toHaveTextContent(h.error);
		const button = screen.getByRole("button", { name: "Choose new branch" });
		expect(button).toBeDisabled();
		fireEvent.change(screen.getByRole("textbox", { name: "New branch name" }), { target: { value: "fix/new-branch" } });
		expect(button).toBeEnabled();
		fireEvent.click(button);
		expect(chooseBranch).toHaveBeenCalledOnce();
	});

	it("keeps only the way out when the composer already shows the refused send's reason", async () => {
		const reason = "Out of usage credits. Tasks on your own compute use credits for orchestration. Ask an admin to add credits, or run on Orchestrator Cloud.";
		h.launch.mockRejectedValue(Object.assign(new Error(reason), { name: "TaskCreateError", code: "CREDITS_REQUIRED", status: 402 }));
		const page = renderPage();
		await act(async () => {
			await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => undefined);
		});
		const runOnCloud = vi.fn();
		h.error = reason;
		h.errorAction = { label: "Run on Orchestrator Cloud", onClick: runOnCloud };
		act(() => page.refresh());
		expect(screen.queryByRole("alert")).toBeNull();
		expect(screen.queryByText(reason)).toBeNull();
		fireEvent.click(screen.getByRole("button", { name: "Run on Orchestrator Cloud" }));
		expect(runOnCloud).toHaveBeenCalledOnce();
	});

	it("shows the install action after a primary send reports a missing agent", async () => {
		h.launch.mockRejectedValue(new Error("Agent binary not found"));
		const page = renderPage();
		await act(async () => {
			await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => undefined);
		});
		const openSettings = vi.fn();
		h.error = "This agent is not installed.";
		h.errorAction = { label: "Open Agent Harnesses", onClick: openSettings };
		act(() => page.refresh());
		expect(screen.getByRole("alert")).toHaveTextContent(h.error);
		fireEvent.click(screen.getByRole("button", { name: "Open Agent Harnesses" }));
		expect(openSettings).toHaveBeenCalledOnce();
	});

	it("offers Harness settings beside the no-agent message", () => {
		const openSettings = vi.fn();
		h.remoteLoadError = "No agent is ready. Set one up in Settings.";
		h.remoteLoadErrorAction = { label: "Open Agent Harnesses", onClick: openSettings };
		renderPage();
		expect(screen.getByRole("alert")).toHaveTextContent(h.remoteLoadError);
		fireEvent.click(screen.getByRole("button", { name: "Open Agent Harnesses" }));
		expect(openSettings).toHaveBeenCalledOnce();
	});

	it("blocks fresh sends during loading and rechecks the original page after preparation", () => {
		h.canSubmit = false;
		h.readinessPending = true;
		const page = renderPage();
		expect(h.workspace?.composerFieldsBlocked).toBe("Loading…");
		const admitted = h.workspace!.canSendDraft!;
		expect(admitted()).toBe(false);
		h.canSubmit = true;
		h.readinessPending = false;
		page.refresh();
		expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
		expect(admitted()).toBe(true);
		expect(h.launch).not.toHaveBeenCalled();
		page.showProject("proj-2");
		expect(admitted()).toBe(false);
	});

	it.each(["throw", "ignore"])("does not launch an initial send when its final retry details cannot be saved: %s", async (failure) => {
		renderPage();
		prepareChatComposerDelivery(draftScope, { composerText: "Add a size filter", requestText: "Add a size filter", attachments: [], kind: "send", optimistic: true, clientMessageId: "save-failed" });
		const prototype = window.localStorage;
		const original = prototype.setItem;
		const write = vi.spyOn(prototype, "setItem").mockImplementation(function (this: Storage, key, value) {
			if (key === "ao.newTask.pendingLaunch.v1") {
				if (failure === "throw") throw new DOMException("Storage refused", "QuotaExceededError");
				return;
			}
			original.call(this, key, value);
		});
		try {
			let refusal: unknown;
			await act(async () => {
				refusal = await Promise.resolve(h.workspace!.onSend!("Add a size filter", undefined, "save-failed")).catch((error: unknown) => error);
			});
			expect(refusal).toMatchObject({ code: "TASK_CREATE_FAILED" });
			expect((refusal as { hideInSwarm?: boolean }).hideInSwarm).toBeUndefined();
			expect(h.launch).not.toHaveBeenCalled();
			expect(readChatSessionDraft(draftScope).composer.delivery?.requestText).toBe("Add a size filter");
		} finally { write.mockRestore(); }
	});

	it.each(["{", "[]", "null"])("refuses a malformed pending map without overwriting it: %s", async (raw) => {
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", raw);
		renderPage();
		await act(async () => {
			await expect(h.workspace!.onSend!("Add a size filter", undefined, "bad-map")).rejects.toMatchObject({ code: "TASK_CREATE_FAILED" });
		});
		expect(h.launch).not.toHaveBeenCalled();
		expect(window.localStorage.getItem("ao.newTask.pendingLaunch.v1")).toBe(raw);
	});

	it("preserves another host's pending entry when saving an initial send", async () => {
		const remote = { clientMessageId: "remote-id", projectId: "remote-project", replay: h.replay, settings: {} };
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", JSON.stringify({ remote }));
		h.launch.mockRejectedValue(new TypeError("Failed to fetch"));
		renderPage();
		await act(async () => { await Promise.resolve(h.workspace!.onSend!("Add a size filter", undefined, "local-id")).catch(() => undefined); });
		expect(h.launch).toHaveBeenCalledOnce();
		expect(JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1")!).remote).toEqual(JSON.parse(JSON.stringify(remote)));
	});

	it("refuses an unreadable pending map without deleting another host's entry", async () => {
		const raw = JSON.stringify({ remote: { clientMessageId: "remote-id", projectId: "remote-project", replay: h.replay, settings: {} } });
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", raw);
		renderPage();
		const prototype = window.localStorage;
		const original = prototype.getItem;
		const read = vi.spyOn(prototype, "getItem").mockImplementation(function (this: Storage, key) {
			if (key === "ao.newTask.pendingLaunch.v1") throw new DOMException("Storage unreadable", "SecurityError");
			return original.call(this, key);
		});
		try {
			await act(async () => { await expect(h.workspace!.onSend!("Add a size filter", undefined, "local-id")).rejects.toMatchObject({ code: "TASK_CREATE_FAILED" }); });
			expect(h.launch).not.toHaveBeenCalled();
		} finally { read.mockRestore(); }
		expect(window.localStorage.getItem("ao.newTask.pendingLaunch.v1")).toBe(raw);
	});

	it("keeps the Harness settings action after a send is refused for having no agent", async () => {
		const openSettings = vi.fn();
		h.canSubmit = false;
		h.remoteLoadError = "No agent is ready. Set one up in Settings.";
		h.remoteLoadErrorAction = { label: "Open Agent Harnesses", onClick: openSettings };
		renderPage();
		let refusal: unknown;
		await act(async () => {
			refusal = await Promise.resolve(h.workspace?.onSend?.("Set up my project", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(refusal).toMatchObject({ message: h.remoteLoadError });
		// The composer shows the refused send's reason, so the notice keeps only the action.
		expect(screen.queryByText(h.remoteLoadError)).not.toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Open Agent Harnesses" }));
		expect(openSettings).toHaveBeenCalledOnce();
	});

	it("leaves a lost response uncertain so the composer retries with the same request id", async () => {
		h.launch.mockRejectedValue(new TypeError("Failed to fetch"));
		renderPage();
		let outcome: unknown;
		await act(async () => {
			outcome = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(outcome).toBeInstanceOf(TypeError);
		expect(outcome).not.toHaveProperty("code");
		expect(h.navigate).not.toHaveBeenCalled();
	});

	// A Cloud create's error carries the control plane's HTTP status.
	const createError = (message: string, status: number, code?: string) =>
		Object.assign(new Error(message), { name: "TaskCreateError", status, ...(code ? { code } : {}) });

	it.each([
		{ status: 500, code: "internal_error" },
		{ status: 502, code: undefined },
		{ status: 503, code: "unavailable" },
		{ status: 504, code: undefined },
		{ status: 429, code: "rate_limited" },
		{ status: 429, code: undefined },
	])("leaves a $status ($code) answer to a create uncertain, so the composer retries it with the same request id", async ({ status, code }) => {
		h.isCloudProject = true;
		h.launch.mockRejectedValue(createError("The control plane could not finish the request.", status, code));
		renderPage();
		// The composer holds the send while it is in flight, as it does in the app.
		prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
		let outcome: unknown;
		await act(async () => {
			outcome = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		// The error itself, not a final refusal: the composer keeps the send and offers "Retry message safely".
		expect(outcome).toMatchObject({ status });
		expect(outcome).not.toMatchObject({ code: "TASK_CREATE_FAILED" });
		expect(JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}").local).toMatchObject({ clientMessageId: "cid-1" });
		expect(h.navigate).not.toHaveBeenCalled();
	});

	it.each([
		{ status: 409, code: "WORKER_SLOTS_FULL", message: "All your plan's running sessions are in use." },
		{ status: 402, code: "PLAN_REQUIRED", message: "Cloud sessions need a plan." },
		{ status: 429, code: "WEEKLY_LIMIT_REACHED", message: "You have used this week's Cloud hours." },
		{ status: 422, code: "validation_error", message: "The brief is too long." },
	])("keeps a $status $code refusal final, with its own message", async ({ status, code, message }) => {
		h.isCloudProject = true;
		h.launch.mockRejectedValue(createError(message, status, code));
		renderPage();
		let outcome: unknown;
		await act(async () => {
			outcome = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(outcome).toMatchObject({ message, code: "TASK_CREATE_FAILED" });
	});

	it("becomes a fresh new chat when it moved to another project during the hand-off", async () => {
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		// The session exists; before the page hands over, a new task opens for another project.
		await act(async () => {
			resolve("sess-1");
			page.showProject("proj-2");
			await sent;
		});
		await waitFor(() => expect(h.workspace?.localEchos).toBeUndefined());
		expect(h.navigate).not.toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "sess-1" }) }));
		expect(h.workspace?.busy).toBe(false);
	});

	it("opens a fresh task when the session page is still loading", async () => {
		let finishNavigation!: () => void;
		h.navigate.mockReturnValue(new Promise<void>((resolve) => { finishNavigation = resolve; }));
		h.launch.mockResolvedValue("sess-1");
		const other = newChatDraftScope("studio");
		writeChatComposerText(other, "A remote draft");
		useNewTaskGoalStore.getState().setDraft("studio", { goal: "A remote goal" });
		const page = renderPage();
		const composer = installTerminalComposer();
		writeChatComposerText(draftScope, "Fix the build");
		await act(async () => { await composer.submit(); });
		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ params: { projectId: "proj-1", sessionId: "sess-1" } })));
		expect(readChatSessionDraft(draftScope).composer.delivery).toBeUndefined();
		expect(h.workspace?.localEchos).toEqual([expect.objectContaining({ text: "Fix the build" })]);
		const pageKey = useUiStore.getState().newChatPageKey;
		act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
		await waitFor(() => expect(useUiStore.getState().newChatPageKey).toBe(pageKey + 1));
		act(() => page.remount());
		expect(h.workspace?.localEchos).toBeUndefined();
		expect(h.workspace?.busy).toBe(false);
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");
		expect(readChatSessionDraft(other).composer.text).toBe("A remote draft");
		expect(useNewTaskGoalStore.getState().drafts.studio).toEqual({ goal: "A remote goal" });
		finishNavigation();
	});

	it("lets a starting send finish in the background on a New Task request, under a fresh page", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [] });
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		const queryClient = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		const takeDraft = vi.fn(() => ({ text: "Also add tests", send: true }));
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft };
		const pageKey = useUiStore.getState().newChatPageKey;

		// ⌘N for the same project changes no URL: the composer is let go now and the page remounts.
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		expect(takeDraft).toHaveBeenCalledOnce();
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([{ id: "cid-1", hostKey: "local", name: "Fix the build" }]);
		await waitFor(() => expect(useUiStore.getState().newChatPageKey).toBe(pageKey + 1));
		act(() => queryClient.remount());
		expect(screen.getByRole("status").textContent).toBe("Starting “Fix the build” in the background…");

		await act(async () => {
			resolve("sess-1");
			await new Promise((done) => setTimeout(done, 0));
		});
		await waitFor(() => expect(useUiStore.getState().newChatBackgroundStarts).toEqual([]));
		expect(queryClient.getQueryData(["conversation-local-echos"])).toEqual({
			"sess-1": [expect.objectContaining({ clientMessageId: "cid-1", text: "Fix the build", opening: true })],
		});
		// Nobody watches a background start, so the follow-up waits unsent in its session's box.
		expect(takeComposerHandoff("sess-1")).toEqual({ text: "Also add tests", send: false });
		expect(h.navigate).not.toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "sess-1" }) }));
	});

	it("gives a background start's follow-up to its session's composer when that is already open", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [] });
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft: () => ({ text: "Also add tests", send: true }) };
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });

		// The session was opened from the sidebar before its create answered.
		const received: ({ text: string; send: boolean } | undefined)[] = [];
		const unsubscribe = watchComposerHandoff("sess-1", () => received.push(takeComposerHandoff("sess-1")));
		await act(async () => {
			resolve("sess-1");
			await new Promise((done) => setTimeout(done, 0));
		});
		await waitFor(() => expect(received).toEqual([{ text: "Also add tests", send: false }]));
		expect(takeComposerHandoff("sess-1")).toBeUndefined();
		unsubscribe();
	});

	it("keeps a retry of a send whose answer was lost on its page through a New Task request", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null });
		prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", JSON.stringify({ local: { clientMessageId: "cid-1", projectId: "proj-1", replay: h.replay, settings: {} } }));
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		renderPage();
		let outcome!: Promise<unknown>;
		act(() => { outcome = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([]);

		await act(async () => {
			refuse(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
			await outcome;
		});
		expect(await outcome).toMatchObject({ code: "AGENT_NOT_INSTALLED" });
		expect(useUiStore.getState().globalToast).toBeNull();
	});

	// The composer holds the send while it is in flight, as it does in the app.
	const sendHeld = () => {
		prepareChatComposerDelivery(draftScope, { kind: "send", optimistic: true, clientMessageId: "cid-1", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
	};

	it.each([
		{ case: "its launch record says it may have left", held: "cid-1", recorded: true },
		{ case: "the mark names another send", held: "cid-0", recorded: false },
	])("keeps a send locked when $case", ({ held, recorded }) => {
		sendHeld();
		window.localStorage.setItem("ao.newTask.heldSend.v1:local", held);
		if (recorded) window.localStorage.setItem("ao.newTask.pendingLaunch.v1", JSON.stringify({ local: { clientMessageId: "cid-1", projectId: "proj-1", replay: h.replay, settings: {} } }));
		renderPage();
		expect(readChatSessionDraft(draftScope).composer).toMatchObject({ text: "", delivery: { clientMessageId: "cid-1", state: "dispatching" } });
	});

	it("keeps the retry record until the new session has opened", async () => {
		h.launch.mockResolvedValue("sess-1");
		const page = renderPage();
		sendHeld();
		let opened!: () => void;
		const refresh = vi.spyOn(page, "invalidateQueries").mockReturnValue(new Promise<void>((resolve) => { opened = resolve; }));
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace!.onSend!("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(refresh).toHaveBeenCalled());
		const record = () => JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}");
		expect(record().local).toMatchObject({ clientMessageId: "cid-1" });
		await act(async () => { opened(); await sent; });
		expect(record()).toEqual({});
	});

	it("lets a move to another project stand while the new session opens", async () => {
		h.launch.mockResolvedValue("sess-1");
		const page = renderPage();
		sendHeld();
		const refresh = vi.spyOn(page, "invalidateQueries").mockReturnValue(new Promise<void>(() => undefined));
		act(() => { void h.workspace!.onSend!("Fix the build", undefined, "cid-1"); });
		await waitFor(() => expect(refresh).toHaveBeenCalled());
		h.navigate.mockClear();
		act(() => page.showProject("proj-2"));
		expect(h.navigate).not.toHaveBeenCalled();
	});

	it("requires a new explicit ready send before allowing a background start", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [] });
		h.canSubmit = false;
		h.launch.mockReturnValue(new Promise<string>(() => undefined));
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error); });
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([]);

		h.canSubmit = true;
		act(() => page.refresh());
		await act(async () => { await sent; });
		expect(h.launch).not.toHaveBeenCalled();
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([]);
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-2")); });
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		expect(h.launch).toHaveBeenCalledOnce();
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([{ id: "cid-2", hostKey: "local", name: "Fix the build" }]);
	});

	it("says a background start failed and restores its brief from the toast once the box is free", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null });
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });

		await act(async () => {
			refuse(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
			await new Promise((done) => setTimeout(done, 0));
		});
		const toast = useUiStore.getState().globalToast;
		expect(toast).toMatchObject({ title: "“Fix the build” didn't start", body: "Agent is not installed", tone: "error", durationMs: 0, action: { label: "Restore message" } });
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([]);

		// A box holding another message, or a send from the fresh page, keeps the brief in its toast.
		writeChatComposerText(draftScope, "Something new");
		act(() => toast?.action?.run());
		let again = useUiStore.getState().globalToast;
		expect(again).toMatchObject({ title: "“Fix the build” didn't start", body: "Send or clear the message box, then restore this one.", action: { label: "Restore message" } });
		expect(again?.nonce).not.toBe(toast?.nonce);
		expect(readChatSessionDraft(draftScope).composer.text).toBe("Something new");
		writeChatComposerText(draftScope, "");
		// Typing the box holds but could not save counts too.
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft: vi.fn() };
		act(() => again?.action?.run());
		again = useUiStore.getState().globalToast;
		expect(again?.body).toBe("Send or clear the message box, then restore this one.");
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");
		// So does a file still being read, which would land in the restored brief.
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => true, hasPendingAttachments: () => true, setDraft: vi.fn(), takeDraft: vi.fn() };
		act(() => again?.action?.run());
		again = useUiStore.getState().globalToast;
		expect(again?.body).toBe("Send or clear the message box, then restore this one.");
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");
		h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => true, setDraft: vi.fn(), takeDraft: vi.fn() };
		const token = beginChatComposerMutation(draftScope)!;
		act(() => again?.action?.run());
		again = useUiStore.getState().globalToast;
		expect(again?.body).toBe("Send or clear the message box, then restore this one.");
		cancelChatComposerMutation(draftScope, token);

		const nonce = useUiStore.getState().newTaskRequest?.nonce;
		act(() => again?.action?.run());
		expect(readChatSessionDraft(draftScope).composer.text).toBe("Fix the build");
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "proj-1" });
		expect(useUiStore.getState().newTaskRequest?.nonce).not.toBe(nonce);
	});

	it("says a background start whose answer was lost may have started anyway", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null });
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });

		await act(async () => {
			refuse(new TypeError("Failed to fetch"));
			await new Promise((done) => setTimeout(done, 0));
		});
		expect(useUiStore.getState().globalToast).toMatchObject({
			title: "Couldn't confirm “Fix the build” started",
			body: "Check the sidebar before you send it again.",
			action: { label: "Restore message" },
		});
		// Nothing goes back on its own: it may already be running.
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");
	});

	it("starts the fallback once when its button is clicked twice", async () => {
		h.fallbackAction = "tui";
		h.launch.mockReturnValue(new Promise<string>(() => undefined));
		writeChatComposerText(draftScope, "Fix the build");
		renderPage();
		const composer = installTerminalComposer();
		const button = screen.getByRole("button", { name: "Create as Terminal UI" });
		await act(async () => {
			fireEvent.click(button);
			fireEvent.click(button);
		});
		expect(composer.submit).toHaveBeenCalledTimes(1);
		expect(h.launch).toHaveBeenCalledTimes(1);
		expect(h.launchFallback).not.toHaveBeenCalled();
	});

	it("opens a fresh task after a Terminal fallback succeeds while its session refresh is held", async () => {
		h.fallbackAction = "tui";
		h.launch.mockResolvedValue("sess-1");
		writeChatComposerText(draftScope, "Fix the build");
		const page = renderPage();
		const composer = installTerminalComposer();
		let releaseRefresh!: () => void;
		const refresh = vi.spyOn(page, "invalidateQueries").mockReturnValueOnce(new Promise<void>((resolve) => { releaseRefresh = resolve; }));
		const pageKey = useUiStore.getState().newChatPageKey;
		act(() => fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" })));
		await waitFor(() => expect(refresh).toHaveBeenCalled());
		act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
		expect(useUiStore.getState().newChatPageKey).toBe(pageKey);
		expect(h.launch).toHaveBeenCalledOnce();
		await act(async () => { releaseRefresh(); await composer.submit.mock.results[0]!.value; });
		expect(composer.settled).toHaveBeenCalledOnce();
		await waitFor(() => expect(useUiStore.getState().newChatPageKey).toBe(pageKey + 1));
		act(() => page.remount());
		expect(readChatSessionDraft(draftScope).composer.delivery).toBeUndefined();
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");
		expect(h.workspace?.localEchos).toBeUndefined();
		expect(h.navigate).not.toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "sess-1" }) }));
	});

	it("keeps a Terminal delivery when its acceptance has not been saved", async () => {
		h.fallbackAction = "tui";
		h.launch.mockResolvedValue("sess-1");
		writeChatComposerText(draftScope, "Fix the build");
		const page = renderPage();
		let releaseRefresh!: () => void;
		const refresh = vi.spyOn(page, "invalidateQueries").mockReturnValueOnce(new Promise<void>((resolve) => { releaseRefresh = resolve; }));
		h.workspace!.composerRef!.current = {
			focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft: () => undefined,
			submit: async () => {
				prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-terminal", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
				await h.workspace!.onSend!("Fix the build", undefined, "cid-terminal");
			},
		};
		const pageKey = useUiStore.getState().newChatPageKey;
		act(() => fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" })));
		await waitFor(() => expect(refresh).toHaveBeenCalled());
		act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
		await act(async () => { releaseRefresh(); await new Promise((resolve) => setTimeout(resolve, 20)); });
		expect(useUiStore.getState().newChatPageKey).toBe(pageKey);
		expect(readChatSessionDraft(draftScope).composer.delivery?.clientMessageId).toBe("cid-terminal");
		expect(h.navigate).not.toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "sess-1" }) }));
		act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
		expect(useUiStore.getState().newChatPageKey).toBe(pageKey);
		expect(readChatSessionDraft(draftScope).composer.delivery?.clientMessageId).toBe("cid-terminal");
	});

	it.each(["tui", "bypass-permissions"])("passes the current held files to the %s fallback and waits for preparation", async (fallback) => {
		h.fallbackAction = fallback;
		h.launchFallback.mockResolvedValue("fallback-session");
		if (fallback === "tui") h.launch.mockResolvedValue("fallback-session");
		writeChatComposerText(draftScope, "Read the attached file");
		renderPage();
		const files = [{ mimeType: "text/plain", data: btoa("hello"), name: "notes.txt" }];
		const removedFile = { mimeType: "image/png", data: "iVBORw==", name: "removed.png" };
		let held = [...files, removedFile];
		const composer = fallback === "tui" ? installTerminalComposer(() => held) : undefined;
		act(() => h.workspace?.onHeldAttachmentsChange?.([...files, removedFile], true));
		const button = screen.getByRole("button", { name: "Create as Terminal UI" });
		expect(button).toBeDisabled();
		if (composer) expect(composer.submit).not.toHaveBeenCalled();

		held = files;
		act(() => h.workspace?.onHeldAttachmentsChange?.(files, false));
		await act(async () => fireEvent.click(button));
		if (fallback === "tui") {
			expect(h.launch).toHaveBeenCalledWith("Read the attached file", expect.objectContaining({ attachments: files, replay: expect.objectContaining({ mode: "tui" }), clientRequestId: expect.any(String) }));
			expect(h.launch.mock.calls[0][1].attachments).not.toContainEqual(removedFile);
			expect(h.launchFallback).not.toHaveBeenCalled();
		} else {
			expect(h.launchFallback).toHaveBeenCalledWith("Read the attached file", expect.any(String), files, undefined);
			expect(h.launch).not.toHaveBeenCalled();
		}
	});

	it.each(["missing", "denied"])("keeps an unknown delivery locked when its missing index has a %s receipt", async (failure) => {
		const lookup = vi.spyOn(launchRequests, "readTerminalLaunchRequest");
		if (failure === "missing") lookup.mockResolvedValue(undefined);
		else lookup.mockRejectedValue(new DOMException("denied", "SecurityError"));
		try {
			prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "unknown-terminal", requestText: "Add a size filter", composerText: "Add a size filter", attachments: [] });
			renderPage();
			await screen.findByText("Draft couldn’t be saved. Keep this chat open or copy it before leaving.");
			let outcome: unknown;
			await act(async () => {
				outcome = await Promise.resolve(h.workspace?.onSend?.("Changed draft", undefined, "unknown-terminal")).catch((error: unknown) => error);
			});
			expect(outcome).toBeInstanceOf(Error);
			expect(outcome).toMatchObject({ name: "Error", code: "NEW_TASK_RECOVERY_UNAVAILABLE", message: "Draft couldn’t be saved. Keep this chat open or copy it before leaving." });
			expect(h.launch).not.toHaveBeenCalled();
			expect(h.launchFallback).not.toHaveBeenCalled();
			expect(readChatSessionDraft(draftScope).composer.delivery).toMatchObject({ clientMessageId: "unknown-terminal", requestText: "Add a size filter" });
			const tray = h.workspace?.composerTray as ReactElement<{ children: ReactElement<{ disabled?: boolean }>[] }>;
			expect(tray.props.children[0]!.props.disabled).toBe(true);
		} finally {
			lookup.mockRestore();
		}
	});

	it("keeps a refused retry on its project and shows why", async () => {
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
		renderPage();
		prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
		await act(async () => {
			await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch(() => undefined);
		});
		h.launch.mockRejectedValueOnce(Object.assign(new Error("Claude Code needs you to sign in again."), { name: "TaskCreateError", code: "AGENT_AUTH_REQUIRED" }));
		let outcome: unknown;
		await act(async () => {
			outcome = await Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-1")).catch((error: unknown) => error);
		});
		// The composer still holds the first attempt, whose outcome is unknown.
		expect(outcome).toMatchObject({ code: "AGENT_AUTH_REQUIRED" });
		expect(JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}").local).toMatchObject({ clientMessageId: "cid-1", projectId: "proj-1" });
		expect(screen.getByRole("alert")).toHaveTextContent("Claude Code needs you to sign in again.");
	});
});

describe("Home (the New session page the app opens on)", () => {
	const orchestrators = (n: number) => Array.from({ length: n }, (_, i) => ({
		id: `proj-${i}`, name: `proj-${i}`, kind: "project",
		sessions: [{ id: `proj-${i}-orchestrator`, kind: "orchestrator", status: "idle", createdAt: new Date(Date.UTC(2026, 11, 20 - i)).toISOString(), prs: [] }],
	}));
	const renderAt = (home: boolean) =>
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage home={home} projectId={STANDALONE_WORKSPACE_ID} /></QueryClientProvider>);

	it("shows the recent orchestrators under the composer: 3, then up to 10 after Show more", () => {
		h.workspaces = orchestrators(12);
		renderAt(true);
		expect(screen.getByTestId("home-recents")).toBeInTheDocument();
		expect(screen.getByText("proj-2")).toBeInTheDocument();
		expect(screen.queryByText("proj-3")).toBeNull();
		fireEvent.click(screen.getByRole("button", { name: "Show more" }));
		expect(screen.getByText("proj-9")).toBeInTheDocument();
		expect(screen.queryByText("proj-10")).toBeNull();
	});

	it("keeps a project pick on Home, so its recents stay", async () => {
		h.workspaces = [{ id: "proj-1", name: "Project", kind: "project", sessions: [] }];
		renderAt(true);
		const tray = h.workspace?.composerTray;
		cleanup();
		render(<QueryClientProvider client={new QueryClient()}>{tray}</QueryClientProvider>);
		await userEvent.setup().click(screen.getByRole("button", { name: "Project: Standalone session" }));
		await userEvent.setup().click(await screen.findByRole("menuitem", { name: "Project" }));
		expect(h.navigate).toHaveBeenLastCalledWith({ to: "/", search: { project: "proj-1", host: undefined }, replace: true });
	});

	it("leaving Home mid-send lets the send finish in the background; the '+' page is unchanged", async () => {
		for (const home of [true, false]) {
			useUiStore.setState({ newChatBackgroundStarts: [] });
			h.launch.mockReset().mockReturnValue(new Promise<string>(() => {}));
			const { unmount } = renderAt(home);
			act(() => { void h.workspace?.onSend?.("Fix the build", undefined, `cid-${home}`); });
			await waitFor(() => expect(h.launch).toHaveBeenCalled());
			const takeDraft = vi.fn(() => ({ text: "Also add tests", send: true }));
			h.workspace!.composerRef!.current = { focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft };
			unmount();
			expect(useUiStore.getState().newChatBackgroundStarts).toEqual(home ? [{ id: "cid-true", hostKey: "local", name: "Fix the build" }] : []);
			// Home's follow-up goes with the send, to its session.
			expect(takeDraft).toHaveBeenCalledTimes(home ? 1 : 0);
		}
	});

	it("a New Task from Home detaches an in-flight launch first, so /new opens editable, and a late refusal is still reported", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null });
		let refuse!: (error: Error) => void;
		h.launch.mockReset().mockReturnValue(new Promise<string>((_, reject) => { refuse = reject; }));
		const pageKey = useUiStore.getState().newChatPageKey;
		const { unmount } = renderAt(true);
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Fix the build", undefined, "cid-home")).catch((error: unknown) => error); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		// NewTaskNavigator resets Home before it navigates away.
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		expect(useUiStore.getState().newChatBackgroundStarts).toEqual([{ id: "cid-home", hostKey: "local", name: "Fix the build" }]);
		await waitFor(() => expect(useUiStore.getState().newChatPageKey).toBe(pageKey + 1));
		unmount();
		// The page /new opens on is not held by the launch.
		renderAt(false);
		expect(h.workspace?.busy).toBe(false);
		await act(async () => {
			refuse(Object.assign(new Error("Agent is not installed"), { name: "TaskCreateError", code: "AGENT_NOT_INSTALLED" }));
			await new Promise((done) => setTimeout(done, 0));
		});
		expect(useUiStore.getState().globalToast?.title ?? useUiStore.getState().globalToasts.at(-1)?.title).toContain("Fix the build");
	});

	it("the '+' New session page has no recents", () => {
		h.workspaces = orchestrators(5);
		renderAt(false);
		expect(screen.queryByTestId("home-recents")).toBeNull();
		expect(screen.queryByText("proj-0")).toBeNull();
	});
});

describe("New chat opened from Report a problem", () => {
	const saveSend = (projectId: string) => {
		prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Fix the build", composerText: "Fix the build", attachments: [] });
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", JSON.stringify({
			local: { clientMessageId: "cid-1", projectId, replay: {}, settings: {} },
		}));
	};
	const renderReport = (projectId: string, report: boolean) => {
		const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const page = (id: string) => <QueryClientProvider client={queryClient}><NewChatPage projectId={id} report={report} /></QueryClientProvider>;
		const { rerender } = render(page(projectId));
		return { queryClient, refresh: () => rerender(page(projectId)) };
	};
	const picker = (queryClient: QueryClient) => {
		render(<QueryClientProvider client={queryClient}>{h.workspace?.composerTray}</QueryClientProvider>);
		return screen.getByRole("button", { name: /^Project: / });
	};
	it.each([
		{ report: true, heading: "What went wrong?" },
		{ report: false, heading: undefined },
	])("overrides the welcome heading only for report mode (report: $report)", ({ report, heading }) => {
		renderReport(STANDALONE_WORKSPACE_ID, report);
		expect(h.workspace?.welcomeHeading).toBe(heading);
	});

	it("stays on Scratchpad with the project picker locked", () => {
		const { queryClient } = renderReport(STANDALONE_WORKSPACE_ID, true);
		expect(picker(queryClient)).toBeDisabled();
		expect(h.navigate).not.toHaveBeenCalled();
	});

	it("leaves the project picker open on a normal new chat", () => {
		const { queryClient } = renderReport(STANDALONE_WORKSPACE_ID, false);
		expect(picker(queryClient)).toBeEnabled();
	});

	it("follows a saved send to its project, still as a report", () => {
		saveSend("proj-1");
		renderReport(STANDALONE_WORKSPACE_ID, true);
		expect(h.navigate).toHaveBeenCalledWith({ to: "/new", search: { project: "proj-1", host: undefined, report: true }, replace: true });
	});

	it("waits for a saved send on its project, then returns to Scratchpad", () => {
		saveSend("proj-1");
		const { refresh } = renderReport("proj-1", true);
		expect(h.navigate).not.toHaveBeenCalled();
		const delivery = readChatSessionDraft(draftScope).composer.delivery!;
		expect(markChatComposerDeliveryAccepted(draftScope, delivery.clientMessageId, delivery.revision).ok).toBe(true);
		const cleared = clearAcceptedChatComposer(draftScope, delivery.revision);
		expect(cleared.ok && cleared.cleared).toBe(true);
		window.localStorage.removeItem("ao.newTask.pendingLaunch.v1");
		refresh();
		expect(h.navigate).toHaveBeenCalledWith({ to: "/new", search: { host: undefined, report: true }, replace: true });
	});

	it("leaves a normal new chat on its project", () => {
		renderReport("proj-1", false);
		expect(h.navigate).not.toHaveBeenCalled();
	});

	it.each([
		{ report: false, left: "keep this" },
		{ report: true, left: `${REPORT_PROBLEM_PROMPT}\n\nkeep this` },
	])("takes the report prompt out only for a normal new chat (report: $report)", ({ report, left }) => {
		window.localStorage.clear();
		writeChatComposerText(draftScope, `${REPORT_PROBLEM_PROMPT}\n\nkeep this`);
		renderReport(STANDALONE_WORKSPACE_ID, report);
		expect(readChatSessionDraft(draftScope).composer.text).toBe(left);
	});
});

describe("New Chat permission menu capabilities", () => {
	it.each([false, true])("offers only Kimi's default with saved template %s", async (saved) => {
		h.harness = "kimi";
		h.approvalMode = "default";
		h.approvalModes = ["default"];
		if (saved) rememberChatSettingsTemplate("kimi", undefined, { options: [
			{ id: "model", name: "Model", category: "model", type: "select", currentValue: "gpt-6", choices: [{ value: "gpt-6", name: "GPT-6" }] },
			{ id: "mode", name: "Mode", category: "mode", type: "select", currentValue: "auto", choices: [
				{ value: "default", name: "Default", permissionMode: "default" },
				{ value: "auto", name: "Auto", permissionMode: "auto" },
				{ value: "bypass", name: "Bypass", permissionMode: "bypass-permissions" },
			] },
		] });
		const queryClient = renderPage();
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		await userEvent.click(screen.getByRole("button", { name: saved ? "Mode" : "Approval policy for the next turn" }));
		expect(screen.getAllByRole("menuitemradio")).toHaveLength(1);
		expect(screen.getByRole("menuitemradio")).toHaveTextContent("Use agent permissions");
		expect(screen.queryByRole("menuitemradio", { name: /Auto-approve/ })).toBeNull();
		expect(screen.queryByRole("menuitemradio", { name: /Bypass/ })).toBeNull();
	});
	it("does not advertise generic permissions before capability discovery", () => {
		h.harness = "kimi";
		h.approvalModes = [];
		const queryClient = renderPage();
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		expect(screen.queryByRole("button", { name: "Approval policy for the next turn" })).toBeNull();
		expect(screen.queryByText("Auto-approve")).toBeNull();
	});
});

describe("New Chat model menu", () => {
	// This computer's Claude Code defaults to Fable, so its saved bar describes its
	// Default row as Fable 5.2 beside a Fable 5.2 row of its own.
	const rememberLocalClaudeBar = () => rememberChatSettingsTemplate("claude-code", undefined, { options: [
		{ id: "model", name: "Model", category: "model", type: "select", currentValue: "default", choices: [
			{ value: "default", name: "Default (recommended)", description: "Fable 5.2" },
			{ value: "sonnet", name: "Sonnet 5.5" },
			{ value: "fable", name: "Fable 5.2" },
			{ value: "opus", name: "Opus 5.5" },
		] },
	] });
	const catalog: ChatModel[] = [
		{ id: "sonnet", displayName: "Sonnet 5.5", default: true },
		{ id: "fable", displayName: "Fable 5.2", default: false },
		{ id: "opus", displayName: "Opus 5.5", default: false },
	];

	it("lists Cloud's own models for a Cloud task, not this computer's saved Claude Code bar", () => {
		h.harness = "claude-code";
		h.isCloudProject = true;
		h.chatModels = catalog;
		h.model = "sonnet";
		rememberLocalClaudeBar();
		const queryClient = renderPage();
		// Drawn from Cloud's catalog, as the session's own bar is, not from this computer's agent.
		expect(h.workspace?.draftSettings).toEqual(expect.objectContaining({ props: { children: expect.objectContaining({
			props: expect.objectContaining({ models: catalog, configOptions: undefined }),
		}) } }));
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		expect(modelPicker.current?.models.map((model) => [model.id, model.label])).toEqual([
			["sonnet", "Sonnet 5.5"], ["fable", "Fable 5.2"], ["opus", "Opus 5.5"],
		]);
		expect(modelPicker.current?.modelId).toBe("sonnet");
		// Cloud's chat does not keep Ultracode for later messages, so a Cloud task does not offer it.
		expect(modelPicker.current?.onToggleUltracode).toBeUndefined();
	});

	it("asks for Ultracode in the opening message and keeps it on in the session's chat", async () => {
		h.harness = "claude-code";
		h.chatModels = catalog;
		h.model = "sonnet";
		h.launch.mockResolvedValue("sess-1");
		const queryClient = renderPage();
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		expect(modelPicker.current?.ultracode).toBe(false);
		act(() => modelPicker.current?.onToggleUltracode?.(true));

		await act(async () => { await h.workspace?.onSend?.("Fix the build", undefined, "cid-1"); });
		expect(h.launch).toHaveBeenCalledWith("Ultracode:\nFix the build", expect.objectContaining({ clientRequestId: "cid-1" }));
		// The brief shows what was typed; the session's chat starts with Ultracode on.
		expect(h.workspace?.localEchos).toEqual([expect.objectContaining({ text: "Fix the build" })]);
		expect(queryClient.getQueryData(["session-launch-settings", "sess-1"])).toEqual(expect.objectContaining({ ultracode: true }));
	});

	it("offers Claude Code's compaction window before the task starts", () => {
		h.harness = "claude-code";
		h.chatModels = catalog;
		h.model = "sonnet";
		const onChange = vi.fn();
		h.autoCompact = { value: "1m", beforeStart: true, onChange };
		const queryClient = renderPage();
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		expect(modelPicker.autoCompact).toEqual(expect.objectContaining({ kind: "window", value: "1m" }));
		// Nothing is running yet, so the hint does not warn of a restart.
		expect(modelPicker.autoCompact?.title).not.toContain("restarts the agent");
		modelPicker.autoCompact?.onChange("200k");
		expect(onChange).toHaveBeenCalledWith("200k");
	});

	it("keeps the model this computer's agent defaults to in a local task's menu", () => {
		h.harness = "claude-code";
		h.chatModels = catalog;
		h.model = "sonnet";
		rememberLocalClaudeBar();
		const queryClient = renderPage();
		render(<QueryClientProvider client={queryClient}>{h.workspace?.draftSettings}</QueryClientProvider>);
		// Drawn from the agent's saved controls, which a new task can start with.
		expect(h.workspace?.draftSettings).toEqual(expect.objectContaining({ props: { children: expect.objectContaining({
			props: expect.objectContaining({ configOptions: [expect.objectContaining({ id: "model", currentValue: "sonnet" })] }),
		}) } }));
		expect(modelPicker.current?.models.map((model) => [model.id, model.label])).toEqual([
			["sonnet", "Sonnet 5.5"], ["fable", "Fable 5.2"], ["opus", "Opus 5.5"],
		]);
	});

	it("keeps a project-pinned model the account's catalog lacks re-selectable after picking a listed one", () => {
		const note = "Set for this project · Codex doesn't list it for this account";
		h.chatModels = [
			{ id: "gpt-6", displayName: "GPT-6", default: true },
			{ id: "gpt-5.4-mini", displayName: "gpt-5.4-mini", default: false, hint: note },
		];
		h.model = "gpt-5.4-mini";
		const page = renderPage();
		const showBar = () => render(<QueryClientProvider client={page}>{h.workspace?.draftSettings}</QueryClientProvider>);
		showBar();
		expect(modelPicker.current?.modelId).toBe("gpt-5.4-mini");
		expect(modelPicker.current?.models.find((model) => model.id === "gpt-5.4-mini")).toEqual(expect.objectContaining({ hint: note }));
		act(() => modelPicker.current?.onPickModel?.("gpt-6"));
		expect(h.chooseTurnSettings).toHaveBeenLastCalledWith(expect.objectContaining({ model: "gpt-6" }));

		h.model = "gpt-6";
		page.refresh();
		showBar();
		expect(modelPicker.current?.modelId).toBe("gpt-6");
		expect(modelPicker.current?.models.map((model) => model.id)).toEqual(["gpt-6", "gpt-5.4-mini"]);
		act(() => modelPicker.current?.onPickModel?.("gpt-5.4-mini"));
		expect(h.chooseTurnSettings).toHaveBeenLastCalledWith(expect.objectContaining({ model: "gpt-5.4-mini" }));
	});

	it.each([
		{ harness: "agy", model: "gemini-4-neon-high", shownEffort: "high", expectedEffort: undefined },
		{ harness: "cursor", model: "claude-opus-4-7-high", shownEffort: "high", expectedEffort: undefined },
		{ harness: "codex", model: "gpt-6", shownEffort: "high", expectedEffort: "high" },
	])("switches to $harness with effort $expectedEffort when the picker reports shownEffort $shownEffort", ({ harness, model, shownEffort, expectedEffort }) => {
		const page = renderPage();
		render(<QueryClientProvider client={page}>{h.workspace?.draftSettings}</QueryClientProvider>);
		act(() => modelPicker.agentSwitch?.onPendingChange({ harness, model, shownEffort }));
		expect(h.switchAgent).toHaveBeenLastCalledWith(harness, { model, effort: expectedEffort });
	});
});

describe("NewChatPage goal and time limit", () => {
	const GOAL = "Ship the size filter";
	const NEEDS_LIMIT = "Add a time limit, or clear the goal.";
	const contract = { goal: GOAL, timeboxSeconds: 7200 };
	const goalField = () => screen.getByRole("textbox", { name: "Goal" });
	const limitField = () => screen.getByRole("combobox", { name: "Time limit" });
	const drafts = () => useNewTaskGoalStore.getState().drafts;
	const replayOf = (call = 0) => (h.launch.mock.calls[call]?.[1] as { replay: Record<string, unknown> }).replay;
	const lostAnswer = () => new TypeError("Failed to fetch");
	const refusal = () => Object.assign(new Error("goal and timeboxSeconds are not supported"), { name: "TaskCreateError", code: "INVALID_WORKER_CONTRACT" });
	const send = async () => {
		await act(async () => { await Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")).catch(() => undefined); });
	};
	const deliver = () => prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Add a filter", composerText: "Add a filter", attachments: [] });

	async function fill(user: ReturnType<typeof userEvent.setup>, limit?: string) {
		await user.click(screen.getByRole("button", { name: "Goal" }));
		await user.type(goalField(), GOAL);
		if (!limit) return;
		limitField().focus();
		await user.keyboard("{Enter}");
		await user.click(screen.getByRole("option", { name: limit }));
	}

	it("sends both with the seconds picked, and starts the next page with neither", async () => {
		const user = userEvent.setup();
		h.launch.mockResolvedValue("sess-1");
		const page = renderPage();
		expect(screen.queryByRole("textbox", { name: "Goal" })).toBeNull();
		await fill(user, "2 hours");
		await send();
		expect(replayOf()).toEqual({ ...h.replay, ...contract });
		expect(drafts()).toEqual({});
		act(() => page.remount());
		expect(screen.getByRole("button", { name: "Goal" })).toHaveAttribute("aria-expanded", "false");
	});

	it("asks for exactly today's request when the section was never opened, or was cleared again", async () => {
		const user = userEvent.setup();
		h.launch.mockResolvedValue("sess-1");
		renderPage();
		await send();
		expect(Object.keys(replayOf())).toEqual(Object.keys(h.replay));
		cleanup();

		renderPage();
		await fill(user, "1 hour");
		await user.clear(goalField());
		expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
		await send();
		expect(Object.keys(replayOf(1))).toEqual(Object.keys(h.replay));
	});

	it("keeps Send and the fallback start off while the goal has no time limit", async () => {
		const user = userEvent.setup();
		h.fallbackAction = "tui";
		writeChatComposerText(draftScope, "Add a filter");
		renderPage();
		await fill(user);
		expect(h.workspace?.composerFieldsBlocked).toBe(NEEDS_LIMIT);
		expect(screen.getByRole("button", { name: "Create as Terminal UI" })).toBeDisabled();
		await user.clear(goalField());
		expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
		expect(screen.getByRole("button", { name: "Create as Terminal UI" })).toBeEnabled();
	});

	it("repeats the saved goal and time limit when the answer was lost, even after a reload", async () => {
		useNewTaskGoalStore.getState().setDraft("local", contract);
		h.launch.mockRejectedValueOnce(lostAnswer()).mockResolvedValueOnce("sess-1");
		const page = renderPage();
		deliver();
		await send();
		expect(goalField()).toHaveValue(GOAL);
		expect(goalField()).toBeDisabled();
		expect(limitField()).toHaveTextContent("2 hours");

		// What the store holds meanwhile neither changes the retry nor holds it back.
		act(() => useNewTaskGoalStore.getState().setDraft("local", { goal: "Something else" }));
		act(() => page.remount());
		expect(goalField()).toHaveValue(GOAL);
		expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
		await send();
		expect(replayOf(1)).toMatchObject(contract);
		expect(h.launch.mock.calls[1]?.[1]).toMatchObject({ clientRequestId: "cid-1" });
		expect(drafts()).toEqual({});
	});

	it("retries a send saved before goals existed as it was", async () => {
		deliver();
		window.localStorage.setItem("ao.newTask.pendingLaunch.v1", JSON.stringify({ local: { clientMessageId: "cid-1", projectId: "proj-1", replay: h.replay, settings: {} } }));
		h.launch.mockResolvedValue("sess-1");
		renderPage();
		expect(screen.getByRole("button", { name: "Goal" })).toBeDisabled();
		await send();
		expect(replayOf()).not.toHaveProperty("goal");
		expect(replayOf()).not.toHaveProperty("timeboxSeconds");
	});

	it("brings both back, open, with a refused brief", async () => {
		const user = userEvent.setup();
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		renderPage();
		await fill(user, "4 hours");
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")).catch(() => undefined); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		// The box takes a follow-up meanwhile, which has no goal of its own.
		expect(screen.queryByRole("textbox", { name: "Goal" })).toBeNull();
		expect(screen.queryByRole("button", { name: "Goal" })).toBeNull();
		await act(async () => { refuse(refusal()); await sent; });
		expect(goalField()).toHaveValue(GOAL);
		expect(goalField()).toBeEnabled();
		expect(limitField()).toHaveTextContent("4 hours");
	});

	it("gives a failed background start's goal back with its brief, and never over another one", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null });
		useNewTaskGoalStore.getState().setDraft("local", contract);
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		const page = renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		act(() => page.remount());
		expect(screen.getByRole("button", { name: "Goal" })).toBeInTheDocument();

		act(() => useNewTaskGoalStore.getState().setDraft("local", { goal: "The next task's goal" }));
		await act(async () => {
			refuse(refusal());
			await new Promise((done) => setTimeout(done, 0));
		});
		act(() => useUiStore.getState().globalToast?.action?.run());
		expect(useUiStore.getState().globalToast?.body).toBe("Send or clear the message box, then restore this one.");
		expect(drafts()).toEqual({ local: { goal: "The next task's goal" } });

		act(() => useNewTaskGoalStore.getState().setDraft("local", undefined));
		act(() => useUiStore.getState().globalToast?.action?.run());
		expect(readChatSessionDraft(draftScope).composer.text).toBe("Add a filter");
		expect(goalField()).toHaveValue(GOAL);
		expect(limitField()).toHaveTextContent("2 hours");
	});

	it("leaves the next page's goal alone when a background start succeeds", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [] });
		useNewTaskGoalStore.getState().setDraft("local", contract);
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		renderPage();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		expect(drafts()).toEqual({});
		act(() => useNewTaskGoalStore.getState().setDraft("local", { goal: "The next task's goal" }));
		await act(async () => {
			resolve("sess-1");
			await new Promise((done) => setTimeout(done, 0));
		});
		expect(drafts()).toEqual({ local: { goal: "The next task's goal" } });
	});

	it.each([
		{ name: "Scratchpad", project: STANDALONE_WORKSPACE_ID, cloud: false },
		{ name: "Cloud", project: "cloud-1", cloud: true },
	])("keeps an unsent goal after a successful $name task", async ({ project, cloud }) => {
		useNewTaskGoalStore.getState().setDraft("local", contract);
		h.launch.mockResolvedValue("sess-1");
		const page = renderPage();
		h.isCloudProject = cloud;
		act(() => page.showProject(project));
		await send();
		expect(replayOf()).not.toHaveProperty("goal");
		expect(drafts()).toEqual({ local: contract });
		h.isCloudProject = false;
		act(() => page.remount());
		expect(goalField()).toHaveValue(GOAL);
		expect(limitField()).toHaveTextContent("2 hours");
	});

	it.each([
		{ name: "Scratchpad", project: STANDALONE_WORKSPACE_ID, cloud: false },
		{ name: "Cloud", project: "cloud-1", cloud: true },
	])("keeps an unsent goal after a $name fallback", async ({ project, cloud }) => {
		useNewTaskGoalStore.getState().setDraft("local", contract);
		h.fallbackAction = "bypass-permissions";
		h.launchFallback.mockResolvedValue("sess-1");
		writeChatComposerText(draftScope, "Add a filter");
		const page = renderPage();
		h.isCloudProject = cloud;
		act(() => page.showProject(project));
		await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" })); });
		expect(h.launchFallback).toHaveBeenCalledOnce();
		expect(h.launchFallback.mock.calls[0]).toHaveLength(4);
		expect(drafts()).toEqual({ local: contract });
	});

	it.each([
		{ name: "Scratchpad", project: STANDALONE_WORKSPACE_ID, cloud: false },
		{ name: "Cloud", project: "cloud-1", cloud: true },
	])("keeps an unsent goal when a $name task starts in the background", async ({ project, cloud }) => {
		useNewTaskGoalStore.getState().setDraft("local", contract);
		let resolve!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((done) => { resolve = done; }));
		const page = renderPage();
		h.isCloudProject = cloud;
		act(() => page.showProject(project));
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		expect(replayOf()).not.toHaveProperty("goal");
		act(() => useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })));
		await act(async () => { await sent; });
		expect(drafts()).toEqual({ local: contract });
		await act(async () => { resolve("sess-1"); });
		expect(drafts()).toEqual({ local: contract });
	});

	it("never sends a goal hidden by a switch to Cloud or to no project", async () => {
		useNewTaskGoalStore.getState().setDraft("local", { goal: GOAL });
		h.launch.mockRejectedValue(refusal());
		const page = renderPage();
		expect(h.workspace?.composerFieldsBlocked).toBe(NEEDS_LIMIT);
		const hidden = async (call: number) => {
			expect(h.workspace?.composerFields).toBeUndefined();
			expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
			await send();
			expect(replayOf(call)).not.toHaveProperty("goal");
			expect(replayOf(call)).not.toHaveProperty("timeboxSeconds");
		};
		useNewTaskGoalStore.getState().setDraft("local", contract);
		act(() => page.showProject(STANDALONE_WORKSPACE_ID));
		await hidden(0);
		act(() => page.showProject(CLOUD_STANDALONE_WORKSPACE_ID));
		await hidden(1);
		h.isCloudProject = true;
		act(() => page.showProject("cloud-1"));
		await hidden(2);
		h.isCloudProject = false;
		act(() => page.showProject("proj-1"));
		expect(goalField()).toHaveValue(GOAL);
	});

	it("is not offered on a problem report", () => {
		useNewTaskGoalStore.getState().setDraft("local", { goal: GOAL });
		render(<QueryClientProvider client={new QueryClient()}><NewChatPage projectId="proj-1" report /></QueryClientProvider>);
		expect(h.workspace?.composerFields).toBeUndefined();
		expect(h.workspace?.composerFieldsBlocked).toBeUndefined();
	});

	it("keeps unsent values for each computer, open again on return", async () => {
		const user = userEvent.setup();
		const page = renderPage();
		await fill(user, "30 minutes");
		expect(JSON.parse(window.localStorage.getItem(NEW_TASK_GOAL_KEY) ?? "{}")).toEqual({ local: { goal: GOAL, timeboxSeconds: 1800 } });
		act(() => page.remount());
		expect(goalField()).toHaveValue(GOAL);
		expect(limitField()).toHaveTextContent("30 minutes");
		// Clearing the text leaves the field open to type in.
		await user.clear(goalField());
		expect(goalField()).toHaveValue("");
	});

	it("moves to another computer only with its brief, and never over a goal waiting there", () => {
		const other = newChatDraftScope("studio");
		useUiStore.setState({ developerMode: true });
		useNewTaskGoalStore.getState().setDraft("local", contract);
		renderPage();
		const switchHost = () => {
			const tray = h.workspace?.composerTray as ReactElement<{ children: ReactElement<{ onChange: (host?: string, project?: string) => void }>[] }>;
			act(() => tray.props.children[2]!.props.onChange("studio", "proj-2"));
		};
		switchHost();
		expect(drafts()).toEqual({ local: contract });

		writeChatComposerText(draftScope, "Add a filter");
		switchHost();
		expect(readChatSessionDraft(other).composer.text).toBe("Add a filter");
		expect(drafts()).toEqual({ local: contract, studio: contract });

		// The texts join there; its own goal stays, and this computer keeps both of its own.
		writeChatComposerText(other, "Fix the sorting");
		act(() => useNewTaskGoalStore.getState().setDraft("studio", { goal: "Already waiting" }));
		switchHost();
		expect(readChatSessionDraft(other).composer.text).toBe("Fix the sorting\n\nAdd a filter");
		expect(readChatSessionDraft(draftScope).composer.text).toBe("Add a filter");
		expect(drafts()).toEqual({ local: contract, studio: { goal: "Already waiting" } });
		useUiStore.setState({ developerMode: false });
	});

	it("goes with the fallback start, and is gone once that started", async () => {
		h.fallbackAction = "tui";
		let finish!: (sessionId: string) => void;
		h.launch.mockReturnValue(new Promise<string>((resolve) => { finish = resolve; }));
		useNewTaskGoalStore.getState().setDraft("local", contract);
		writeChatComposerText(draftScope, "Add a filter");
		renderPage();
		const composer = installTerminalComposer();
		await act(async () => fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" })));
		expect(h.launch).toHaveBeenCalledWith("Add a filter", expect.objectContaining({ attachments: [], clientRequestId: expect.any(String), replay: expect.objectContaining({ ...contract, mode: "tui", branch: null }) }));
		expect(drafts()).toEqual({ local: contract });
		expect(composer.settled).not.toHaveBeenCalled();
		await act(async () => finish("sess-1"));
		await waitFor(() => expect(composer.settled).toHaveBeenCalledOnce());
		expect(drafts()).toEqual({});
		expect(readChatSessionDraft(draftScope).composer.delivery).toBeUndefined();
		expect(h.launchFallback).not.toHaveBeenCalled();
	});

	it("keeps an admitted initial Terminal 500 locked to B and its full body on Retry", async () => {
		let journal: launchRequests.TerminalLaunchRequest | undefined;
		const write = vi.spyOn(launchRequests, "writeTerminalLaunchRequest").mockImplementation(async (request) => {
			journal = JSON.parse(JSON.stringify(request));
		});
		const read = vi.spyOn(launchRequests, "readTerminalLaunchRequest").mockImplementation(async (host, owner, id) =>
			journal?.hostKey === host && journal.owner.sessionId === owner.sessionId && journal.owner.incarnation === owner.incarnation && journal.clientMessageId === id ? journal : undefined);
		const prune = vi.spyOn(launchRequests, "pruneTerminalLaunchRequests").mockResolvedValue(undefined);
		try {
			const files = [{ mimeType: "text/plain", data: btoa("original attachment") }];
			const requests: DelegateTaskBody[] = [];
			h.fallbackAction = "tui";
			h.launch.mockImplementation(async (brief: string, options: TaskLaunchOptions) => {
				const body: DelegateTaskBody = options.terminalRequest ?? {
					clientRequestId: options.clientRequestId, projectId: "proj-1", brief, mode: "tui",
					agent: "codex", model: "gpt-6", effort: "high", ...contract, attachments: files, taskPreparation: "original-preparation",
				};
				await options.beforeTerminalRequest?.(body);
				requests.push(JSON.parse(JSON.stringify(body)));
				throw Object.assign(new Error("Service unavailable"), { name: "TaskCreateError", code: "INTERNAL_ERROR", status: 500 });
			});
			useNewTaskGoalStore.getState().setDraft("local", contract);
			writeChatComposerText(draftScope, "Add a size filter");
			const page = renderPage();
			const composer = installTerminalComposer(() => files);
			await act(async () => {
				fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" }));
				await composer.submit.mock.results[0]!.value;
			});
			expect(requests).toHaveLength(1);
			const id = requests[0]!.clientRequestId;
			expect(id).toEqual(expect.any(String));
			expect(journal?.body).toEqual(requests[0]);
			expect(readChatSessionDraft(draftScope).composer.delivery).toMatchObject({ clientMessageId: id, state: "dispatching" });
			expect(goalField()).toBeDisabled();
			expect(limitField()).toBeDisabled();
			expect(drafts()).toEqual({ local: contract });
			await act(async () => { await composer.submit(); });
			expect(requests).toHaveLength(2);
			expect(requests[1]!.clientRequestId).toBe(id);
			expect(requests[1]).toEqual(requests[0]);
			expect(journal?.body).toEqual(requests[0]);
			expect(readChatSessionDraft(draftScope).composer.delivery?.clientMessageId).toBe(id);
			expect(composer.settled).not.toHaveBeenCalled();
			expect(h.launchFallback).not.toHaveBeenCalled();

			const index = window.localStorage.getItem("ao.newTask.pendingLaunch.v1");
			expect(JSON.parse(index!).local).toMatchObject({ clientMessageId: id, terminal: 1 });
			const delivery = readChatSessionDraft(draftScope).composer.delivery;
			h.fallbackAction = undefined;
			h.status = undefined;
			page.refresh();
			expect(screen.queryByRole("alert")).toBeNull();
			const reads = read.mock.calls.length;
			read.mockRejectedValueOnce(new AoError("TERMINAL_REQUEST_SAVED_INVALID", "Invalid saved Terminal request"));
			await act(async () => { await composer.submit(); });
			expect(read).toHaveBeenCalledTimes(reads + 1);
			expect(window.localStorage.getItem("ao.newTask.pendingLaunch.v1")).toBe(index);
			expect(readChatSessionDraft(draftScope).composer.delivery).toEqual(delivery);
			expect(journal?.body).toEqual(requests[0]);
			expect(requests).toHaveLength(2);
			expect(h.launch).toHaveBeenCalledTimes(2);
			expect(goalField()).toBeDisabled();
			expect(limitField()).toBeDisabled();
			expect(screen.queryByRole("alert")).toBeNull();
		} finally {
			write.mockRestore();
			read.mockRestore();
			prune.mockRestore();
		}
	});
});

describe("NewChatPage and a swarm", () => {
	const swarmRow = () => h.swarm?.menuItem;
	const send = async () => {
		await act(async () => { await h.workspace!.onSend!("Add a print view", undefined, "cid-1"); });
	};
	const toggleSwarm = async (user: ReturnType<typeof userEvent.setup>) => {
		await user.click(await screen.findByRole("button", { name: "Add" }));
		await user.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
	};

	it("hands its message box Start swarm, with no button elsewhere", async () => {
		h.swarmRoutes = true;
		renderPage();

		await waitFor(() => expect(swarmRow()).toBeTruthy());
		expect(h.swarm!.draftSessionId).toBe(h.workspace!.uiSessionId);
		expect(screen.queryByRole("button", { name: /swarm/i })).toBeNull();
	});

	it("starts a worker row with the agent the page has chosen", async () => {
		h.swarmRoutes = true;
		h.harness = "claude-code";
		const user = userEvent.setup();
		renderPage();

		await toggleSwarm(user);
		await user.click(screen.getByRole("button", { name: "Add worker" }));

		expect(screen.getByRole("button", { name: "Worker 1 agent" })).toHaveTextContent("Claude Code");
	});

	it("takes the Goal row out of the box while Swarm is on, keeping what was typed", async () => {
		h.swarmRoutes = true;
		const user = userEvent.setup();
		renderPage();
		await user.click(screen.getByRole("button", { name: "Goal" }));
		await user.type(screen.getByRole("textbox", { name: "Goal" }), "Ship the report");

		await toggleSwarm(user);

		expect(h.swarm!.on).toBe(true);
		expect(screen.queryByRole("textbox", { name: "Goal" })).toBeNull();
		expect(screen.queryByRole("button", { name: "Goal" })).toBeNull();

		act(() => h.swarm!.turnOff());

		expect(screen.getByRole("textbox", { name: "Goal" })).toHaveValue("Ship the report");
	});

	it("says the computer is not connected, and holds the swarm until it is", async () => {
		h.swarmRoutes = true;
		renderPage("box-a");

		expect(h.workspace!.offlineReason).toBe("Can't reach this host. Check that it is on and that its address is right.");
		await waitFor(() => expect(swarmRow()).toBeTruthy());
		expect(h.swarm!.blocked).toBe(true);
	});

	it("treats no other held start as a lost connection", async () => {
		h.swarmRoutes = true;
		h.canSubmit = false;
		h.remoteLoadError = "No agent is ready.";
		renderPage();

		expect(h.workspace!.composerFieldsBlocked).toBe("No agent is ready.");
		expect(h.workspace!.offlineReason).toBeUndefined();
		await waitFor(() => expect(swarmRow()).toBeTruthy());
		expect(h.swarm!.blocked).toBe(false);
	});

	it("offers no swarm for a Cloud project", () => {
		h.swarmRoutes = true;
		h.isCloudProject = true;
		renderPage();

		expect(swarmRow()).toBeFalsy();
		expect(screen.queryByRole("button", { name: /swarm/i })).toBeNull();
	});

	it("keeps the writing box in place with an unanswered request, for its project only", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1": { projectId: "proj-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: "Add a print view", draftText: "Add a print view", workers: [], boxFiles: [], files: [], createdAt: new Date().toISOString() } },
		});
		const page = renderPage();

		expect(screen.getByRole("button", { name: "Goal" }).closest(".hidden")).toBeNull();
		expect(screen.getByTestId("unsent-message-strip")).toHaveTextContent("Add a print view");
		act(() => page.showProject("proj-2"));

		expect(screen.queryByTestId("unsent-message-strip")).toBeNull();
	});

	it("sends a plain task exactly as before with Start swarm on offer", async () => {
		h.launch.mockResolvedValue("sess-1");
		renderPage();
		await send();
		const before = h.launch.mock.calls[0];
		cleanup();
		h.launch.mockClear();
		window.localStorage.clear();

		h.swarmRoutes = true;
		renderPage();
		await waitFor(() => expect(swarmRow()).toBeTruthy());
		await send();

		expect(h.launch.mock.calls[0]).toEqual([before![0], { ...before![1], beforeRequest: expect.any(Function) }]);
		expect(useSwarmStore.getState().requests).toEqual({});
	});
});

describe("New task for a manager", () => {
	const manager = (id: string, title: string) => ({ id, title, status: "working", prs: [] });
	const chip = () => screen.queryByRole("button", { name: /Clear manager$/ });
	const show = (props: Partial<Parameters<typeof NewChatPage>[0]> = {}, prepare?: (client: QueryClient) => void) => {
		const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		prepare?.(queryClient);
		let mount = 0;
		const page = (more: typeof props) => <QueryClientProvider client={queryClient}><NewChatPage key={mount} projectId="proj-1" managerId="release" {...props} {...more} /></QueryClientProvider>;
		const { rerender } = render(page({}));
		return { change: (more: typeof props) => rerender(page(more)), remount: (more: typeof props = {}) => { mount += 1; rerender(page(more)); } };
	};
	const closedSentence = "Checkout release is closed. Clear the manager to start this task without one.";
	const send = async (files?: FileAttachmentPayload[]) => {
		let outcome: unknown;
		await act(async () => { outcome = await Promise.resolve(h.workspace!.onSend!("Add a filter", files, "cid-1")).catch((error: unknown) => error); });
		return outcome;
	};
	const deliver = () => prepareChatComposerDelivery(draftScope, { kind: "send", clientMessageId: "cid-1", requestText: "Add a filter", composerText: "Add a filter", attachments: [] });
	const replayOf = (call = 0) => (h.launch.mock.calls[call]?.[1] as TaskLaunchOptions).replay;

	beforeEach(() => {
		h.showTray = true;
		h.workspaces = [
			{ id: "proj-1", name: "Storefront", kind: "project", sessions: [manager("release", "Checkout release")] },
			{ id: "proj-2", name: "Docs", kind: "project", sessions: [manager("release", "Somebody else")] },
		];
	});

	it("names the manager, sends it, and lets go of it on Clear manager", async () => {
		h.launch.mockResolvedValue("sess-1");
		const page = show();
		expect(chip()).toHaveAccessibleName("Manager: Checkout release. Clear manager");
		expect(chip()).toHaveTextContent("Manager:Checkout release");
		await userEvent.click(chip()!);
		expect(h.navigate).toHaveBeenLastCalledWith({ to: "/new", search: { project: "proj-1", host: undefined }, replace: true });
		page.change({ managerId: undefined });
		expect(chip()).toBeNull();
		page.change({});
		await send();
		expect(replayOf()).toMatchObject({ managerSessionId: "release" });
	});

	it("names a manager on another computer, and one it does not know by its ID", () => {
		h.remoteWorkspaces = [{ id: "proj-1", name: "Storefront", kind: "project", hostId: "box", sessions: [manager("release", "Bakery release")] }];
		const page = show({ hostId: "box" });
		expect(chip()).toHaveAccessibleName("Manager: Bakery release. Clear manager");
		page.change({ managerId: "gone" });
		expect(chip()).toHaveAccessibleName("Manager: gone. Clear manager");
	});

	it("keeps the manager when the same project is picked, and lets go of it for another", async () => {
		show();
		const pick = async (name: string) => {
			await userEvent.click(screen.getByRole("button", { name: "Project: Storefront" }));
			await userEvent.click(await screen.findByRole("menuitem", { name }));
		};
		await pick("Storefront");
		expect(h.navigate.mock.lastCall?.[0].search).toEqual({ project: "proj-1", host: undefined, manager: "release" });
		await pick("Docs");
		expect(h.navigate.mock.lastCall?.[0].search).toEqual({ project: "proj-2", host: undefined });
	});

	it("keeps the manager, files, goal and picks when it closed meanwhile, and says why", async () => {
		h.launch.mockRejectedValueOnce(Object.assign(new Error(closedSentence), { name: "TaskCreateError", code: "MANAGER_CLOSED" })).mockResolvedValueOnce("sess-1");
		useNewTaskGoalStore.getState().setDraft("local", { goal: "Finish the report", timeboxSeconds: 7200 });
		const files = [{ mimeType: "text/plain", data: btoa("notes") }];
		const page = show();
		// The composer puts the text and files back for this answer.
		expect(await send(files)).toMatchObject({ code: "TASK_CREATE_FAILED", message: closedSentence });
		expect(chip()).toBeEnabled();
		expect(screen.getByRole("textbox", { name: "Goal" })).toHaveValue("Finish the report");
		expect(h.switchAgent).not.toHaveBeenCalled();
		expect(h.chooseTurnSettings).not.toHaveBeenCalled();
		expect(JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}")).toEqual({});

		page.change({ managerId: undefined });
		await send(files);
		expect(replayOf(1)).toMatchObject({ goal: "Finish the report", timeboxSeconds: 7200 });
		expect(replayOf(1)).not.toHaveProperty("managerSessionId");
	});

	it("tells the start what the chip calls the manager", () => {
		const long = `The "print" & <export> ${"team ".repeat(12)}`.trim();
		h.workspaces = [{ id: "proj-1", name: "Storefront", kind: "project", sessions: [manager("release", long)] }];
		show();
		expect(chip()).toHaveAccessibleName(`Manager: ${long}. Clear manager`);
		expect(h.managerTitle?.("release")).toBe(long);
		expect(h.managerTitle?.("gone")).toBe("gone");
	});

	it("repeats a send whose answer was lost for the same manager, even after a reload elsewhere", async () => {
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValueOnce("sess-1");
		const page = show();
		deliver();
		await send();
		expect(chip()).toBeNull();
		expect(screen.getByText("Manager: Checkout release")).toBeInTheDocument();

		act(() => page.remount({ projectId: "proj-2", managerId: undefined }));
		expect(h.navigate.mock.lastCall?.[0].search).toMatchObject({ project: "proj-1", manager: "release" });
		act(() => page.remount({ managerId: undefined }));
		expect(screen.getByText("Manager: Checkout release")).toBeInTheDocument();
		await send();
		expect(replayOf(1)).toMatchObject({ managerSessionId: "release" });
	});

	it("adds no manager to a saved send that had none", async () => {
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValueOnce("sess-1");
		const page = show({ managerId: undefined });
		deliver();
		await send();
		act(() => page.remount({ managerId: "release" }));
		expect(screen.queryByText(/^Manager:/)).toBeNull();
		await send();
		expect(replayOf(1)).not.toHaveProperty("managerSessionId");
	});

	describe("with a sidebar folder", () => {
		const withFolders = (client: QueryClient) => {
			client.setQueryData(["settings"], { orchestratorMode: "v2" });
			client.setQueryData(sessionFoldersQueryKey(), { "proj-1": [] });
		};
		const folder = (name: string) => screen.getByRole("button", { name: `Folder: ${name}` });
		const nameFolder = async (name: string) => {
			await userEvent.click(folder("No folder"));
			await userEvent.click(await screen.findByRole("menuitem", { name: "New folder" }));
			const field = await screen.findByRole("textbox", { name: "Folder name" });
			fireEvent.change(field, { target: { value: name } });
			fireEvent.keyDown(field, { key: "Enter" });
		};

		it("asks for both, and keeps both with the text and files when the manager has closed", async () => {
			h.launch.mockRejectedValueOnce(Object.assign(new Error(closedSentence), { name: "TaskCreateError", code: "MANAGER_CLOSED" })).mockResolvedValueOnce("sess-1");
			const files = [{ mimeType: "text/plain", data: btoa("notes") }];
			const page = show({}, withFolders);
			await nameFolder("Launch week");
			expect(await send(files)).toMatchObject({ code: "TASK_CREATE_FAILED", message: closedSentence });
			expect(h.launch.mock.lastCall?.[1]).toMatchObject({ folder: "Launch week", attachments: files, replay: { folder: "Launch week", managerSessionId: "release" } });
			expect(chip()).toBeEnabled();
			expect(folder("Launch week")).toBeEnabled();

			page.change({ managerId: undefined });
			await send(files);
			expect(h.launch.mock.lastCall?.[1]).toMatchObject({ folder: "Launch week", replay: { folder: "Launch week" } });
			expect(replayOf(1)).not.toHaveProperty("managerSessionId");
		});

		it("returns a parked message with its named folder after reopening on Home", async () => {
			h.outcome = { kind: "undecided" };
			h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValueOnce("sess-1");
			const page = show({}, withFolders);
			await nameFolder("Launch week");
			expect(folder("Launch week")).toBeEnabled();
			writeChatComposerText(draftScope, "Add a filter");
			await act(async () => { await installTerminalComposer().submit(); });
			await waitFor(() => expect(readChatSessionDraft(draftScope).unsent).toBeDefined());

			h.outcome = { kind: "none" };
			page.remount({ home: true });
			await waitFor(() => expect(folder("Launch week")).toBeEnabled());
			await send();
			expect(replayOf(1)).toMatchObject({ folder: "Launch week", managerSessionId: "release" });
		});

		it.each(["cleared", "deleted"])("reopens without a folder when the suggested folder was %s", async (action) => {
			const id = "fld_0123456789ab";
			const page = renderPage();
			withFolders(page);
			page.setQueryData(sessionFoldersQueryKey(), { "proj-1": [{ id, name: "Triage", sessionKeys: ["release"] }] });
			act(() => useUiStore.setState({ lastOpenSessionKey: "release" }));
			try {
				await waitFor(() => expect(folder("Triage")).toBeEnabled());
				if (action === "cleared") {
					await userEvent.click(folder("Triage"));
					await userEvent.click(await screen.findByRole("menuitem", { name: "No folder" }));
				}
				h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValueOnce("sess-1");
				writeChatComposerText(draftScope, "Add a filter");
				await act(async () => { await installTerminalComposer().submit(); });
				expect(replayOf()?.folder).toBe(action === "cleared" ? undefined : id);

				if (action === "deleted") withFolders(page);
				h.outcome = { kind: "none" };
				page.remount();
				await waitFor(() => expect(readChatSessionDraft(draftScope).composer.text).toBe("Add a filter"));
				expect.soft(screen.getByRole("button", { name: /^Folder: / })).toHaveAccessibleName("Folder: No folder");
				await send();
				expect(replayOf(1)).not.toHaveProperty("folder");
			} finally {
				act(() => useUiStore.setState({ lastOpenSessionKey: null }));
			}
		});

		it("asks for both in a Terminal start", async () => {
			h.fallbackAction = "tui";
			h.launch.mockResolvedValue("sess-1");
			writeChatComposerText(draftScope, "Add a filter");
			show({}, withFolders);
			await nameFolder("Launch week");
			const composer = installTerminalComposer();
			fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" }));
			await waitFor(() => expect(composer.settled).toHaveBeenCalledOnce());
			expect(h.launch.mock.lastCall?.[1]).toMatchObject({ folder: "Launch week", replay: { folder: "Launch week", managerSessionId: "release", mode: "tui" } });
		});
	});

	it("lets go of the manager for a project of a saved computer", async () => {
		publishSavedRemoteHosts([{ hostId: "box", label: "Build Mac", status: "connected" }]);
		h.remoteWorkspaces = [{ id: "proj-1", name: "Storefront on the Mac", kind: "project", hostId: "box", sessions: [manager("release", "Somebody else")] }];
		show();
		await userEvent.click(screen.getByRole("button", { name: "Project: Storefront" }));
		await userEvent.click(await screen.findByRole("menuitem", { name: /^Storefront on the Mac/ }));
		expect(h.navigate.mock.lastCall?.[0].search).toEqual({ project: "proj-1", host: "box" });
		publishSavedRemoteHosts([]);
	});

	describe("after a send whose answer was lost", () => {
		const closed = () => Object.assign(new Error(closedSentence), { name: "TaskCreateError", code: "MANAGER_CLOSED" });
		const box = () => readChatSessionDraft(draftScope).composer;
		const asked = async (kind: LaunchOutcome["kind"], page: ReturnType<typeof show>, props: Parameters<typeof show>[0]) => {
			h.navigate.mockClear();
			h.outcome = { kind } as LaunchOutcome;
			page.remount(props);
			await waitFor(() => expect(box().text).toBe("Add a filter"));
		};
		const submit = () => act(async () => { await installTerminalComposer().submit(); });
		/** Loses the answer while the service says `kind` about it. */
		const lose = async (kind: LaunchOutcome["kind"], props: Parameters<typeof show>[0] = {}) => {
			h.outcome = { kind } as LaunchOutcome;
			h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
			const page = show(props);
			writeChatComposerText(draftScope, "Add a filter");
			await submit();
			return page;
		};

		it.each(["none", "starting", "failed"] as const)("brings the manager back with the text when the page was opened again without it: %s", async (kind) => {
			await asked(kind, await lose("unknown"), { managerId: undefined });
			expect(h.navigate).toHaveBeenCalledExactlyOnceWith({ to: "/new", search: { project: "proj-1", host: undefined, manager: "release" }, replace: true });
		});

		it("does so on Home too", async () => {
			await asked("none", await lose("unknown"), { managerId: undefined, home: true });
			expect(h.navigate).toHaveBeenCalledExactlyOnceWith({ to: "/", search: { project: "proj-1", host: undefined, manager: "release" }, replace: true });
		});

		it.each([
			["the manager it was sent for", "release", "search"],
			["no manager, as it was sent", undefined, "release"],
		])("takes the text back to %s, whatever the page was opened for since", async (_, sentFor, openedFor) => {
			await asked("none", await lose("unknown", { managerId: sentFor }), { managerId: openedFor });
			expect(h.navigate).toHaveBeenCalledOnce();
			expect(h.navigate.mock.lastCall?.[0].search.manager).toBe(sentFor);
		});

		it.each([
			["comes back with it when the page has none", { managerId: undefined }, "release"],
			["yields to one picked since", { managerId: "search" }, undefined],
			["stays away from another project", { managerId: undefined, projectId: "proj-2" }, undefined],
		] as const)("the manager of a text that waited above the box %s", async (_, props, manager) => {
			const page = await lose("undecided");
			await waitFor(() => expect(readChatSessionDraft(draftScope).unsent).toBeDefined());
			await asked("none", page, props);
			expect(h.navigate.mock.calls.map(([to]) => to.search.manager)).toEqual(manager ? [manager] : []);
		});

		it("sends the manager the page shows, under the same request id, also when it was changed", async () => {
			const page = await lose("none");
			await waitFor(() => expect(box().text).toBe("Add a filter"));
			expect(chip()).toHaveAccessibleName("Manager: Checkout release. Clear manager");
			h.launch.mockResolvedValue("sess-1");
			page.change({ managerId: undefined });
			expect(chip()).toBeNull();
			await submit();
			expect(replayOf(1)).not.toHaveProperty("managerSessionId");
			expect(h.launch.mock.calls[1]![1].clientRequestId).toBe(h.launch.mock.calls[0]![1].clientRequestId);
		});

		it("says why and keeps text and manager when the manager has closed by the next Send", async () => {
			await lose("none");
			await waitFor(() => expect(box().text).toBe("Add a filter"));
			h.launch.mockRejectedValueOnce(closed());
			await submit();
			expect(replayOf(1)).toMatchObject({ managerSessionId: "release" });
			expect(box()).toMatchObject({ text: "Add a filter" });
			expect(box().delivery).toBeUndefined();
			expect(chip()).toBeEnabled();
		});

		it("names a task that had started, with Open", async () => {
			h.outcome = { kind: "started", task: { session: { id: "sess-1", projectId: "proj-1", title: "Filter for the list" } } };
			h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
			show();
			writeChatComposerText(draftScope, "Add a filter");
			await submit();
			expect(await screen.findByText("Filter for the list")).toBeInTheDocument();
			expect(box().text).toBe("");
			fireEvent.click(screen.getByRole("button", { name: "Open" }));
			expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: { projectId: "proj-1", sessionId: "sess-1" } }));
		});
	});

	it("gives a failed background start its manager back", async () => {
		useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [], globalToast: null, newTaskRequest: null });
		let refuse!: (error: unknown) => void;
		h.launch.mockReturnValue(new Promise<string>((_, fail) => { refuse = fail; }));
		show();
		let sent!: Promise<unknown>;
		act(() => { sent = Promise.resolve(h.workspace?.onSend?.("Add a filter", undefined, "cid-1")); });
		await waitFor(() => expect(h.launch).toHaveBeenCalled());
		act(() => { useUiStore.setState((state) => ({ newChatResetNonce: state.newChatResetNonce + 1 })); });
		await act(async () => { await sent; });
		await act(async () => {
			refuse(Object.assign(new Error(closedSentence), { name: "TaskCreateError", code: "MANAGER_CLOSED" }));
			await new Promise((done) => setTimeout(done, 0));
		});
		expect(useUiStore.getState().globalToast?.body).toBe(closedSentence);
		act(() => useUiStore.getState().globalToast?.action?.run());
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "proj-1", managerId: "release" });
	});

	it.each([false, true])("hides the manager and fallback while Swarm is on (error action: %s)", async (withAction) => {
		h.swarmRoutes = true;
		h.fallbackAction = "tui";
		h.error = "Chat is unavailable";
		if (withAction) h.errorAction = { label: "Update agent", onClick: vi.fn() };
		const fallback = () => screen.queryByRole("button", { name: "Create as Terminal UI" });
		show();
		expect(fallback()).toBeEnabled();
		await userEvent.click(await screen.findByRole("button", { name: "Add" }));
		await userEvent.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
		expect(h.swarm!.on).toBe(true);
		expect(chip()).toBeNull();
		expect(fallback()).toBeNull();
		act(() => h.swarm!.turnOff());
		expect(chip()).toBeInTheDocument();
		expect(fallback()).toBeEnabled();
	});

	describe("a fallback start that failed", () => {
		const reason = () => screen.queryByText("The agent could not be started");
		const fallback = () => screen.queryByRole("button", { name: "Create as Terminal UI" });
		const action = () => screen.queryByRole("button", { name: "Update agent" });
		const failFallback = async () => {
			h.swarmRoutes = true;
			h.fallbackAction = "bypass-permissions";
			h.launchFallback.mockImplementation(async () => {
				h.error = "The agent could not be started";
				throw new Error(h.error);
			});
			writeChatComposerText(draftScope, "Add a filter");
			show();
			await userEvent.click(fallback()!);
			expect(reason()).toBeInTheDocument();
			await userEvent.click(await screen.findByRole("button", { name: "Add" }));
			await userEvent.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
			expect(h.swarm!.on).toBe(true);
		};

		it.each([false, true])("shows its reason only while Swarm is off (error action: %s)", async (withAction) => {
			if (withAction) h.errorAction = { label: "Update agent", onClick: vi.fn() };
			await failFallback();
			expect(reason()).toBeNull();
			expect(action()).toBeNull();
			act(() => h.swarm!.turnOff());
			expect(reason()).toBeInTheDocument();
			expect(Boolean(action())).toBe(withAction);
		});

		it("does not bring its reason back once a swarm took the text", async () => {
			vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("Failed to fetch"); }));
			try {
				await failFallback();
				h.workspace!.composerRef!.current = {
					focus: vi.fn(), isEmpty: () => false, setDraft: vi.fn(), takeDraft: () => undefined,
					takeSent: () => { writeChatComposerText(draftScope, ""); return []; },
				};
				await act(async () => { h.swarm!.send(); });
				await waitFor(() => expect(h.swarm!.on).toBe(false));
				expect(reason()).toBeNull();
				expect(fallback()).toBeNull();
			} finally {
				vi.unstubAllGlobals();
			}
		});
	});

	it("has no manager in Cloud or in a problem report", () => {
		const page = show({ report: true });
		expect(chip()).toBeNull();
		h.isCloudProject = true;
		page.change({ report: false });
		expect(chip()).toBeNull();
	});
});

describe("NewChatPage after a send whose answer was lost", () => {
	const goal = { goal: "Ship the size filter", timeboxSeconds: 3600 };
	const task = { session: { id: "sess-1", projectId: "proj-1", title: "Size filter for the product list" } };
	const goalNow = () => useNewTaskGoalStore.getState().drafts.local;
	const saved = () => readChatSessionDraft(draftScope);
	const savedLaunch = () => JSON.parse(window.localStorage.getItem("ao.newTask.pendingLaunch.v1") ?? "{}").local;

	/** Sends a task with a goal and loses the answer, as the message box does it. */
	const loseAnswer = async () => {
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
		useNewTaskGoalStore.getState().setDraft("local", goal);
		renderPage();
		writeChatComposerText(draftScope, "Add a size filter");
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		return h.launch.mock.calls[0]![1].clientRequestId as string;
	};

	it("says that the task started and frees the box", async () => {
		h.outcome = { kind: "started", task };
		await loseAnswer();
		expect(await screen.findByText("Already started")).toBeInTheDocument();
		expect(saved().composer).toMatchObject({ text: "", attachments: [] });
		expect(saved().composer.delivery).toBeUndefined();
		expect(goalNow()).toBeUndefined();
		expect(savedLaunch()).toBeUndefined();
		fireEvent.click(screen.getByRole("button", { name: "Open" }));
		expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: { projectId: "proj-1", sessionId: "sess-1" } }));
	});

	it("puts a task that never started back in the box, and its next send keeps the request id", async () => {
		h.outcome = { kind: "none" };
		const id = await loseAnswer();
		await waitFor(() => expect(saved().composer).toMatchObject({ text: "Add a size filter", requestId: id }));
		expect(await screen.findByRole("alert")).toHaveTextContent("Unable to start task");
		expect(saved().composer.delivery).toBeUndefined();
		expect(goalNow()).toEqual(goal);
		expect(savedLaunch()).toBeUndefined();
	});

	it("gives the text of a start that failed a new request id, since the old one is used up", async () => {
		h.outcome = { kind: "failed" };
		await loseAnswer();
		await waitFor(() => expect(saved().composer.text).toBe("Add a size filter"));
		expect(saved().composer.requestId).toBeUndefined();
		expect(await screen.findByRole("alert")).toHaveTextContent("Unable to start task");
	});

	it("puts a Cloud send back whatever this computer's service says, and Send repeats the same request", async () => {
		h.isCloudProject = true;
		h.outcome = { kind: "unknown" };
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValue("sess-1");
		renderPage();
		writeChatComposerText(draftScope, "Add a size filter");
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		await waitFor(() => expect(saved().composer).toMatchObject({ text: "Add a size filter" }));
		expect(saved().composer.delivery).toBeUndefined();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(h.launch).toHaveBeenCalledTimes(1);

		await act(async () => { await composer.submit(); });
		expect(h.launch).toHaveBeenCalledTimes(2);
		expect(h.launch.mock.calls[1]![1].clientRequestId).toBe(h.launch.mock.calls[0]![1].clientRequestId);
	});

	it("sends a Cloud text edited after it came back as a new request", async () => {
		h.isCloudProject = true;
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValue("sess-1");
		renderPage();
		writeChatComposerText(draftScope, "Add a size filter");
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		await waitFor(() => expect(saved().composer.text).toBe("Add a size filter"));
		writeChatComposerText(draftScope, "Add a size filter, edited");
		await act(async () => { await composer.submit(); });
		expect(h.launch).toHaveBeenCalledTimes(2);
		expect(h.launch.mock.calls[1]![0]).toBe("Add a size filter, edited");
		expect(h.launch.mock.calls[1]![1].clientRequestId).not.toBe(h.launch.mock.calls[0]![1].clientRequestId);
	});

	it("puts the text of a task that is still starting back at once, and a refused edit of it too", async () => {
		h.outcome = { kind: "starting" };
		const id = await loseAnswer();
		await waitFor(() => expect(saved().composer).toMatchObject({ text: "Add a size filter", requestId: id }));
		expect(saved().unsent).toBeUndefined();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();

		h.launch.mockRejectedValueOnce(Object.assign(new Error("clientRequestId was already used"), { code: "CLIENT_REQUEST_CONFLICT", status: 409 }));
		writeChatComposerText(draftScope, "Add a size filter, edited");
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		await waitFor(() => expect(saved().composer).toMatchObject({ text: "Add a size filter, edited", requestId: id }));
		expect(saved().composer.delivery).toBeUndefined();
		expect(screen.queryByText("Already started")).not.toBeInTheDocument();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("takes the reason away when the next send under the same id may still be starting", async () => {
		h.outcome = { kind: "none" };
		await loseAnswer();
		expect(await screen.findByRole("alert")).toHaveTextContent("Unable to start task");

		h.outcome = { kind: "starting" };
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		await waitFor(() => expect(saved().composer.text).toBe("Add a size filter"));
		expect(saved().composer.delivery).toBeUndefined();
		expect(h.launch).toHaveBeenCalledTimes(2);
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("keeps an edited text whose answer is lost too, since the task may have started from the first one", async () => {
		h.outcome = { kind: "none" };
		await loseAnswer();
		await waitFor(() => expect(saved().composer.text).toBe("Add a size filter"));

		h.outcome = { kind: "started", task };
		h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
		writeChatComposerText(draftScope, "Add a size filter, edited");
		const composer = installTerminalComposer();
		await act(async () => { await composer.submit(); });
		expect(await screen.findByText("Already started")).toBeInTheDocument();
		expect(saved().composer.text).toBe("Add a size filter, edited");
		expect(saved().composer.requestId).toBeUndefined();
		expect(goalNow()).toEqual(goal);
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("waits for a file that is still loading before it touches the box", async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		try {
			h.outcome = { kind: "none" };
			h.launch.mockRejectedValueOnce(new TypeError("Failed to fetch"));
			renderPage();
			writeChatComposerText(draftScope, "Add a size filter");
			const composer = installTerminalComposer();
			let loading = true;
			h.workspace!.composerRef!.current!.hasPendingAttachments = () => loading;
			await act(async () => { await composer.submit(); });
			await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
			expect(saved().composer).toMatchObject({ text: "", delivery: { state: "dispatching" } });
			loading = false;
			await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
			expect(saved().composer.text).toBe("Add a size filter");
			expect(saved().composer.delivery).toBeUndefined();
		} finally {
			vi.useRealTimers();
		}
	});

	it.each([
		{ kind: "none", says: ["Unable to start task"] },
		{ kind: "starting", says: [] },
		{ kind: "unknown", says: [] },
	] as const)("sets the text aside while the service cannot be asked, then puts it above what was typed since: $kind", async ({ kind, says }) => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		try {
			h.outcome = { kind: "undecided" };
			const id = await loseAnswer();
			await waitFor(() => expect(saved().unsent).toMatchObject({ clientMessageId: id, draft: { text: "Add a size filter" } }));
			expect(saved().composer).toMatchObject({ text: "" });
			expect(goalNow()).toBeUndefined();
			expect(h.workspace!.busy).toBe(false);
			writeChatComposerText(draftScope, "Fix the header");
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();
			h.outcome = { kind };
			await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
			expect(saved().unsent).toBeUndefined();
			expect(saved().composer).toMatchObject({ text: "Add a size filter\n\nFix the header", requestId: id });
			expect(goalNow()).toEqual(goal);
			expect(screen.queryAllByRole("alert").map((line) => line.textContent)).toEqual(says);
		} finally {
			vi.useRealTimers();
		}
	});

	it("keeps the text of a send whose request id already started a task, and says so", async () => {
		h.launch.mockRejectedValue(Object.assign(new Error("clientRequestId was already used"), { code: "CLIENT_REQUEST_CONFLICT", status: 409 }));
		h.outcome = { kind: "started", task };
		renderPage();
		let refusal: unknown;
		await act(async () => {
			refusal = await Promise.resolve(h.workspace?.onSend?.("Add a size filter, edited", undefined, "cid-1")).catch((error: unknown) => error);
		});
		// The box gives the text back on this code and shows no error of its own.
		expect(refusal).toMatchObject({ code: "TASK_ALREADY_STARTED" });
		expect(screen.getByText("Already started")).toBeInTheDocument();
		expect(screen.getByText(task.session.title)).toBeInTheDocument();
	});

	it("does not call a start that failed a started one when its request id is refused", async () => {
		h.launch.mockRejectedValue(Object.assign(new Error("clientRequestId was already used"), { code: "CLIENT_REQUEST_CONFLICT", status: 409 }));
		h.outcome = { kind: "failed" };
		renderPage();
		let refusal: unknown;
		await act(async () => {
			refusal = await Promise.resolve(h.workspace?.onSend?.("Add a size filter, edited", undefined, "cid-1")).catch((error: unknown) => error);
		});
		expect(refusal).toMatchObject({ code: "TASK_CREATE_FAILED", message: "Unable to start task" });
		expect(screen.queryByText("Already started")).not.toBeInTheDocument();
	});

	describe("when the first try was a Terminal start", () => {
		let stubs: { mockRestore: () => void }[] = [];
		beforeEach(() => {
			stubs = [
				vi.spyOn(launchRequests, "writeTerminalLaunchRequest").mockResolvedValue(undefined),
				vi.spyOn(launchRequests, "readTerminalLaunchRequest").mockResolvedValue(undefined),
				vi.spyOn(launchRequests, "pruneTerminalLaunchRequests").mockResolvedValue(undefined),
			];
		});
		afterEach(() => stubs.forEach((stub) => stub.mockRestore()));

		/** Starts the task as a Terminal. Every answer is lost, after the page was told what goes out. */
		const startTerminal = async () => {
			h.launch.mockImplementation(async (brief: string, options: TaskLaunchOptions) => {
				// The real request leaves an empty branch out, and a null one here would count as a change.
				const { branch, ...replay } = options.replay!;
				const body = { clientRequestId: options.clientRequestId, projectId: "proj-1", brief, ...replay, ...(branch ? { branch } : {}) } as DelegateTaskBody;
				await options.beforeTerminalRequest?.(body);
				options.beforeRequest?.(body);
				throw new TypeError("Failed to fetch");
			});
			h.fallbackAction = "tui";
			useNewTaskGoalStore.getState().setDraft("local", goal);
			writeChatComposerText(draftScope, "Add a size filter");
			renderPage();
			const composer = installTerminalComposer();
			await act(async () => {
				fireEvent.click(screen.getByRole("button", { name: "Create as Terminal UI" }));
				await composer.submit.mock.results[0]!.value;
			});
			return composer;
		};

		it.each([
			{ what: "keeps the text and the new goal", next: { ...goal, goal: "Ship the colour filter" }, text: "Add a size filter" },
			{ what: "frees the box when nothing changed", next: undefined, text: "" },
		])("$what once a plain send is lost too and the task started", async ({ next, text }) => {
			h.outcome = { kind: "starting" };
			const composer = await startTerminal();
			const id = h.launch.mock.calls[0]![1].clientRequestId as string;
			await waitFor(() => expect(saved().composer).toMatchObject({ text: "Add a size filter", requestId: id }));
			expect(goalNow()).toEqual(goal);

			h.outcome = { kind: "started", task };
			if (next) act(() => useNewTaskGoalStore.getState().setDraft("local", next));
			await act(async () => { await composer.submit(); });
			expect(await screen.findByText("Already started")).toBeInTheDocument();
			expect(h.launch.mock.calls.map(([, options]) => [options.clientRequestId, options.replay.mode])).toEqual([[id, "tui"], [id, undefined]]);
			expect(saved().composer.text).toBe(text);
			expect(saved().composer.delivery).toBeUndefined();
			expect(goalNow()).toEqual(next);
		});

		it("notes nothing when the start could not be saved, since it never left", async () => {
			vi.mocked(launchRequests.writeTerminalLaunchRequest).mockRejectedValueOnce(new AoError("TERMINAL_REQUEST_SAVE_FAILED", "Terminal request was not saved"));
			await startTerminal();
			expect(launchRequests.writeTerminalLaunchRequest).toHaveBeenCalledOnce();
			expect(saved().composer.text).toBe("Add a size filter");
			expect(window.localStorage.getItem("ao.newTask.sentRequests.v1:local")).toBe("{}");
		});
	});
});
