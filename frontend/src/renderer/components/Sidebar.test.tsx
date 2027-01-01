import { SidebarProvider } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

// Disable motion animations so AnimatePresence unmounts children immediately
// (no exit-animation timer keeps them alive after conditional removal).
vi.mock("./NotificationCenter", () => ({ NotificationCenter: () => <button type="button" aria-label="Notifications" data-testid="notification-bell" /> }));
vi.mock("motion/react", async (importOriginal) => {
	const actual = await importOriginal<typeof import("motion/react")>();
	return {
		...actual,
		AnimatePresence: ({ children }: { children: React.ReactNode }) => children,
	};
});
import { act, cleanup, createEvent, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useSyncExternalStore } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { components } from "../../api/schema";
import {
	Sidebar,
	SIDEBAR_DEFAULT_WIDTH,
	SIDEBAR_MIN_WIDTH,
	resolveNextNavigationAfterSessionKill,
} from "./Sidebar";
import { SettingsProvider } from "./SettingsDialog";
import {
	STANDALONE_PROJECT_KIND,
	STANDALONE_WORKSPACE_ID,
	type WorkspaceSession,
	type WorkspaceSummary,
} from "../types/workspace";
import { agentReadinessQueryKey } from "../hooks/useAgentReadinessQuery";
import { agentReadiness } from "../test/agent-readiness-fixtures";
import { sessionInterfaceTransitionStatus } from "../test/interface-transition-fixtures";
import { sessionReadKey, useSessionReadStore } from "../stores/session-read-store";
import { useUiStore } from "../stores/ui-store";
import { aoBridge } from "../lib/bridge";
import { useSidebarOrderStore } from "../stores/sidebar-order-store";
import { useSidebarViewStore } from "../stores/sidebar-view-store";
import { buildSidebarSessionOrder, stepSessionNav } from "../lib/sidebar-order";
import { sessionFoldersQueryKey } from "../hooks/useSessionFolders";
import { FOLDER_HOME_DROP_ID, PROJECT_ROOT_DROP_ID } from "./SidebarProjectFolders";
import { useSessionImportStore } from "../stores/session-import-store";
import { sessionInterfaceTransitionQueryKey } from "../hooks/useSessionInterfaceTransition";
import { resetSessionPreviewWarmth } from "../hooks/useSessionPreviewHover";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { useRemoteWorkspaces } from "../hooks/useWorkspaceQuery";
import { clearOptimisticSessionKill, trackOptimisticSessionKill } from "../hooks/optimistic-session-kills";
import { useRemoteUnpinStore } from "../stores/remote-unpin-store";
import { sessionUiKey } from "../lib/hosts";
import { appI18n } from "../i18n";
import { connectHost, disconnectHost } from "../lib/host-clients";
import { resetPRTabs, usePRTabs } from "../lib/pr-tabs";
import { useLeaveShareSupportStore } from "../lib/leave-share";
import { publishSavedRows } from "../lib/sidebar-snapshot";

type DragOverTestEvent = {
	active: {
		id: string;
		rect: { current: { initial: null; translated: null } };
	};
	activatorEvent: null;
	delta: { x: number; y: number };
	over: { id: string; rect: { height: number; top: number } } | null;
};

const {
	checkUpdateMock,
	cloudGateState,
	cloudSessionState,
	dragEnds,
	draggableRows,
	dragOvers,
	dragStarts,
	deleteMock,
	downloadUpdateMock,
	getMock,
	navigateMock,
	mockLocation,
	mockParams,
	routeStore,
	postMock,
	renameSessionMock,
	spawnMock,
	resumeOrchestratorMock,
	updateStatusMock,
	trustedApi,
} = vi.hoisted(
	() => ({
		cloudGateState: { cloudEnabled: true, localEnabled: true, client: "" },
		cloudSessionState: {
			configured: false,
			session: null as null | { user: { id?: string; email: string; displayName?: string; avatarUrl?: string } },
			status: "unauthenticated" as "authenticated" | "loading" | "unauthenticated",
			signIn: vi.fn(),
			signOut: vi.fn().mockResolvedValue(undefined),
		},
		dragEnds: new Map<string, (event: { active: { id: string }; over: { id: string } | null }) => void>(),
		/** Whether each row of a list with folders can be dragged, by row key. */
		draggableRows: new Map<string, boolean>(),
		dragOvers: new Map<string, (event: DragOverTestEvent) => void>(),
		dragStarts: new Map<string, (event: { active: { id: string } }) => void>(),
		getMock: vi.fn(),
		deleteMock: vi.fn(),
		postMock: vi.fn(),
		navigateMock: vi.fn(),
		mockLocation: { pathname: "/" },
		mockParams: { hostId: undefined as string | undefined, projectId: undefined as string | undefined, sessionId: undefined as string | undefined },
		// The router hooks subscribe to the route, as the real ones do, so a
		// memoized Sidebar still sees a route change without new props.
		routeStore: { version: 0, listeners: new Set<() => void>() },
		renameSessionMock: vi.fn().mockResolvedValue(undefined),
		spawnMock: vi.fn(),
		resumeOrchestratorMock: vi.fn(),
		updateStatusMock: vi.fn(),
		downloadUpdateMock: vi.fn(),
		checkUpdateMock: vi.fn(),
		trustedApi: { current: false },
	}),
);

vi.mock("@dnd-kit/core", async (importOriginal) => {
	const actual = await importOriginal<typeof import("@dnd-kit/core")>();
	return {
		...actual,
		DndContext: ({ children, id, onDragEnd, onDragOver, onDragStart }: {
			children: React.ReactNode;
			id?: string;
			onDragEnd?: (event: { active: { id: string }; over: { id: string } | null }) => void;
			onDragOver?: (event: DragOverTestEvent) => void;
			onDragStart?: (event: { active: { id: string } }) => void;
		}) => {
			if (id && onDragEnd) dragEnds.set(id, onDragEnd);
			if (id && onDragOver) dragOvers.set(id, onDragOver);
			if (id && onDragStart) dragStarts.set(id, onDragStart);
			return <div data-dnd-context={id}>{children}</div>;
		},
		DragOverlay: ({ children }: { children: React.ReactNode }) => children,
		useDraggable: (options: Parameters<typeof actual.useDraggable>[0]) => {
			draggableRows.set(String(options.id), options.disabled !== true);
			return actual.useDraggable(options);
		},
	};
});

vi.mock("../lib/rename-session", () => ({ renameSession: renameSessionMock }));

vi.mock("../lib/spawn-orchestrator", () => ({
	spawnOrchestrator: spawnMock,
	resumeOrchestrator: resumeOrchestratorMock,
}));
const { patchMock } = vi.hoisted(() => ({ patchMock: vi.fn() }));
const spawnCloudOrchestratorMock = vi.hoisted(() => vi.fn());
vi.mock("../lib/cloud-orchestrator", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/cloud-orchestrator")>(),
	spawnCloudOrchestrator: spawnCloudOrchestratorMock,
}));
// Counts session-row renders by id; every SessionRow calls this hook once.
const sessionRowRenders = vi.hoisted(() => new Map<string, number>());
vi.mock("../hooks/useSessionRename", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../hooks/useSessionRename")>();
	return {
		...actual,
		useSessionRename: (...args: Parameters<typeof actual.useSessionRename>) => {
			const id = args[0]?.id;
			if (id) sessionRowRenders.set(id, (sessionRowRenders.get(id) ?? 0) + 1);
			return actual.useSessionRename(...args);
		},
	};
});
vi.mock("../lib/cloud-session", () => ({ useCloudSession: () => cloudSessionState }));
vi.mock("../hooks/useCloudGate", () => ({ useCloudGate: () => cloudGateState }));
// Moving a Cloud session here needs its creator and a Cloud that can push its branch.
const cloudMove = vi.hoisted(() => ({ features: ["session.branch"] as string[] }));
vi.mock("../hooks/useCloudMeUserId", () => ({ useCloudMeUserId: () => "user-me" }));
vi.mock("../hooks/useCloudOffering", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../hooks/useCloudOffering")>();
	return { ...actual, useCloudOffering: (...args: Parameters<typeof actual.useCloudOffering>) => ({ ...actual.useCloudOffering(...args), features: cloudMove.features }) };
});
// Local (dev-only) cloud sign-in is off in these tests; mock it like its cloud
// siblings so the sign-in row never fires a real settings fetch.
vi.mock("../hooks/useCloudLocalAuth", () => ({
	useCloudLocalAuth: () => ({
		available: false,
		cpUrl: "",
		register: async () => {
			throw new Error("useCloudLocalAuth is mocked");
		},
		login: async () => {
			throw new Error("useCloudLocalAuth is mocked");
		},
	}),
}));

vi.mock("../lib/platform", () => ({
	isLinuxPlatform: () => false,
	isMacPlatform: () => true,
	isWindowsPlatform: () => false,
}));

vi.mock("@tanstack/react-router", async (importOriginal) => {
	const actual = await importOriginal<typeof import("@tanstack/react-router")>();
	return {
		...actual,
		useNavigate: () => navigateMock,
		useRouter: () => ({
			state: {
				get location() {
					return { pathname: mockLocation.pathname };
				},
			},
		}),
		useParams: () => {
			useSyncExternalStore(subscribeRoute, routeVersion);
			return { ...mockParams };
		},
		useRouterState: ({ select }: { select: (state: { location: { pathname: string } }) => unknown }) => {
			useSyncExternalStore(subscribeRoute, routeVersion);
			return select({ location: { pathname: mockLocation.pathname } });
		},
	};
});

function subscribeRoute(listener: () => void) {
	routeStore.listeners.add(listener);
	return () => routeStore.listeners.delete(listener);
}

function routeVersion() {
	return routeStore.version;
}

/** Tells the mocked router hooks that `mockParams` / `mockLocation` changed. */
function notifyRouteChange() {
	routeStore.version += 1;
	for (const listener of routeStore.listeners) listener();
}

vi.mock("../lib/bridge", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../lib/bridge")>();
	return {
		aoBridge: {
			...actual.aoBridge,
			updates: {
				...actual.aoBridge.updates,
				getStatus: updateStatusMock,
				download: downloadUpdateMock,
				check: checkUpdateMock,
			},
		},
	};
});

let mockOrchestratorMode: "v1" | "v2" = "v1";

vi.mock("../hooks/useSettings", () => ({
	settingsQueryKey: ["settings"],
	useSettings: () => ({ settings: { trackerIntakeEnabled: true, orchestratorMode: mockOrchestratorMode }, isLoading: false, error: undefined }),
}));

vi.mock("../lib/api-client", () => ({
	apiClient: { DELETE: deleteMock, GET: getMock, PATCH: patchMock, POST: postMock },
	hasTrustedApiBaseUrl: () => trustedApi.current,
	apiErrorCode: (error: unknown) =>
		typeof error === "object" && error !== null && typeof (error as { code?: unknown }).code === "string"
			? (error as { code: string }).code
			: undefined,
	apiErrorMessage: (error: unknown) => {
		if (error instanceof Error) return error.message;
		if (typeof error === "object" && error !== null && "message" in error && typeof error.message === "string") {
			return error.message;
		}
		return "Request failed";
	},
}));

const workspace: WorkspaceSummary = {
	id: "proj-1",
	name: "Project One",
	path: "/repo/project-one",
	orchestratorAgent: "claude-code",
	sessions: [],
};

const session: WorkspaceSession = {
	id: "proj-1-1",
	url: "https://orchestrator.inc/open/session/proj-1/proj-1-1?host=h_test",
	workspaceId: "proj-1",
	workspaceName: "Project One",
	title: "fix login",
	provider: "claude-code",
	kind: "worker",
	branch: "session/proj-1-1",
	status: "working",
	updatedAt: "2026-06-30T00:00:00Z",
	prs: [],
};

// The row archive is confirmed, not instant: open the shared modal and accept.
async function confirmArchiveFromRow(row: HTMLElement) {
	fireEvent.click(within(row).getByLabelText("Archive session"));
	const dialog = await screen.findByRole("dialog");
	fireEvent.click(within(dialog).getByRole("button", { name: "Confirm, archive session" }));
}

const exitedOrchestrator: WorkspaceSession = {
	...session,
	id: "proj-1-orch",
	kind: "orchestrator",
	status: "exited",
	activity: { state: "exited", lastActivityAt: "2026-06-30T00:00:00Z" },
	isTerminated: false,
};

function sidebarPR(overrides: Partial<WorkspaceSession["prs"][number]> = {}): WorkspaceSession["prs"][number] {
	return {
		url: "https://github.com/acme/project-one/pull/7",
		number: 7,
		state: "open",
		ci: "unknown",
		review: "none",
		mergeability: "unknown",
		reviewComments: false,
		updatedAt: "2026-06-30T00:00:00Z",
		...overrides,
	};
}

type CreateProjectInput = {
	path: string;
	workerAgent: string;
	orchestratorAgent: string;
	trackerIntake?: unknown;
	asWorkspace?: boolean;
};
type CreateProjectHandler = (input: CreateProjectInput) => Promise<void>;
type CloneProjectHandler = (input: {
	remoteUrl: string;
	destinationParent: string;
	workerAgent: string;
	orchestratorAgent: string;
	trackerIntake?: unknown;
	signal?: AbortSignal;
}) => Promise<void>;
type InitializeProjectHandler = (path: string) => Promise<void>;
type RemoveProjectHandler = (projectId: string, cloud: boolean) => void;
type ImportValidationResult = components["schemas"]["ImportValidationResult"];
type RepoGitStatus = components["schemas"]["RepoGitStatus"];

function repoStatus(repoPath: string, overrides: Partial<RepoGitStatus> = {}): RepoGitStatus {
	return {
		repoPath,
		isRepo: false,
		hasCommit: false,
		hasOrigin: false,
		isEmptyFolder: false,
		needsGitInit: false,
		requiredActions: [],
		blockingErrors: [],
		...overrides,
	};
}

function importValidation(path: string, overrides: Partial<ImportValidationResult> = {}): ImportValidationResult {
	const importKind = overrides.importKind ?? "workspace";
	return {
		importKind,
		isValid: true,
		blockingErrors: [],
		root: repoStatus(path, importKind === "project" ? { isRepo: true, hasCommit: true, hasOrigin: true } : {}),
		childRepos: [],
		nextStep: "continue",
		...overrides,
	};
}

/** Opens a project menu's Organize submenu by keyboard: jsdom has no layout, so a pointer path into it would close it. */
async function openOrganize() {
	const organize = await screen.findByRole("menuitem", { name: "Organize" });
	act(() => organize.focus());
	await userEvent.keyboard("{ArrowRight}");
	await waitFor(() => expect(organize).toHaveAttribute("aria-expanded", "true"));
}

function renderSidebar({
	onCloneProject = vi.fn().mockResolvedValue(undefined) as CloneProjectHandler,
	onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler,
	onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler,
	onRemoveProject = vi.fn().mockResolvedValue(undefined) as RemoveProjectHandler,
	seedAgents = true,
	workspaces = [workspace],
	remoteHosts = [],
	remoteWorkspaces = [],
	onCreateRemoteProject = vi.fn().mockResolvedValue(undefined),
	onInitializeRemoteProject = vi.fn().mockResolvedValue(undefined),
	onRemoveRemoteProject = vi.fn().mockResolvedValue(undefined),
	initialOpen = true,
	topbarOffset = "toolbar",
	expandedProjectIds,
	seed,
	withSettingsProvider = false,
	workspaceError,
}: {
	onCloneProject?: CloneProjectHandler;
	onCreateProject?: CreateProjectHandler;
	onInitializeProject?: InitializeProjectHandler;
	onRemoveProject?: RemoveProjectHandler;
	seedAgents?: boolean;
	workspaces?: WorkspaceSummary[];
	remoteHosts?: RemoteHost[];
	remoteWorkspaces?: WorkspaceSummary[];
	onCreateRemoteProject?: (hostId: string, input: CreateProjectInput) => Promise<void>;
	onInitializeRemoteProject?: (hostId: string, path: string) => Promise<void>;
	onRemoveRemoteProject?: (hostId: string, projectId: string) => Promise<void>;
	initialOpen?: boolean;
	topbarOffset?: "toolbar" | "titlebar" | "trafficLights" | "session";
	expandedProjectIds?: string[];
	seed?: (client: QueryClient) => void;
	withSettingsProvider?: boolean;
	workspaceError?: string;
} = {}) {
	// Most legacy sidebar tests exercise session rows and assume their fixture
	// project was previously open. Tests for the empty-store behavior opt out.
	window.localStorage.setItem(
		"ao.sidebar.expanded-projects",
		JSON.stringify(expandedProjectIds ?? workspaces.map(({ id }) => id)),
	);
	const queryClient = new QueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	if (seedAgents) {
		queryClient.setQueryData(agentReadinessQueryKey, {
			agents: [agentReadiness("claude-code", "Claude Code"), agentReadiness("codex", "Codex")],
		});
	}
	seed?.(queryClient);
	const sidebar = (
		<SidebarProvider defaultOpen={initialOpen}>
			<Sidebar
				topbarOffset={topbarOffset}
				onCloneProject={onCloneProject}
				onCreateProject={onCreateProject}
				onInitializeProject={onInitializeProject}
				onRemoveProject={onRemoveProject}
				workspaceError={workspaceError}
				workspaces={workspaces}
				remoteHosts={remoteHosts}
				remoteWorkspaces={remoteWorkspaces}
				onCreateRemoteProject={onCreateRemoteProject}
				onInitializeRemoteProject={onInitializeRemoteProject}
				onRemoveRemoteProject={onRemoveRemoteProject}
			/>
		</SidebarProvider>
	);
	render(
		<QueryClientProvider client={queryClient}>
			<TooltipProvider>
				{withSettingsProvider ? <SettingsProvider>{sidebar}</SettingsProvider> : sidebar}
			</TooltipProvider>
		</QueryClientProvider>,
	);
	return onRemoveProject;
}

it("keeps new projects at the top across refreshes and restores the order after restart", () => {
	const alpha = { ...workspace, id: "alpha", name: "Alpha", sessions: [] };
	const beta = { ...workspace, id: "beta", name: "Beta", sessions: [] };
	const newest = { ...workspace, id: "zulu", name: "Zulu", sessions: [] };
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const noop = vi.fn().mockResolvedValue(undefined);
	const tree = (workspaces: WorkspaceSummary[]) => (
		<QueryClientProvider client={client}><TooltipProvider><SidebarProvider>
			<Sidebar workspaces={workspaces} onCloneProject={noop} onCreateProject={noop} onInitializeProject={noop} onRemoveProject={noop} onCreateRemoteProject={noop} onInitializeRemoteProject={noop} />
		</SidebarProvider></TooltipProvider></QueryClientProvider>
	);
	const view = render(tree([alpha, beta]));
	const rows = () => Array.from(document.querySelectorAll("[data-project-drop-target][data-project-id]"));
	view.rerender(tree([newest, alpha, beta]));
	const newRow = rows()[0];
	expect(rows().map((row) => row.getAttribute("data-project-id"))).toEqual(["zulu", "alpha", "beta"]);
	view.rerender(tree([alpha, beta, newest]));
	expect(rows().map((row) => row.getAttribute("data-project-id"))).toEqual(["zulu", "alpha", "beta"]);
	expect(rows()[0]).toBe(newRow);
	expect(JSON.parse(window.localStorage.getItem("ao.sidebar.project-order") ?? "null")).toEqual(["zulu", "alpha", "beta"]);
	view.unmount();
	const restarted = render(tree([]));
	restarted.rerender(tree([alpha, beta, newest]));
	expect(rows().map((row) => row.getAttribute("data-project-id"))).toEqual(["zulu", "alpha", "beta"]);
});

it("shows the creation order before the new project snapshot arrives and preserves it through refreshes", () => {
	const alpha = { ...workspace, id: "alpha", name: "Alpha", sessions: [] };
	const beta = { ...workspace, id: "beta", name: "Beta", sessions: [] };
	const newest = { ...workspace, id: "zulu", name: "Zulu", sessions: [] };
	const olderCloud = { ...workspace, id: "older-cloud", name: "Older cloud", kind: "cloud" as const, sessions: [] };
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const noop = vi.fn().mockResolvedValue(undefined);
	const tree = (workspaces: WorkspaceSummary[]) => (
		<QueryClientProvider client={client}><TooltipProvider><SidebarProvider>
			<Sidebar workspaces={workspaces} onCloneProject={noop} onCreateProject={noop} onInitializeProject={noop} onRemoveProject={noop} onCreateRemoteProject={noop} onInitializeRemoteProject={noop} />
		</SidebarProvider></TooltipProvider></QueryClientProvider>
	);
	window.localStorage.setItem("ao.sidebar.project-order", JSON.stringify(["beta", "alpha", "zulu"]));
	useSidebarOrderStore.getState().setProjectOrder(["beta", "alpha", "zulu"]);
	const view = render(tree([alpha, beta]));
	act(() => useSidebarOrderStore.getState().moveProjectToTop("zulu"));
	view.rerender(tree([alpha, beta, olderCloud, newest]));
	const ids = () => Array.from(document.querySelectorAll("[data-project-drop-target][data-project-id]"), (row) => row.getAttribute("data-project-id"));
	expect(ids()).toEqual(["zulu", "older-cloud", "beta", "alpha"]);
	view.rerender(tree([]));
	view.rerender(tree([alpha, beta, olderCloud, newest]));
	expect(ids()).toEqual(["zulu", "older-cloud", "beta", "alpha"]);
	expect(JSON.parse(window.localStorage.getItem("ao.sidebar.project-order") ?? "null")).toEqual(["zulu", "older-cloud", "beta", "alpha"]);
});

it.each(["invalid JSON", '{"unexpected":true}', '[4,null]'])("ignores invalid saved project order: %s", (saved) => {
	window.localStorage.setItem("ao.sidebar.project-order", saved);
	renderSidebar();
	expect(document.querySelector(`[data-project-id="${workspace.id}"]`)).toBeInTheDocument();
});

function mockAgentReadinessResponse(response: {
	data: { agents: ReturnType<typeof agentReadiness>[] };
	error: undefined;
} | Promise<{
	data: { agents: ReturnType<typeof agentReadiness>[] };
	error: undefined;
}>) {
	const fallback = getMock.getMockImplementation();
	getMock.mockImplementation((path: string) =>
		path === "/api/v1/agents/readiness" ? Promise.resolve(response) : fallback?.(path),
	);
}

/** Projects restore their persisted disclosure state. */

function codedError(message: string, code: "NOT_A_GIT_REPO" | "PROJECT_UNBORN") {
	const error = new Error(message) as Error & { code: string };
	error.code = code;
	return error;
}

async function openCreateProjectDialog(
	path = "/repo/new-project",
	scan: {
		path: string;
		repos: Array<{
			name: string;
			path: string;
			relativePath: string;
			branch: string;
			remote: string;
			hasRemote: boolean;
			status?: "ok" | "error";
			reason?: string;
			needsGitInit?: boolean;
		}>;
	} = {
		path,
		repos: [
			{ name: "project", path, relativePath: ".", branch: "main", remote: "origin", hasRemote: true, status: "ok" },
		],
	},
) {
	const user = userEvent.setup();
	window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue(path);
	window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue(scan);
	await openLocalProjectSources(user);
	await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));
	await screen.findByRole("dialog", { name: "Set up project" });
	return user;
}

// Cloud is on by default here, so the add-project flow first asks Local or
// Cloud; these tests exercise the local sources behind "Local".
async function openLocalProjectSources(user: ReturnType<typeof userEvent.setup>) {
	await user.click(screen.getByLabelText("New project"));
	await user.click(await screen.findByRole("button", { name: "On this computer" }));
}

function fireDrag(
	type: "dragStart" | "dragOver" | "drop" | "dragEnd",
	element: Element,
	props: { clientY?: number },
) {
	const dataTransfer = { setData: () => {}, getData: () => "", setDragImage: () => {}, dropEffect: "", effectAllowed: "" };
	const event = createEvent[type](element);
	Object.defineProperty(event, "dataTransfer", { value: dataTransfer, configurable: true });
	if (props.clientY !== undefined) {
		Object.defineProperty(event, "clientY", { value: props.clientY, configurable: true });
	}
	fireEvent(element, event);
}

beforeEach(() => {
	mockOrchestratorMode = "v1";
	window.localStorage.clear();
	useUiStore.setState({ openOrchestratorOnProjectClick: true });
	useSessionReadStore.setState({ baseline: Date.now(), readAt: {} });
	useSidebarOrderStore.setState({ projectOrder: [], pendingCreatedProjectIds: [], pinnedProjectIds: [], hiddenProjectKeys: [], sessionOrders: {}, groupOrders: {} });
	useSessionImportStore.setState({ importedCounts: {} });
	dragEnds.clear();
	draggableRows.clear();
	dragOvers.clear();
	dragStarts.clear();
	document.documentElement.style.removeProperty("--ao-sidebar-w");
	trustedApi.current = false;
	cloudGateState.cloudEnabled = true;
	cloudGateState.localEnabled = true;
	cloudGateState.client = "";
	cloudSessionState.configured = false;
	cloudSessionState.session = null;
	cloudSessionState.status = "unauthenticated";
	cloudSessionState.signIn.mockReset();
	cloudSessionState.signOut.mockReset().mockResolvedValue(undefined);
	useUiStore.setState({
		developerMode: false,
		isCommandPaletteOpen: false,
		newTaskRequest: null,
		settingsModal: null,
		provisioningProjectIds: new Set(),
		restartingProjectIds: new Set(),
		updateInstallPromptOpen: false,
	});
	resetPRTabs();
	deleteMock.mockReset().mockResolvedValue({});
	getMock.mockReset();
	getMock.mockResolvedValue({
		data: {
			agents: [agentReadiness("claude-code", "Claude Code"), agentReadiness("codex", "Codex")],
		},
		error: undefined,
	});
	useSidebarViewStore.setState({ collapsedFolders: new Set(), folderDraft: null });
	deleteMock.mockReset().mockResolvedValue({});
	patchMock.mockReset().mockResolvedValue({});
	postMock.mockReset();
	postMock.mockImplementation(async (path: string, options?: { body?: { importKind?: string; path?: string; remoteUrl?: string } }) => {
		if (path === "/api/v1/projects/clone/check") {
			return { data: { remoteUrl: options?.body?.remoteUrl ?? "", path: "/repo/web-app", exists: false, canUseExisting: false } };
		}
		if (path === "/api/v1/projects/clone/prepare") {
			return {
				data: { path: "/repo/web-app", remoteUrl: "git@github.com:acme/web-app.git", preparationId: "prep-web-app" },
				error: undefined,
			};
		}
		if (path === "/api/v1/imports/validate") {
			const selectedPath = options?.body?.path ?? "/repo/workspace";
			const importKind = options?.body?.importKind ?? "workspace";
			return {
				data: importValidation(selectedPath, { importKind }),
				error: undefined,
			};
		}
		if (path === "/api/v1/imports/prepare-git") {
			const selectedPath = options?.body?.path ?? "/repo/workspace";
			return {
				data: {
					events: [],
					validation: importValidation(selectedPath),
				},
				error: undefined,
			};
		}
		return { data: undefined, error: undefined };
	});
	window.ao!.app.scanImportFolder = vi.fn().mockImplementation(async ({ path }: { path: string }) => ({
		path,
		repos: [],
	}));
	window.ao!.app.getGitHubLogin = vi.fn().mockResolvedValue("test-user");
	window.ao!.app.getRepositoryBranch = vi.fn().mockResolvedValue(undefined);
	navigateMock.mockReset();
	renameSessionMock.mockReset().mockResolvedValue(undefined);
	spawnMock.mockReset();
	resumeOrchestratorMock.mockReset().mockResolvedValue(undefined);
	updateStatusMock.mockReset().mockResolvedValue({ state: "idle" });
	downloadUpdateMock.mockReset().mockResolvedValue(undefined);
	checkUpdateMock.mockReset().mockResolvedValue(undefined);
	mockParams.projectId = undefined;
	mockParams.sessionId = undefined;
	mockParams.hostId = undefined;
	mockLocation.pathname = "/";
});

afterEach(() => {
	vi.restoreAllMocks();
});

describe("Sidebar", () => {
	it.each([true, false])("only warms an adopted session on hover (needsResume=%s)", async (needsResume) => {
		vi.useFakeTimers();
		try {
			trustedApi.current = true;
			renderSidebar({
				workspaces: [{ ...workspace, sessions: [{ ...session, mode: "chat", needsResume, activity: { state: "exited", lastActivityAt: session.updatedAt } }] }],
				seed: (client) => client.setQueryData(["conversation", session.id], { pages: [], pageParams: [] }),
			});
			fireEvent.mouseEnter(screen.getByLabelText("Open fix login"));
			await act(async () => { await vi.advanceTimersByTimeAsync(500); });
			if (needsResume) expect(postMock).not.toHaveBeenCalled();
			else expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/resume-agent", { params: { path: { sessionId: session.id } } });
		} finally {
			vi.useRealTimers();
		}
	});

	it("reads a chat's history once the pointer rests on its row, not while it sweeps past", async () => {
		vi.useFakeTimers();
		try {
			trustedApi.current = true;
			renderSidebar({ workspaces: [{ ...workspace, sessions: [{ ...session, mode: "chat" }] }] });
			const row = screen.getByLabelText("Open fix login");
			const conversationReads = () => getMock.mock.calls.filter(([path]) => path === "/api/v1/sessions/{sessionId}/conversation").length;
			fireEvent.mouseEnter(row);
			// A slow sweep: well past the rest time on the row, but never still for it.
			for (let i = 0; i < 6; i++) {
				await act(async () => { await vi.advanceTimersByTimeAsync(60); });
				fireEvent.mouseMove(row);
			}
			expect(conversationReads()).toBe(0);
			fireEvent.mouseLeave(row);
			await act(async () => { await vi.advanceTimersByTimeAsync(500); });
			expect(conversationReads()).toBe(0);

			fireEvent.mouseEnter(row);
			fireEvent.mouseMove(row);
			await act(async () => { await vi.advanceTimersByTimeAsync(100); });
			expect(conversationReads()).toBe(1);
		} finally {
			vi.useRealTimers();
		}
	});

	it("reads a session's Quick Details on press, before the click opens it", () => {
		trustedApi.current = true;
		const developerMode = useUiStore.getState().developerMode;
		useUiStore.setState({ developerMode: true });
		try {
			renderSidebar({ workspaces: [{ ...workspace, sessions: [{ ...session, mode: "chat" }] }] });
			fireEvent.pointerDown(screen.getByLabelText("Open fix login"));
			expect(getMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/connectors", { params: { path: { sessionId: session.id } } });
		} finally {
			useUiStore.setState({ developerMode });
		}
	});

	it("creates local or remote projects from the header button", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [],
			remoteHosts: [
				{ hostId: "box-a", label: "Host A", url: "http://box-a:3011", status: "connected" },
				{ hostId: "box-b", label: "Host B", url: "http://box-b:3011", status: "connected" },
			],
		});

		await user.click(screen.getByRole("button", { name: "New project" }));
		await user.click(await screen.findByRole("menuitem", { name: "New project on this computer" }));
		const chooser = await screen.findByRole("dialog");
		// Remote machines are connected, so the local tile covers them too.
		await user.click(within(chooser).getByRole("button", { name: "On your machines" }));
		expect(screen.queryByRole("button", { name: "New project on Host B" })).not.toBeInTheDocument();
		await user.click(within(chooser).getByRole("combobox", { name: "Machine" }));
		await user.click(screen.getByRole("option", { name: "Host B" }));
		expect(screen.getByRole("dialog")).toBe(chooser);
		expect(within(chooser).getByRole("combobox", { name: "Machine" })).toHaveTextContent("Host B");
		await user.click(within(chooser).getByRole("combobox", { name: "Machine" }));
		await user.click(screen.getByRole("option", { name: "This computer" }));
		expect(screen.getByRole("dialog")).toBe(chooser);
	});

	it("lists remote projects beside local and Cloud projects with host-qualified sessions", () => {
		mockParams.hostId = "box-b";
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		const remoteSession = (hostId: string, title: string): WorkspaceSession => ({
			...session, hostId, title,
		});
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [session] }],
			remoteHosts: [
				{ hostId: "box-a", label: "Host A", url: "http://box-a:3001", status: "connected" },
				{ hostId: "box-b", label: "Host B", url: "http://box-b:3001", status: "connected" },
			],
			remoteWorkspaces: [
				{ ...workspace, hostId: "box-a", sessions: [remoteSession("box-a", "Task on A")] },
				{ ...workspace, hostId: "box-b", sessions: [remoteSession("box-b", "Task on B")] },
			],
		});

		const projects = screen.getByTestId("sidebar-projects-scroller");
		expect(within(projects).getByText("Host A")).toBeInTheDocument();
		expect(within(projects).getByText("Host B")).toBeInTheDocument();
		expect(screen.queryByText("Remote hosts")).not.toBeInTheDocument();
		const remoteSessions = within(projects).getAllByTestId("remote-session-row");
		expect(remoteSessions).toHaveLength(2);
		expect(remoteSessions[0]).not.toHaveAttribute("aria-current");
		expect(remoteSessions[1]).toHaveAttribute("aria-current", "page");
		fireEvent.click(remoteSessions[0]);
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/host/$hostId/project/$projectId/session/$sessionId",
			params: { hostId: "box-a", projectId: "proj-1", sessionId: "proj-1-1" },
		});
	});

	it("offers Move to cloud for a running worker on a remote host", async () => {
		renderSidebar({
			workspaces: [],
			remoteHosts: [{ hostId: "box-a", label: "Host A", url: "http://box-a:3001", status: "connected" }],
			remoteWorkspaces: [{ ...workspace, hostId: "box-a", sessions: [{ ...session, hostId: "box-a", title: "Task on A" }] }],
		});
		fireEvent.contextMenu(within(screen.getByTestId("sidebar-projects-scroller")).getByTestId("remote-session-row"));
		expect(await screen.findByRole("menuitem", { name: "Move to cloud…" })).toBeInTheDocument();
	});

	it("shows the cloud sign-in entry point while signed out", () => {
		cloudSessionState.configured = true;
		renderSidebar();

		const signInControls = screen.getAllByLabelText("Sign in");
		expect(signInControls).toHaveLength(2);
		const activeControl = signInControls.find((control) => control.tabIndex === 0);
		expect(activeControl).toBeDefined();
		fireEvent.click(activeControl!);
		expect(cloudSessionState.signIn).toHaveBeenCalledOnce();
	});

	it("keeps cloud account controls visible while signed in", () => {
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "user@example.com" } };
		renderSidebar();

		expect(screen.getAllByLabelText("Signed in as user@example.com")).toHaveLength(2);
	});

	it("shows only the avatar in the footer row and the name and email in the account menu", async () => {
		const user = userEvent.setup();
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "ada@example.com", displayName: "Ada Park" } };
		renderSidebar();

		const account = screen.getAllByLabelText("Signed in as ada@example.com").find((el) => el.tabIndex === 0)!;
		// The avatar alone: initials for a person without a picture, no name or email.
		expect(account).not.toHaveTextContent("Ada Park");
		expect(account).not.toHaveTextContent("ada@example.com");

		await user.click(account);
		const menu = await screen.findByRole("menu");
		expect(within(menu).getByText("Ada Park")).toBeVisible();
		expect(within(menu).getByText("ada@example.com")).toBeVisible();
		await user.click(within(menu).getByRole("menuitem", { name: "Sign out" }));
		// Signing out asks first, like logging out of an agent.
		expect(await screen.findByRole("dialog", { name: "Sign out of Orchestrator Cloud?" })).toBeVisible();
		expect(cloudSessionState.signOut).not.toHaveBeenCalled();
	});

	it("retries a footer picture that failed once the account menu draws it, or the network returns", async () => {
		const user = userEvent.setup();
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "ada@example.com", displayName: "Ada Park", avatarUrl: "https://example.com/ada.png" } };
		renderSidebar();

		const account = screen.getAllByLabelText("Signed in as ada@example.com").find((el) => el.tabIndex === 0)!;
		// Initials stay under the picture until it loads.
		expect(account).toHaveTextContent("AP");
		fireEvent.error(account.querySelector("img")!);
		expect(account.querySelector("img")).toBeNull();
		expect(account).toHaveTextContent("AP");

		await user.click(account);
		const menu = await screen.findByRole("menu");
		fireEvent.load(menu.querySelector("img")!);
		const retried = account.querySelector("img")!;
		expect(retried).toHaveAttribute("src", "https://example.com/ada.png");
		fireEvent.load(retried);
		expect(account).not.toHaveTextContent("AP");

		fireEvent.error(account.querySelector("img")!);
		expect(account.querySelector("img")).toBeNull();
		act(() => {
			window.dispatchEvent(new Event("online"));
		});
		// The retried picture is new: initials stay until it loads too.
		expect(account.querySelector("img")).not.toBeNull();
		expect(account).toHaveTextContent("AP");
		fireEvent.load(account.querySelector("img")!);
		expect(account).not.toHaveTextContent("AP");
	});

	it("keeps the Cloud sign-in when the sign-out is cancelled", async () => {
		const user = userEvent.setup();
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "ada@example.com", displayName: "Ada Park" } };
		renderSidebar();

		await user.click(screen.getAllByLabelText("Signed in as ada@example.com").find((el) => el.tabIndex === 0)!);
		await user.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "Sign out" }));
		const dialog = await screen.findByRole("dialog", { name: "Sign out of Orchestrator Cloud?" });
		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(cloudSessionState.signOut).not.toHaveBeenCalled();
	});

	describe("confirming the Cloud sign-out", () => {
		const linked = "Devices on your account can't open this computer until you sign in again.";
		const requestSignOut = async (mobile: object) => {
			const user = userEvent.setup();
			cloudSessionState.configured = true;
			cloudSessionState.status = "authenticated";
			cloudSessionState.session = { user: { id: "user_01", email: "ada@example.com", displayName: "Ada Park" } };
			const get = getMock.getMockImplementation();
			getMock.mockImplementation(async (path: string, ...rest: unknown[]) => path === "/api/v1/mobile/status" ? { data: { enabled: true, ...mobile } } : get?.(path, ...rest));
			renderSidebar();
			await user.click(screen.getAllByLabelText("Signed in as ada@example.com").find((el) => el.tabIndex === 0)!);
			await user.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "Sign out" }));
			const dialog = await screen.findByRole("dialog", { name: "Sign out of Orchestrator Cloud?" });
			return { dialog, confirm: () => user.click(within(dialog).getByRole("button", { name: "Sign out" })) };
		};

		it("unlinks this computer from the account, then signs out", async () => {
			deleteMock.mockImplementation(async () => {
				expect(cloudSessionState.signOut).not.toHaveBeenCalled();
				return {};
			});
			const { dialog, confirm } = await requestSignOut({ accountLinked: true, accountOwner: "user_01" });
			await waitFor(() => expect(dialog).toHaveTextContent(linked));
			await confirm();
			await waitFor(() => expect(cloudSessionState.signOut).toHaveBeenCalledOnce());
			expect(deleteMock).toHaveBeenCalledWith("/api/v1/mobile/devices/{id}", { params: { path: { id: "account" } } });
			await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		});

		it("leaves another account's link alone", async () => {
			const { dialog, confirm } = await requestSignOut({ accountLinked: true, accountOwner: "user_other" });
			await confirm();
			await waitFor(() => expect(cloudSessionState.signOut).toHaveBeenCalledOnce());
			expect(dialog).not.toHaveTextContent(linked);
			expect(deleteMock).not.toHaveBeenCalled();
		});

		it("stays signed in when this computer cannot be unlinked", async () => {
			deleteMock.mockResolvedValue({ error: { message: "disk full" } });
			const { dialog, confirm } = await requestSignOut({ accountLinked: true, accountOwner: "user_01" });
			await confirm();
			await waitFor(() => expect(dialog).toHaveTextContent("disk full"));
			expect(cloudSessionState.signOut).not.toHaveBeenCalled();
		});
	});

	it("asks before signing out from the collapsed rail's account menu too", async () => {
		const user = userEvent.setup();
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "user@example.com" } };
		renderSidebar({ initialOpen: false });

		await user.click(screen.getAllByLabelText("Signed in as user@example.com").find((el) => el.tabIndex === 0)!);
		await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));

		expect(await screen.findByRole("dialog", { name: "Sign out of Orchestrator Cloud?" })).toBeVisible();
		expect(cloudSessionState.signOut).not.toHaveBeenCalled();
	});

	it("opens the account menu from the collapsed rail avatar instead of signing out", async () => {
		const user = userEvent.setup();
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "user@example.com" } };
		renderSidebar({ initialOpen: false });

		const railAvatar = screen.getAllByLabelText("Signed in as user@example.com").find((el) => el.tabIndex === 0)!;
		await user.click(railAvatar);

		expect(cloudSessionState.signOut).not.toHaveBeenCalled();
		expect(await screen.findByRole("menuitem", { name: "Sign out" })).toBeVisible();
	});

	it("keeps AO account controls visible for remote hosts when Cloud execution is off", () => {
		cloudGateState.cloudEnabled = false;
		cloudSessionState.configured = true;
		cloudSessionState.status = "authenticated";
		cloudSessionState.session = { user: { email: "user@example.com" } };
		renderSidebar();

		expect(screen.getAllByLabelText("Signed in as user@example.com")).toHaveLength(2);
	});

	it("shows AO sign-in for remote hosts when Cloud execution is off", () => {
		cloudGateState.cloudEnabled = false;
		cloudSessionState.configured = true;
		renderSidebar();

		expect(screen.getAllByLabelText("Sign in")).toHaveLength(2);
	});

	it("shows the Artifacts row under Automations with a count of every listed artifact, archived sessions' included", async () => {
		const user = userEvent.setup();
		const withArtifacts: WorkspaceSummary = {
			...workspace,
			sessions: [
				{
					...session,
					outputType: "artifact",
					artifactFiles: [
						{ kind: "html", name: "flow.html", path: "flow.html", size: 1, updatedAt: "2026-10-11T10:00:00Z" },
						{ kind: "markdown", name: "plan.md", path: "plan.md", size: 1, updatedAt: "2026-10-10T10:00:00Z" },
					],
				},
				{
					...session,
					id: "proj-1-2",
					isTerminated: true,
					outputType: "artifact",
					artifactFiles: [{ kind: "markdown", name: "old.md", path: "old.md", size: 1, updatedAt: "2026-10-01T10:00:00Z" }],
				},
			],
		};
		renderSidebar({ workspaces: [withArtifacts] });

		const automations = screen.getByRole("button", { name: "Automations" });
		const artifacts = screen.getByRole("button", { name: "Artifacts" });
		expect(automations.compareDocumentPosition(artifacts) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(artifacts).toHaveTextContent("3");
		expect(artifacts).not.toHaveAttribute("aria-current");

		await user.click(artifacts);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/artifacts" });
	});

	describe("Decisions row", () => {
		const board = (needsYouCount: number) => ({
			calls: [], needsYouCount, servingHostId: "h_local", doneSince: "2026-11-11T10:00:00Z",
		});
		const answerBoard = (result: unknown) => {
			const fallback = getMock.getMockImplementation();
			getMock.mockImplementation((path: string, ...rest: unknown[]) =>
				path === "/api/v1/decisions/board" ? Promise.resolve(result) : fallback?.(path, ...rest));
		};
		const boardFetches = () => getMock.mock.calls.filter(([path]) => path === "/api/v1/decisions/board").length;

		it("sits under Automations with the exact Needs-you count and opens the page", async () => {
			const user = userEvent.setup();
			answerBoard({ data: board(3) });
			renderSidebar();

			const decisions = await screen.findByRole("button", { name: "Decisions, needs you: 3" });
			const automations = screen.getByRole("button", { name: "Automations" });
			expect(automations.compareDocumentPosition(decisions) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			expect(within(decisions).getByText("3")).toHaveClass("text-status-needs-you");
			expect(decisions).not.toHaveAttribute("aria-current");
			expect(boardFetches()).toBe(1);

			await user.click(decisions);
			// With calls waiting, the page opens on them.
			expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs" } });
		});

		it("lets the page decide when the count is not known yet", async () => {
			const user = userEvent.setup();
			answerBoard(new Promise(() => {}));
			renderSidebar();
			await waitFor(() => expect(boardFetches()).toBe(1));
			await user.click(screen.getByRole("button", { name: "Decisions" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "auto" } });
		});

		it("opens the board when nothing waits", async () => {
			const user = userEvent.setup();
			answerBoard({ data: board(0) });
			renderSidebar();
			await waitFor(() => expect(boardFetches()).toBe(1));
			await user.click(screen.getByRole("button", { name: "Decisions" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: {} });
		});

		it("caps the visible count but names the exact number", async () => {
			answerBoard({ data: board(120) });
			renderSidebar();
			const decisions = await screen.findByRole("button", { name: "Decisions, needs you: 120" });
			expect(decisions).toHaveTextContent("99+");
		});

		it("hides the count at zero, while loading and when the board fails", async () => {
			answerBoard({ data: board(0) });
			renderSidebar();
			await waitFor(() => expect(boardFetches()).toBe(1));
			const decisions = screen.getByRole("button", { name: "Decisions" });
			expect(decisions.textContent).toBe("Decisions");
		});

		it("does not present a failed board as zero", async () => {
			answerBoard({ error: { error: { code: "DECISION_BOARD_FAILED", message: "Unable to load decisions" } } });
			renderSidebar();
			await waitFor(() => expect(boardFetches()).toBeGreaterThanOrEqual(1));
			expect(screen.getByRole("button", { name: "Decisions" }).textContent).toBe("Decisions");
		});

		it("marks the row active on the Decisions page", () => {
			mockLocation.pathname = "/decisions";
			renderSidebar();
			expect(screen.getByRole("button", { name: /^Decisions/ })).toHaveAttribute("aria-current", "page");
		});
	});

	it("omits the Artifacts count when there are none and marks the row active on its route", () => {
		mockLocation.pathname = "/artifacts";
		renderSidebar();

		const artifacts = screen.getByRole("button", { name: "Artifacts" });
		expect(artifacts).toHaveAttribute("aria-current", "page");
		expect(artifacts.textContent).toBe("Artifacts");
	});

	it("opens the fleet page from the top navigation and marks it active", async () => {
		const user = userEvent.setup();
		renderSidebar();

		const artifacts = screen.getByRole("button", { name: "Artifacts" });
		const fleet = screen.getByRole("button", { name: "Session fleet" });
		expect(artifacts.compareDocumentPosition(fleet) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(fleet).not.toHaveAttribute("aria-current");
		expect(fleet).toHaveTextContent("Fleet");

		await user.click(fleet);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/fleet" });

		act(() => {
			mockLocation.pathname = "/fleet";
			notifyRouteChange();
		});
		expect(screen.getByRole("button", { name: "Session fleet" })).toHaveAttribute("aria-current", "page");
	});

	it("opens Usage from the footer, not the top nav, and marks it active on its route", async () => {
		const user = userEvent.setup();
		renderSidebar();

		const footer = document.querySelector('[data-sidebar="footer"]')!;
		const usage = within(footer as HTMLElement).getAllByRole("button", { name: "Usage" }).find((el) => el.tabIndex === 0)!;
		expect(usage).toHaveClass("size-7.5");
		expect(usage).not.toHaveAttribute("aria-current");
		expect(screen.getAllByRole("button", { name: "Usage" }).every((el) => footer.contains(el))).toBe(true);

		await user.click(usage);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/usage" });
	});

	it("marks the footer Usage button as the current page on /usage", () => {
		mockLocation.pathname = "/usage";
		renderSidebar();

		const usage = screen.getAllByRole("button", { name: "Usage" }).find((el) => el.tabIndex === 0)!;
		expect(usage).toHaveAttribute("aria-current", "page");
		expect(usage).toHaveAttribute("data-active", "true");
	});

	it("navigates home from the brand row", async () => {
		const user = userEvent.setup();
		mockParams.projectId = "proj-1";
		renderSidebar();

		await user.click(screen.getByRole("button", { name: "Go to home" }));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/" });
	});

	it("suppresses focus chrome without removing keyboard focusability", () => {
		renderSidebar();

		expect(document.querySelector('[data-slot="sidebar-container"]')).toHaveClass("sidebar-focusless");
		expect(screen.getAllByRole("button", { name: "Settings" })[0]).toHaveAttribute("tabindex", "0");
	});

	it("keeps the Settings footer flush with the bottom edge", () => {
		renderSidebar();

		const footer = document.querySelector('[data-sidebar="footer"]');
		expect(footer).toHaveClass("!pt-0", "!pb-2");
		expect(footer).not.toHaveClass("border-t");
		expect(footer?.querySelector(".border-t")).toBeNull();
		expect(screen.getAllByRole("button", { name: "Settings" })[0]).toHaveClass("h-9");
		expect(screen.getAllByRole("button", { name: "Mobile" })[0]).toHaveClass("size-7.5");
		expect(footer?.className).not.toContain("--size-center-panel-bottom-inset");
		expect(footer?.className).not.toContain("--size-center-panel-inset-mac");
	});

	it("keeps only the expanded Settings control keyboard-accessible while expanded", () => {
		renderSidebar();

		const settingsButtons = Array.from(document.querySelectorAll<HTMLButtonElement>('button[aria-label="Settings"]'));
		const expandedButton = settingsButtons.find((button) => button.textContent?.includes("Settings"));
		const collapsedButton = settingsButtons.find((button) => !button.textContent?.includes("Settings"));

		expect(screen.queryByTestId("awake-button")).not.toBeInTheDocument();
		expect(screen.getByTestId("footer-mobile-menu")).toHaveAttribute("tabindex", "0");
		expect(settingsButtons).toHaveLength(2);
		expect(expandedButton).toHaveAttribute("tabindex", "0");
		expect(expandedButton?.parentElement).not.toHaveAttribute("aria-hidden");
		expect(collapsedButton).toHaveAttribute("tabindex", "-1");
		expect(collapsedButton?.closest('[aria-hidden="true"]')).toBeInTheDocument();
	});

	it("keeps only the collapsed Settings control keyboard-accessible while collapsed", () => {
		renderSidebar({ initialOpen: false });

		const settingsButtons = Array.from(document.querySelectorAll<HTMLButtonElement>('button[aria-label="Settings"]'));
		const expandedButton = settingsButtons.find((button) => button.textContent?.includes("Settings"));
		const collapsedButton = settingsButtons.find((button) => !button.textContent?.includes("Settings"));

		expect(screen.getByTestId("footer-mobile-menu")).toHaveAttribute("tabindex", "-1");
		expect(settingsButtons).toHaveLength(2);
		expect(expandedButton).toHaveAttribute("tabindex", "-1");
		expect(expandedButton?.closest('[aria-hidden="true"]')).toBeInTheDocument();
		// Hidden from assistive tech, not removed from layout: display: none would drop
		// the footer content while the sidebar slides away and leave its border behind.
		expect(expandedButton?.closest("[hidden]")).toBeNull();
		expect(collapsedButton).toHaveAttribute("tabindex", "0");
		// Collapsed, the sidebar is a rail of its nav buttons: the rail and its
		// Settings control stay live, and only the faded lists are inert and hidden
		// from assistive tech.
		expect(collapsedButton?.closest("[inert]")).toBeNull();
		const lists = document.querySelector("[data-sidebar-sections]");
		expect(lists).toHaveAttribute("inert");
		expect(lists).toHaveAttribute("aria-hidden", "true");
		expect(document.querySelector('[data-sidebar="rail"]')?.closest("[inert]")).toBeNull();
	});

	it("keeps sidebar scrolling functional without a layout gutter", () => {
		renderSidebar();

		const content = document.querySelector('[data-sidebar="content"]');
		expect(content).toHaveClass("overflow-y-auto", "scrollbar-none");
		expect(content).not.toHaveClass("project-sidebar-scrollbar");
		// Section headers stay put: only each section's own list scrolls.
		expect(screen.getByTestId("sidebar-projects-scroller")).not.toContainElement(screen.getByText("Projects"));
	});

	it("starts the orchestrator of a project with no orchestrator agent instead of opening settings", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		spawnMock.mockResolvedValue("proj-1-orch-new");
		renderSidebar({ workspaces: [{ ...workspace, orchestratorAgent: undefined }] });

		await user.click(screen.getByRole("button", { name: "Spawn Project One orchestrator" }));

		// The daemon fills the empty role as it starts the orchestrator.
		await waitFor(() => expect(spawnMock).toHaveBeenCalledWith("proj-1", "sidebar"));
		expect(useUiStore.getState().settingsModal).toBeNull();
	});

	it("opens project agent settings when the daemon requires an orchestrator agent", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		spawnMock.mockRejectedValueOnce(Object.assign(new Error("Configure an orchestrator agent"), { code: "AGENT_REQUIRED" }));
		renderSidebar({ workspaces: [{ ...workspace, orchestratorAgent: undefined }] });

		await user.click(screen.getByRole("button", { name: "Spawn Project One orchestrator" }));

		await waitFor(() => expect(useUiStore.getState().settingsModal).toEqual({
			scope: "project", projectId: "proj-1", section: "agents",
		}));
		expect(navigateMock).not.toHaveBeenCalled();
	});

	// The sidebar owns its own openOrchestrator, separate from
	// useProjectOrchestratorAction. Clicking Orchestrator on an orchestrator whose
	// agent exited must resume it, not navigate to the dead terminal.
	it.each(["exited", "unavailable"] as const)("resumes an %s orchestrator instead of opening its dead terminal", async (state) => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const orchestrator = state === "unavailable"
			? { ...exitedOrchestrator, activity: undefined, statusReadiness: "unavailable" as const }
			: exitedOrchestrator;
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator] }] });

		await user.click(screen.getByRole("button", { name: "Open Project One orchestrator" }));

		await waitFor(() => expect(resumeOrchestratorMock).toHaveBeenCalledWith("proj-1-orch"));
		expect(spawnMock).not.toHaveBeenCalled();
	});

	it.each([
		{ name: "a local project", saved: workspace, opens: { to: "/projects/$projectId", params: { projectId: "proj-1" } } },
		{ name: "a Cloud project", saved: { ...workspace, kind: "cloud" as const }, opens: { to: "/projects/$projectId", params: { projectId: "proj-1" } } },
		{ name: "an exited orchestrator", saved: { ...workspace, sessions: [exitedOrchestrator] }, opens: { to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "proj-1", sessionId: "proj-1-orch" } } },
	])("only opens the page of $name while its row is a saved one", async ({ saved, opens }) => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const none = { workspaces: [], remoteWorkspaces: [] };
		publishSavedRows("account", { workspaces: [saved], remoteWorkspaces: [], hosts: [] }, none, () => "pending");
		try {
			renderSidebar({ workspaces: [saved] });
			await user.click(screen.getByRole("button", { name: /Project One orchestrator$/ }));
			expect(navigateMock).toHaveBeenCalledWith(opens);
			expect(spawnMock).not.toHaveBeenCalled();
			expect(spawnCloudOrchestratorMock).not.toHaveBeenCalled();
			expect(resumeOrchestratorMock).not.toHaveBeenCalled();
		} finally {
			publishSavedRows(undefined, undefined, none, () => "ready");
		}
	});

	it("opens an exited orchestrator at once and reports a failed resume", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const error = new Error("resume request failed");
		useUiStore.getState().clearGlobalToast();
		vi.spyOn(console, "error").mockImplementation(() => {});
		resumeOrchestratorMock.mockRejectedValueOnce(error);
		renderSidebar({ workspaces: [{ ...workspace, sessions: [exitedOrchestrator] }] });

		await user.click(screen.getByRole("button", { name: "Open Project One orchestrator" }));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-orch" },
		});
		await waitFor(() => expect(console.error).toHaveBeenCalledWith("Failed to resume orchestrator:", error));
		expect(useUiStore.getState().globalToast).toMatchObject({
			title: "Resume agent",
			body: "resume request failed",
			tone: "error",
		});
	});

	it("opens an exited orchestrator without resuming during an interface transition", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [exitedOrchestrator] }],
			seed: (client) => {
				client.setQueryData(
					sessionInterfaceTransitionQueryKey(exitedOrchestrator.id),
					sessionInterfaceTransitionStatus(exitedOrchestrator.id),
				);
			},
		});

		await user.click(screen.getByRole("button", { name: "Open Project One orchestrator" }));

		expect(resumeOrchestratorMock).not.toHaveBeenCalled();
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-orch" },
		});
	});

	it("does not spawn from the sidebar while the orchestrator is provisioning", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		useUiStore.getState().setProjectProvisioning("proj-1", true);
		try {
			renderSidebar();

			const spawnButton = screen.getByRole("button", { name: "Spawn Project One orchestrator" });
			expect(spawnButton).toBeDisabled();
			await user.click(spawnButton);

			expect(spawnMock).not.toHaveBeenCalled();
			expect(navigateMock).not.toHaveBeenCalled();
		} finally {
			useUiStore.getState().setProjectProvisioning("proj-1", false);
		}
	});

	it("shows a ConfirmDialog and hands the removal to the shell when confirmed", async () => {
		const user = userEvent.setup();
		const onRemoveProject = renderSidebar();

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Remove project" }));

		// The ConfirmDialog renders via Radix Portal — find it by role
		const dialog = await screen.findByRole("dialog", { name: "Remove project" });
		expect(dialog).toBeInTheDocument();
		expect(dialog).toHaveTextContent("Project One");

		await user.click(screen.getByRole("button", { name: "Remove" }));
		// The fixture has no kind, like a row from an older daemon: still a local row.
		await waitFor(() => expect(onRemoveProject).toHaveBeenCalledWith("proj-1", false));
		// The shell leaves the project's page only when it is open (useRemoveProject).
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("shows no Removing… state on the row while the removal runs", async () => {
		// Removal is optimistic: the shell drops the row from the list, so the
		// row never shows progress or an error of its own, even while a slow
		// teardown is still running.
		const onRemoveProject = vi.fn() as RemoveProjectHandler;
		const user = userEvent.setup();
		renderSidebar({ onRemoveProject });

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Remove project" }));
		await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Remove" }));

		expect(screen.queryByRole("dialog", { name: "Remove project" })).not.toBeInTheDocument();
		expect(onRemoveProject).toHaveBeenCalledTimes(1);
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(screen.queryByText(/Removing/)).not.toBeInTheDocument();
	});

	it("does not remove the project when cancellation is clicked in the ConfirmDialog", async () => {
		const user = userEvent.setup();
		const onRemoveProject = renderSidebar();

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Remove project" }));

		await screen.findByRole("dialog", { name: "Remove project" });
		await user.click(screen.getByRole("button", { name: "Cancel" }));

		// Dialog should close and the handler must not have fired
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Remove project" })).not.toBeInTheDocument());
		expect(onRemoveProject).not.toHaveBeenCalled();
	});

	it("requests a new task for the project from the kebab menu", async () => {
		const user = userEvent.setup();
		renderSidebar();
		const before = useUiStore.getState().newTaskRequest?.nonce ?? 0;

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await user.click(await screen.findByRole("menuitem", { name: /New task/ }));

		const request = useUiStore.getState().newTaskRequest;
		expect(request?.projectId).toBe("proj-1");
		expect(request?.nonce ?? 0).toBeGreaterThan(before);
	});

	it("opens the standalone board from the Scratchpad archived sessions action", () => {
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [
						{
							...session,
							id: "adhoc-archived",
							title: "archived",
							workspaceId: STANDALONE_WORKSPACE_ID,
							workspaceName: "Scratchpad",
							isTerminated: true,
							status: "terminated",
						},
					],
				},
			],
		});

		const archiveAction = screen.getByRole("button", { name: "Archived sessions" }).closest("[data-sidebar-nav-box]");
		expect(archiveAction).toHaveAttribute("data-quiet-row");
		fireEvent.click(screen.getByRole("button", { name: "Archived sessions" }));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/sessions" });
		// The archive button doesn't toggle the section; its wrapper's padding does.
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toHaveAttribute("aria-expanded", "true");
		fireEvent.click(archiveAction as HTMLElement);
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toHaveAttribute("aria-expanded", "false");
	});

	it("opens a new ad hoc agent directly from the ad hoc row action", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [],
				},
			],
		});
		expect(screen.queryByLabelText("Project actions for Scratchpad")).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Project actions for Scratchpad · This computer" }));
		await user.click(await screen.findByRole("menuitem", { name: "Open a new agent" }));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/new",
			search: { project: undefined, host: undefined, report: undefined },
			replace: false,
		});
	});

	it("replaces /new and bumps newChatResetNonce when opening a new task while already on /new", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{ id: STANDALONE_WORKSPACE_ID, name: "Scratchpad", kind: STANDALONE_PROJECT_KIND, path: "", sessions: [] }],
		});
		mockLocation.pathname = "/new";
		const resetBefore = useUiStore.getState().newChatResetNonce;

		await user.click(screen.getByRole("button", { name: "Project actions for Scratchpad · This computer" }));
		await user.click(await screen.findByRole("menuitem", { name: "Open a new agent" }));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/new",
			search: { project: undefined, host: undefined, report: undefined },
			replace: true,
		});
		expect(useUiStore.getState().newChatResetNonce).toBe(resetBefore + 1);
	});

	it("opens a new ad hoc agent on a remote host from its Scratchpad row", async () => {
		const user = userEvent.setup();
		renderSidebar({
			remoteHosts: [{ hostId: "box-a", label: "Host A", url: "http://box-a:3011", status: "connected" }],
			remoteWorkspaces: [
				{ id: STANDALONE_WORKSPACE_ID, name: "Scratchpad", kind: STANDALONE_PROJECT_KIND, path: "", hostId: "box-a", sessions: [] },
			],
		});
		const row = document.querySelector<HTMLElement>(`li[data-project-id="${STANDALONE_WORKSPACE_ID}"][data-host-id="box-a"]`)!;

		// Its only project actions are a new task and, in Organize, hiding the row.
		await user.click(within(row).getByRole("button", { name: "Project actions for Scratchpad · Host A" }));
		const items = await screen.findAllByRole("menuitem");
		expect(items).toHaveLength(3);
		expect(items[0]).toHaveAccessibleName(/^New task\b/);
		expect(items[1]).toHaveAccessibleName("Organize");
		await openOrganize();
		expect(await screen.findByRole("menuitem", { name: "Hide project" })).toBeInTheDocument();
		await user.keyboard("{Escape}");
		await user.click(within(row).getByRole("button", { name: "Open a new agent" }));

		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: STANDALONE_WORKSPACE_ID, hostId: "box-a" });
	});

	it("lists ad hoc agents in their own Scratchpad section, not under a project row", () => {
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [
						{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" },
					],
				},
			],
		});

		// Section header, not a project row.
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toBeInTheDocument();
		expect(document.querySelector(`li[data-project-id="${STANDALONE_WORKSPACE_ID}"]`)).toBeNull();
		const section = document.querySelector("[data-scratchpad-section]")!;
		expect(section).toContainElement(screen.getByText("baby"));
		expect(section).toHaveClass("mb-2", "min-h-0");
		expect(screen.queryByRole("button", { name: /show (more|fewer) agents/i })).not.toBeInTheDocument();
		expect(screen.getByTestId("sidebar-projects-scroller")).toContainElement(screen.getByText("baby"));

		expect(screen.getByRole("treeitem", { name: "Projects" }).compareDocumentPosition(section) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("optically centers the Project and Scratchpad header add icons", () => {
		// No project rows, so the empty Sessions section keeps its header and "+".
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [],
				},
			],
		});

		for (const label of ["New project", "Project actions for Scratchpad · This computer"]) {
			// Shared 24px row-action button (Button icon-xs); the icon is centered, no optical nudge.
			expect(screen.getByRole("button", { name: label })).toHaveClass("size-control-sm", "justify-center");
		}
	});

	it("opens an ad hoc agent on its own session route", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [
						{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" },
					],
				},
			],
		});

		await user.click(screen.getByText("baby"));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/sessions/$sessionId", params: { sessionId: "adhoc-1" } });
	});

	it("lists the person's Cloud standalone agents in the Scratchpad, badged, and opens each on its project's route", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" }],
				},
				{
					id: "agent-1",
					name: "Fix the flake",
					kind: "cloud",
					cloudOrgId: "org-1",
					standaloneAgent: true,
					path: "",
					sessions: [{ ...session, id: "cloud-agent", title: "Fix the flake", workspaceId: "agent-1", workspaceName: "Fix the flake", cloud: { orgId: "org-1" } }],
				},
				{
					id: "agent-shared",
					name: "Shared agent",
					kind: "cloud",
					cloudOrgId: "org-2",
					standaloneAgent: true,
					shared: { source: "link" },
					path: "",
					sessions: [{ ...session, id: "shared-agent", title: "Their work", workspaceId: "agent-shared", workspaceName: "Shared agent", cloud: { orgId: "org-2", shared: true } }],
				},
			],
		});

		const section = document.querySelector("[data-scratchpad-section]")!;
		expect(section).toContainElement(screen.getByText("baby"));
		const agentRow = screen.getByText("Fix the flake").closest("[data-session-row]")!;
		expect(section).toContainElement(agentRow as HTMLElement);
		// Only the Cloud agent carries the cloud mark that tells it from a local one.
		expect(within(agentRow as HTMLElement).getByRole("img", { name: "Cloud" })).toBeInTheDocument();
		expect(within(screen.getByText("baby").closest("[data-session-row]") as HTMLElement).queryByRole("img", { name: "Cloud" })).toBeNull();
		// It is no project of its own; a standalone agent shared with the person stays with the shared projects.
		expect(document.querySelector('li[data-project-id="agent-1"]')).toBeNull();
		expect(document.querySelector('li[data-project-id="agent-shared"]')).not.toBeNull();
		// A Cloud project row carries the same cloud mark, not a text pill.
		expect(within(document.querySelector('li[data-project-id="agent-shared"]') as HTMLElement).getByRole("img", { name: "Cloud" })).toBeInTheDocument();
		expect(section).not.toContainElement(screen.queryByText("Their work"));

		await user.click(screen.getByText("Fix the flake"));
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "agent-1", sessionId: "cloud-agent" },
		});
	});

	it("opens a Cloud standalone agent shared with the person on its session, not on a board", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: "agent-shared",
					name: "Shared agent",
					kind: "cloud",
					cloudOrgId: "org-2",
					standaloneAgent: true,
					shared: { source: "link" },
					path: "",
					sessions: [{ ...session, id: "shared-agent", title: "Their work", workspaceId: "agent-shared", workspaceName: "Shared agent", cloud: { orgId: "org-2", shared: true } }],
				},
			],
		});

		const row = document.querySelector('li[data-project-id="agent-shared"]') as HTMLElement;
		await user.click(within(row).getAllByText("Shared agent")[0]!);
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "agent-shared", sessionId: "shared-agent" },
		});
		expect(navigateMock).not.toHaveBeenCalledWith(expect.objectContaining({ to: "/projects/$projectId" }));
	});

	it("offers no new task, board, orchestrator or project settings for a Cloud standalone agent, owned or shared", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: "agent-1",
					name: "Fix the flake",
					kind: "cloud",
					cloudOrgId: "org-1",
					standaloneAgent: true,
					path: "",
					sessions: [{ ...session, id: "cloud-agent", title: "Fix the flake", workspaceId: "agent-1", workspaceName: "Fix the flake", cloud: { orgId: "org-1" } }],
				},
				{
					id: "agent-shared",
					name: "Shared agent",
					kind: "cloud",
					cloudOrgId: "org-2",
					standaloneAgent: true,
					shared: { source: "link" },
					path: "",
					sessions: [{ ...session, id: "shared-agent", title: "Their work", workspaceId: "agent-shared", workspaceName: "Shared agent", cloud: { orgId: "org-2", shared: true } }],
				},
			],
		});

		// The person's own agent is a Scratchpad row, with no project row or project menu.
		expect(screen.queryByLabelText("Project actions for Fix the flake")).toBeNull();

		// A shared one keeps its row, but its right-click menu opens no board and
		// starts no task in it: someone else's agent takes no session but its own.
		const row = document.querySelector('li[data-project-id="agent-shared"]') as HTMLElement;
		fireEvent.contextMenu(within(row).getAllByText("Shared agent")[0]!);
		await openOrganize();
		expect(await screen.findByRole("menuitem", { name: /Pin to top/ })).toBeInTheDocument();
		for (const name of [/New task/, /Open board/, /Project settings/, /Remove project/, /orchestrator/i]) {
			expect(screen.queryByRole("menuitem", { name })).toBeNull();
		}
		await user.keyboard("{Escape}");

		// A regular project still offers a new task and its board.
		await user.click(screen.getByLabelText("Project actions for Project One"));
		expect(await screen.findByRole("menuitem", { name: /New task/ })).toBeInTheDocument();
		await user.click(await screen.findByRole("menuitem", { name: /Open board/ }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
	});

	it("never leaves the Scratchpad an empty header: an archived-only Cloud agent shows the way to its archive", async () => {
		const user = userEvent.setup();
		const agent = (sessions: WorkspaceSession[]): WorkspaceSummary => ({
			id: "agent-1", name: "Fix the flake", kind: "cloud", cloudOrgId: "org-1", standaloneAgent: true, path: "", sessions,
		});
		const agentSession = { ...session, id: "cloud-agent", title: "Fix the flake", workspaceId: "agent-1", workspaceName: "Fix the flake", cloud: { orgId: "org-1" } };

		// Archived, its only session is not a row, but the section keeps one row:
		// the archive, where it can be opened and restored.
		renderSidebar({ workspaces: [workspace, agent([{ ...agentSession, isTerminated: true }])] });
		const section = document.querySelector("[data-scratchpad-section]") as HTMLElement;
		expect(section).not.toBeNull();
		expect(within(section).queryByText("Fix the flake")).toBeNull();
		await user.click(within(section).getByRole("treeitem", { name: "Archived sessions, 1" }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/sessions" });
		cleanup();

		// Active, the session is the row, and there is no archive row.
		renderSidebar({ workspaces: [workspace, agent([agentSession])] });
		const active = document.querySelector("[data-scratchpad-section]") as HTMLElement;
		expect(within(active).getByText("Fix the flake")).toBeInTheDocument();
		expect(within(active).queryByRole("button", { name: /^Archived sessions, / })).toBeNull();
		cleanup();

		// A local Scratchpad still shows its sessions beside an archived agent.
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" }],
				},
				agent([{ ...agentSession, isTerminated: true }]),
			],
		});
		const local = document.querySelector("[data-scratchpad-section]") as HTMLElement;
		expect(local).toContainElement(screen.getByText("baby"));
		expect(within(local).queryByRole("button", { name: /^Archived sessions, / })).toBeNull();
	});

	it("leaves out an empty Sessions section while projects are listed; New agent is in the Projects +", () => {
		renderSidebar({
			workspaces: [
				workspace,
				{ id: STANDALONE_WORKSPACE_ID, name: "Sessions", kind: STANDALONE_PROJECT_KIND, path: "", sessions: [] },
			],
		});

		expect(document.querySelector("[data-scratchpad-section]")).toBeNull();
		expect(screen.queryByRole("button", { name: "Open a new agent" })).toBeNull();
		expect(screen.getByRole("button", { name: "New project" })).toBeInTheDocument();
	});

	it("shows the Sessions section with its + on a new install, before any project or standalone session exists", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ id: "agent-refused", name: "Refused start", kind: "cloud", cloudOrgId: "org-1", standaloneAgent: true, path: "", sessions: [] },
			],
		});

		const section = document.querySelector("[data-scratchpad-section]") as HTMLElement;
		expect(within(section).getByRole("treeitem", { name: "Sessions" })).toBeInTheDocument();
		expect(within(section).queryByText("Refused start")).toBeNull();
		expect(document.querySelector('li[data-project-id="agent-refused"]')).toBeNull();
		await user.click(within(section).getByRole("button", { name: "Project actions for Sessions · This computer" }));
		await user.click(await screen.findByRole("menuitem", { name: "Open a new agent" }));
		expect(useUiStore.getState().newTaskRequest?.projectId).toBe(STANDALONE_WORKSPACE_ID);
	});

	it("collapses the Scratchpad section from its header", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [
						{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" },
					],
				},
			],
		});

		await user.click(screen.getByRole("treeitem", { name: "Scratchpad" }));
		expect(screen.queryByText("baby")).not.toBeInTheDocument();

		await user.click(screen.getByRole("treeitem", { name: "Scratchpad" }));
		expect(screen.getByText("baby")).toBeInTheDocument();
	});

	it("saves the Scratchpad section state and starts closed when it was left closed", async () => {
		const user = userEvent.setup();
		const workspaces = [
			{
				id: STANDALONE_WORKSPACE_ID,
				name: "Scratchpad",
				kind: STANDALONE_PROJECT_KIND,
				path: "",
				sessions: [
					{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" },
				],
			},
		];
		renderSidebar({ workspaces });
		await user.click(screen.getByRole("treeitem", { name: "Scratchpad" }));
		const saved = window.localStorage.getItem("ao.sidebar.sections");
		expect(JSON.parse(saved ?? "null")).toMatchObject({ scratchpad: false });
		cleanup();

		window.localStorage.setItem("ao.sidebar.sections", saved ?? "");
		renderSidebar({ workspaces });
		expect(screen.queryByText("baby")).not.toBeInTheDocument();
	});

	it("caps the ad hoc agent list at 5 and lets the section grow to half the available height", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: Array.from({ length: 13 }, (_, index) => ({
						...session,
						id: `adhoc-${index + 1}`,
						title: `Agent ${index + 1}`,
						workspaceId: STANDALONE_WORKSPACE_ID,
						workspaceName: "Scratchpad",
						// Descending so sortedWorkerSessions keeps the fixture order.
						updatedAt: `2026-06-${30 - index}T00:00:00Z`,
					})),
				},
			],
		});

		expect(screen.getByText("Agent 5")).toBeInTheDocument();
		expect(screen.queryByText("Agent 6")).not.toBeInTheDocument();

		const scroller = screen.getByTestId("sidebar-scratchpad-scroller");
		expect(scroller).toHaveClass("overflow-y-auto");
		expect(scroller.style.height).toBe("");
		expect(scroller.style.maxHeight).toBe("");
		expect(document.querySelector<HTMLElement>("[data-scratchpad-section]")!.style.maxHeight).toBe("");

		await user.click(screen.getByRole("button", { name: "Show 8 more agents" }));

		expect(screen.getByText("Agent 6")).toBeInTheDocument();
		expect(screen.getByText("Agent 13")).toBeInTheDocument();
		expect(scroller.style.maxHeight).toBe("");
		expect(screen.getByRole("button", { name: "Show fewer agents" })).toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Show fewer agents" }));

		expect(screen.queryByText("Agent 6")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 8 more agents" })).toBeInTheDocument();
	});

	it("fades the scroll edges of project and Scratchpad sections as they scroll", () => {
		renderSidebar({
			workspaces: [
				...Array.from({ length: 2 }, (_, index) => ({
					...workspace,
					id: `proj-${index + 1}`,
					name: `Project ${index + 1}`,
				})),
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [{ ...session, id: "adhoc-1", title: "baby", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" }],
				},
			],
		});

		for (const testId of ["sidebar-projects-scroller", "sidebar-scratchpad-scroller"]) {
			const scroller = screen.getByTestId(testId);
			Object.defineProperties(scroller, {
				scrollHeight: { configurable: true, value: 200 },
				clientHeight: { configurable: true, value: 100 },
				scrollTop: { configurable: true, writable: true, value: 0 },
			});

			fireEvent.scroll(scroller);
			expect(scroller).toHaveAttribute("data-fade-end");
			expect(scroller).not.toHaveAttribute("data-fade-start");

			scroller.scrollTop = 50;
			fireEvent.scroll(scroller);
			expect(scroller).toHaveAttribute("data-fade-start");
			expect(scroller).toHaveAttribute("data-fade-end");

			scroller.scrollTop = 100;
			fireEvent.scroll(scroller);
			expect(scroller).toHaveAttribute("data-fade-start");
			expect(scroller).not.toHaveAttribute("data-fade-end");
		}
	});

	it("offers ad hoc agent creation from the project add flow before the ad hoc row exists", async () => {
		const user = userEvent.setup();
		renderSidebar();
		const before = useUiStore.getState().newTaskRequest?.nonce ?? 0;

		await openLocalProjectSources(user);
		await user.click(await screen.findByRole("button", { name: "Start a standalone agent" }));

		const request = useUiStore.getState().newTaskRequest;
		expect(request?.projectId).toBe(STANDALONE_WORKSPACE_ID);
		expect(request?.nonce ?? 0).toBeGreaterThan(before);
	});

	it("opens the create-project flow when the no-project shortcut signal arrives", async () => {
		renderSidebar();

		act(() => {
			useUiStore.getState().requestCreateProject();
		});

		expect(await screen.findByRole("dialog", { name: "New project" })).toBeInTheDocument();
	});

	it("keeps the create-project shortcut available when there are no projects", async () => {
		renderSidebar({ workspaces: [] });

		act(() => {
			useUiStore.getState().requestCreateProject();
		});

		expect(await screen.findByRole("dialog", { name: "New project" })).toBeInTheDocument();
	});

	it("reveals board and kebab buttons on the project row by default (no orchestrator button)", async () => {
		const user = userEvent.setup();
		renderSidebar();

		const boardButton = screen.getByLabelText("Open Project One board");
		expect(boardButton).toBeInTheDocument();
		expect(document.querySelector('[data-telemetry-id="sidebar.project_orchestrator"]')).toBeNull();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-label", "Spawn Project One orchestrator");
		expect(screen.getByLabelText("Project actions for Project One")).toBeInTheDocument();

		await user.click(boardButton);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
	});

	it("exposes orchestrator reply state in local project row aria-label when project click opens orchestrator", () => {
		const workingOrchestrator: WorkspaceSession = {
			...session,
			id: "proj-1-orc",
			kind: "orchestrator",
			title: "Orchestrator",
			status: "working",
			activity: { state: "active", lastActivityAt: new Date().toISOString() },
		};
		renderSidebar({ workspaces: [{ ...workspace, sessions: [workingOrchestrator, session] }] });

		expect(screen.getByText("Project One").closest("button")).toHaveAttribute(
			"aria-label",
			"Open Project One orchestrator · Working",
		);
	});

	it("marks the inline board button aria-current when on the board and the project row when on the orchestrator", () => {
		const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
		mockParams.projectId = "proj-1";
		mockParams.sessionId = undefined;
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator, session] }] });

		expect(screen.getByRole("button", { name: "Open Project One board" })).toHaveAttribute("aria-current", "page");
		expect(screen.getByText("Project One").closest("button")).not.toHaveAttribute("aria-current");

		cleanup();
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-orc";
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator, session] }] });

		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-current", "page");
		expect(screen.getByRole("button", { name: "Open Project One board" })).not.toHaveAttribute("aria-current");
	});

	it("reveals orchestrator and kebab buttons on the project row when openOrchestratorOnProjectClick is off", () => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		renderSidebar();

		expect(screen.queryByLabelText("Open Project One board")).not.toBeInTheDocument();
		expect(screen.getByLabelText("Spawn Project One orchestrator")).toBeInTheDocument();
		expect(screen.getByLabelText("Project actions for Project One")).toBeInTheDocument();
	});

	it("keeps project row actions in the keyboard tab order without a duplicate disclosure stop", () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const disclosure = screen.getByLabelText("Toggle Project One sessions");
		expect(disclosure.tagName).toBe("BUTTON");
		// The overlay folder button duplicates the project row's tab stop.
		expect(disclosure).toHaveProperty("tabIndex", -1);
		expect(screen.getByLabelText("Open Project One board")).toHaveProperty("tabIndex", 0);
		expect(screen.getByLabelText("Project actions for Project One")).toHaveProperty("tabIndex", 0);
		expect(screen.getByLabelText("Pin session")).toHaveProperty("tabIndex", 0);
		expect(screen.queryByRole("button", { name: "Rename fix login" })).not.toBeInTheDocument();
		expect(screen.getByLabelText("Archive session")).toHaveProperty("tabIndex", 0);
	});

	it("fades the message age out and narrows the title for the hover actions", () => {
		const lastUserMessageAt = "2026-06-29T23:55:00Z";
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [{ ...session, lastUserMessageAt }] }],
		});

		const openSession = screen.getByLabelText("Open fix login");
		const label = within(openSession).getByText("fix login");
		const actions = screen.getByLabelText("Pin session").closest("[data-session-actions]");
		const actionButtons = screen.getByLabelText("Pin session").parentElement;
		const time = actions?.querySelector("time");

		expect(openSession).toHaveClass("pr-[36px]");
		expect(openSession).toHaveClass(
			"group-hover/session-row:pr-sidebar-project-actions",
			"focus-visible-in-session-row:pr-sidebar-project-actions",
		);
		// The text rides a track inside the title box, which fades (not ellipsizes) its cut edge.
		expect(label).toHaveClass("session-title-track");
		expect(label.parentElement).toHaveClass("session-title", "min-w-0", "flex-1");
		expect(label.parentElement).not.toHaveClass("truncate");
		expect(actions).toHaveAttribute("data-session-actions");
		expect(actionButtons).toHaveClass(
			"absolute",
			"right-1",
			"gap-0.5",
			"opacity-0",
			"focus-visible-in-session-row:pointer-events-auto",
			"focus-visible-in-session-row:opacity-100",
		);
		// Hover shows them at once, with no transition.
		expect(actionButtons?.className).not.toMatch(/\btransition/);
		expect(actionButtons).toHaveAttribute("data-session-action-buttons", "");
		expect(time).toHaveAttribute("datetime", lastUserMessageAt);
		expect(screen.getByRole("complementary", { name: "Sidebar" })).toContainElement(time!);
		expect(time).toHaveClass(
			"absolute",
			"right-2",
			"opacity-100",
			"focus-visible-in-session-row:opacity-0",
		);
		// A project's rows sit in its tree: the rail fills the indent and the
		// pill starts after the arm, with the indent still pressable.
		expect(openSession).toHaveClass("pl-0.5", "before:w-(--tree-indent)");
		expect(openSession.closest("li")).toHaveClass("sidebar-tree-item");
		expect(openSession.closest(".sidebar-tree")).not.toHaveAttribute("data-tree-more");
	});

	it("keeps session status and actions stable when an action receives keyboard focus", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [{ ...session, status: "needs_input" }] }] });

		const openSession = screen.getByLabelText("Open fix login");
		const row = openSession.closest<HTMLElement>("[data-session-row]");
		const status = openSession.querySelector("[data-session-status]");

		if (!row) throw new Error("Session row not found");
		expect(status).toBeInTheDocument();
		openSession.focus();
		await user.tab();

		expect(screen.getByLabelText("Pin session")).toHaveFocus();
		expect(row).toContainElement(openSession);
		expect(row).toContainElement(status as HTMLElement);
		expect(row).toContainElement(screen.getByLabelText("Pin session"));
	});

	it("toggles project sessions from the folder icon without selecting the project first", async () => {
		const user = userEvent.setup();
		const other: WorkspaceSummary = {
			id: "proj-2",
			name: "Project Two",
			path: "/repo/project-two",
			orchestratorAgent: "claude-code",
			sessions: [{ ...session, id: "proj-2-1", workspaceId: "proj-2", workspaceName: "Project Two", title: "other task" }],
		};
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [session] }, other],
		});

		expect(screen.getByText("fix login")).toBeInTheDocument();
		expect(screen.getByText("other task")).toBeInTheDocument();

		const folder = screen.getByLabelText("Toggle Project Two sessions");
		expect(folder).toBeTruthy();
		await user.click(folder);

		expect(screen.queryByText("other task")).not.toBeInTheDocument();
		expect(screen.getByText("fix login")).toBeInTheDocument();
		expect(navigateMock).not.toHaveBeenCalled();
	});


	it("uses deliberate interaction recency for both worker order and age", () => {
		const at = "2026-07-05T00:00:00Z";
		const directed = {
			...session, id: "directed", title: "orchestrator directed",
			lastUserMessageAt: "2026-07-01T00:00:00Z", lastInteractionAt: at,
		};
		const human = {
			...session, id: "human", title: "human directed",
			lastUserMessageAt: "2026-07-03T00:00:00Z",
		};
		renderSidebar({ workspaces: [{ ...workspace, sessions: [human, directed] }] });
		const directedButton = screen.getByLabelText("Open orchestrator directed");
		const humanButton = screen.getByLabelText("Open human directed");
		expect(directedButton.compareDocumentPosition(humanButton) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(document.querySelector(`time[datetime="${at}"]`)).toHaveAttribute("datetime", at);
	});

	it("lists worker sessions by the user's last message, matching the row's message age", () => {
		// Agent activity bumps updatedAt, but must not reorder rows past the shown age.
		const busyAgent: WorkspaceSession = {
			...session,
			id: "proj-1-busy",
			title: "busy agent",
			createdAt: "2026-06-29T00:00:00Z",
			lastUserMessageAt: "2026-07-01T00:00:00Z",
			updatedAt: "2026-07-05T00:00:00Z",
		};
		const recentlyMessaged: WorkspaceSession = {
			...session,
			id: "proj-1-messaged",
			title: "recently messaged",
			createdAt: "2026-06-29T00:00:00Z",
			lastUserMessageAt: "2026-07-03T00:00:00Z",
			updatedAt: "2026-07-03T00:00:00Z",
		};
		const neverMessaged: WorkspaceSession = {
			...session,
			id: "proj-1-never-messaged",
			title: "never messaged",
			createdAt: "2026-07-02T00:00:00Z",
			updatedAt: "2026-07-06T00:00:00Z",
		};
		const invalidMessage: WorkspaceSession = {
			...session,
			id: "proj-1-invalid-message",
			title: "invalid message",
			createdAt: "2026-06-28T00:00:00Z",
			lastUserMessageAt: "not-a-timestamp",
			updatedAt: "2026-07-07T00:00:00Z",
		};
		const tieOlderUpdate: WorkspaceSession = {
			...session,
			id: "proj-1-tie-older",
			title: "tie older update",
			createdAt: "2026-06-27T00:00:00Z",
			updatedAt: "2026-06-27T00:00:00Z",
		};
		const tieNewerUpdate: WorkspaceSession = {
			...session,
			id: "proj-1-tie-newer",
			title: "tie newer update",
			createdAt: "2026-06-27T00:00:00Z",
			updatedAt: "2026-06-28T00:00:00Z",
		};
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [busyAgent, tieOlderUpdate, recentlyMessaged, invalidMessage, neverMessaged, tieNewerUpdate],
			}],
		});

		const sessionButtons = Array.from(document.querySelectorAll<HTMLButtonElement>('[data-session-row] button[aria-label^="Open "]'));
		expect(sessionButtons.map((button) => button.getAttribute("aria-label"))).toEqual([
			"Open recently messaged",
			"Open never messaged",
			"Open busy agent",
			"Open invalid message",
			"Open tie newer update",
			"Open tie older update",
		]);
	});

	it("navigates to the project board when a project with worker sessions is clicked and openOrchestratorOnProjectClick is off", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		// Click the project name text — it's inside SidebarMenuButton and bubbles up to onProjectClick.
		await user.click(screen.getByText("Project One"));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
	});

	it("opens the board, not the orchestrator, when an empty project row is clicked and openOrchestratorOnProjectClick is off", async () => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		renderSidebar({ workspaces: [{ ...workspace, sessions: [] }] });
		await userEvent.click(screen.getByText("Project One"));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
		expect(spawnMock).not.toHaveBeenCalled();
	});

	it("opens the existing orchestrator by default when a project row is clicked", async () => {
		const user = userEvent.setup();
		const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator, session] }], expandedProjectIds: [] });

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-orc" },
		});
		expect(spawnMock).not.toHaveBeenCalled();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "true");
	});

	it("spawns and opens the orchestrator by default when a project row without an orchestrator is clicked", async () => {
		const user = userEvent.setup();
		spawnMock.mockResolvedValue("proj-1-new-orc");
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		await user.click(screen.getByText("Project One"));

		await waitFor(() => expect(spawnMock).toHaveBeenCalledWith("proj-1", "sidebar"));
		await waitFor(() => expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-new-orc" },
		}));
	});

	it("collapses an expanded project when its orchestrator is already active under default project-click behavior", async () => {
		const user = userEvent.setup();
		const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-orc";
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator, session] }] });

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).not.toHaveBeenCalled();
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "false");
	});

	it("opens the orchestrator from an expanded project board without collapsing under default project-click behavior", async () => {
		const user = userEvent.setup();
		const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
		mockParams.projectId = "proj-1";
		mockParams.sessionId = undefined;
		renderSidebar({ workspaces: [{ ...workspace, sessions: [orchestrator, session] }] });

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-orc" },
		});
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "true");
	});

	it("falls back to the board when clicking a shared project with no orchestrator", async () => {
		const user = userEvent.setup();
		const shared: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-elsewhere", shared: { byName: "Alice" }, sessions: [session] };
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
		expect(spawnMock).not.toHaveBeenCalled();
	});

	it.each([false, true])("opens an empty project's orchestrator from its button when openOrchestratorOnProjectClick is off (existing: %s)", async (existing) => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
		spawnMock.mockResolvedValue(orchestrator.id);
		renderSidebar({ workspaces: [{ ...workspace, sessions: existing ? [orchestrator] : [] }] });
		await userEvent.click(screen.getByRole("button", { name: existing ? "Open Project One orchestrator" : "Spawn Project One orchestrator" }));
		await waitFor(() => expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: orchestrator.id },
		}));
		expect(spawnMock).toHaveBeenCalledTimes(existing ? 0 : 1);
	});

	it("lists a shared project's orchestrator for its guest and offers none of the owner's actions", async () => {
		const orchestrator: WorkspaceSession = { ...session, id: "shared-orc", workspaceId: "proj-1", kind: "orchestrator", title: "Shared orchestrator" };
		const shared: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-elsewhere", shared: { byName: "Alice" }, sessions: [orchestrator] };
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		await userEvent.click(await screen.findByText("Shared orchestrator"));
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "shared-orc" },
		});
		expect(screen.queryByRole("button", { name: "Project actions for Project One" })).toBeNull();
		await userEvent.click(screen.getByRole("button", { name: "Open Project One board" }));
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
		expect(spawnMock).not.toHaveBeenCalled();
	});

	it("never offers a guest to start an orchestrator in a shared project", () => {
		const shared: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-elsewhere", shared: {}, sessions: [session] };
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		expect(screen.queryByRole("button", { name: "Spawn Project One orchestrator" })).toBeNull();
		expect(screen.getByText("fix login")).toBeTruthy();
	});

	it("offers a guest no Archive on a session shared with them, and keeps it on the owner's own", async () => {
		const sharedSession: WorkspaceSession = { ...session, cloud: { orgId: "org-elsewhere", shared: true } };
		const shared: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-elsewhere", shared: {}, sessions: [sharedSession] };
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		expect(screen.getByText("fix login")).toBeTruthy();
		expect(screen.queryByRole("button", { name: "Archive session" })).toBeNull();
		cleanup();
		renderSidebar({ workspaces: [{ ...workspace, kind: "cloud", cloudOrgId: "org-mine", sessions: [{ ...session, cloud: { orgId: "org-mine" } }] }], expandedProjectIds: ["proj-1"] });
		expect(screen.getByRole("button", { name: "Archive session" })).toBeTruthy();
	});

	it("offers to move the owner's Cloud session to this computer, and not a guest's", async () => {
		const own: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-mine", sessions: [{ ...session, cloud: { orgId: "org-mine", createdByUserId: "user-me" } }] };
		renderSidebar({ workspaces: [own], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		const user = userEvent.setup();
		expect(await screen.findByRole("menuitem", { name: "Move to this computer…" })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Move to" })).toBeNull();
		act(() => useUiStore.setState({ developerMode: true }));
		await user.click(await screen.findByRole("menuitem", { name: "Move to" }));
		const here = await screen.findByRole("menuitem", { name: "This computer" });
		expect(screen.queryByRole("menuitem", { name: "Orchestrator Cloud" })).toBeNull();
		fireEvent.click(here);
		expect(useUiStore.getState().moveSessionTarget?.id).toBe(session.id);
		useUiStore.getState().closeMoveSession();
		cleanup();
		// A teammate's session in the same organization is theirs to move.
		const teammates: WorkspaceSummary = { ...own, sessions: [{ ...session, cloud: { orgId: "org-mine", createdByUserId: "user-other" } }] };
		renderSidebar({ workspaces: [teammates], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		expect((await screen.findAllByRole("menuitem")).length).toBeGreaterThan(0);
		expect(screen.queryByRole("menuitem", { name: "Move to" })).toBeNull();
		cleanup();
		// A Cloud that cannot push a session's branch cannot move it out.
		cloudMove.features = [];
		try {
			renderSidebar({ workspaces: [own], expandedProjectIds: ["proj-1"] });
			fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
			expect((await screen.findAllByRole("menuitem")).length).toBeGreaterThan(0);
			expect(screen.queryByRole("menuitem", { name: "Move to" })).toBeNull();
		} finally {
			cloudMove.features = ["session.branch"];
		}
		cleanup();
		const shared: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-elsewhere", shared: {}, sessions: [{ ...session, cloud: { orgId: "org-elsewhere", shared: true } }] };
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		expect(screen.queryByRole("menuitem", { name: "Move to" })).toBeNull();
	});

	it("offers Leave project on a project shared as a whole, from its ⋯ menu and right-click", async () => {
		useUiStore.setState({ leaveShareTarget: null });
		const shared: WorkspaceSummary = {
			...workspace, kind: "cloud", cloudOrgId: "org-elsewhere",
			shared: { byName: "Alice", wholeProject: { byName: "Alice", source: "direct" }, sessions: {} },
			sessions: [{ ...session, cloud: { orgId: "org-elsewhere", shared: true } }],
		};
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		await userEvent.click(screen.getByRole("button", { name: "Project actions for Project One" }));
		await openOrganize();
		const leave = await screen.findByRole("menuitem", { name: "Leave project" });
		// None of the owner's project actions come with it.
		expect(screen.queryByRole("menuitem", { name: "Delete Cloud project" })).toBeNull();
		await userEvent.click(leave);
		expect(useUiStore.getState().leaveShareTarget).toEqual({ kind: "project", orgId: "org-elsewhere", projectId: "proj-1", name: "Project One" });
		cleanup();
		useUiStore.setState({ leaveShareTarget: null });
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(document.querySelector('[data-project-id="proj-1"] [data-project-label]')!);
		await openOrganize();
		expect(await screen.findByRole("menuitem", { name: "Leave project" })).toBeTruthy();
	});

	it("offers no Leave project on the person's own projects or a local one", async () => {
		const ownCloud: WorkspaceSummary = { ...workspace, kind: "cloud", cloudOrgId: "org-mine", sessions: [session] };
		for (const candidate of [workspace, ownCloud]) {
			renderSidebar({ workspaces: [candidate], expandedProjectIds: ["proj-1"] });
			fireEvent.contextMenu(document.querySelector('[data-project-id="proj-1"] [data-project-label]')!);
			expect((await screen.findAllByRole("menuitem")).length).toBeGreaterThan(0);
			expect(screen.queryByRole("menuitem", { name: "Leave project" })).toBeNull();
			await openOrganize();
			expect(screen.queryByRole("menuitem", { name: "Leave project" })).toBeNull();
			cleanup();
		}
	});

	it("offers Leave project on a project only some of whose sessions are shared", async () => {
		useUiStore.setState({ leaveShareTarget: null });
		const sessionsOnly: WorkspaceSummary = {
			...workspace, kind: "cloud", cloudOrgId: "org-elsewhere",
			shared: { byName: "Alice", sessions: { [session.id]: { byName: "Alice" } } },
			sessions: [{ ...session, cloud: { orgId: "org-elsewhere", shared: true } }],
		};
		renderSidebar({ workspaces: [sessionsOnly], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(document.querySelector('[data-project-id="proj-1"] [data-project-label]')!);
		await openOrganize();
		await userEvent.click(await screen.findByRole("menuitem", { name: "Leave project" }));
		expect(useUiStore.getState().leaveShareTarget).toEqual({ kind: "project", orgId: "org-elsewhere", projectId: "proj-1", name: "Project One" });
	});

	it("hides Leave project once the control plane has said it can't leave shares", async () => {
		useLeaveShareSupportStore.setState({ unsupported: true });
		try {
			const shared: WorkspaceSummary = {
				...workspace, kind: "cloud", cloudOrgId: "org-elsewhere",
				shared: { wholeProject: { byName: "Alice" }, sessions: {} },
				sessions: [{ ...session, cloud: { orgId: "org-elsewhere", shared: true } }],
			};
			renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
			expect(screen.queryByRole("button", { name: "Project actions for Project One" })).toBeNull();
			fireEvent.contextMenu(document.querySelector('[data-project-id="proj-1"] [data-project-label]')!);
			expect((await screen.findAllByRole("menuitem")).length).toBeGreaterThan(0);
			expect(screen.queryByRole("menuitem", { name: "Leave project" })).toBeNull();
			await openOrganize();
			expect(screen.queryByRole("menuitem", { name: "Leave project" })).toBeNull();
		} finally {
			useLeaveShareSupportStore.setState({ unsupported: false });
		}
	});

	it("offers Leave session on a session shared on its own, and on one its whole project's share reaches", async () => {
		useUiStore.setState({ leaveShareTarget: null });
		const own: WorkspaceSession = { ...session, cloud: { orgId: "org-elsewhere", shared: true } };
		const shared: WorkspaceSummary = {
			...workspace, kind: "cloud", cloudOrgId: "org-elsewhere",
			shared: { sessions: { [session.id]: { byName: "Alice" } } }, sessions: [own],
		};
		renderSidebar({ workspaces: [shared], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		await userEvent.click(await screen.findByRole("menuitem", { name: "Leave session" }));
		expect(useUiStore.getState().leaveShareTarget).toEqual({
			kind: "session", orgId: "org-elsewhere", projectId: "proj-1", sessionId: session.id, name: "fix login",
		});
		cleanup();
		const viaProject: WorkspaceSummary = {
			...shared, shared: { wholeProject: { byName: "Alice" }, sessions: {} },
			sessions: [{ ...session, cloud: { orgId: "org-elsewhere", shared: true } }],
		};
		useUiStore.setState({ leaveShareTarget: null });
		renderSidebar({ workspaces: [viaProject], expandedProjectIds: ["proj-1"] });
		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		await userEvent.click(await screen.findByRole("menuitem", { name: "Leave session" }));
		expect(useUiStore.getState().leaveShareTarget).toMatchObject({ kind: "session", sessionId: session.id, projectId: "proj-1" });
	});

	it("keeps the owner's project actions on a project of their own", () => {
		renderSidebar({ workspaces: [{ ...workspace, kind: "cloud", cloudOrgId: "org-mine", sessions: [session] }], expandedProjectIds: ["proj-1"] });
		expect(screen.getByRole("button", { name: "Project actions for Project One" })).toBeTruthy();
		expect(screen.getByRole("button", { name: "Open Project One board" })).toBeTruthy();
	});

	it("returns to the project board from an orchestrator session without collapsing", async () => {
		const user = userEvent.setup();
		const orchestrator: WorkspaceSession = {
			...session,
			id: "proj-1-orc",
			title: "Orchestrator",
			kind: "orchestrator",
		};
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-orc";
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [orchestrator, session] }],
		});

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "proj-1" } });
		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "true");
	});

	it("collapses an expanded project when its board is already active", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		mockParams.projectId = "proj-1";
		mockParams.sessionId = undefined;
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [session] }],
		});

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();

		await user.click(screen.getByText("Project One"));

		expect(navigateMock).not.toHaveBeenCalled();
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "false");
	});

	it("keeps a collapsed project collapsed when opening its orchestrator, and its folder still expands it", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const orchestrator: WorkspaceSession = {
			...session,
			id: "proj-1-orc",
			title: "Orchestrator",
			kind: "orchestrator",
		};
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [orchestrator, session] }],
		});

		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "false");

		await user.click(screen.getByRole("button", { name: "Open Project One orchestrator" }));

		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-orc" },
		});
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "false");

		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(screen.getByText("Project One").closest("button")).toHaveAttribute("aria-expanded", "true");
	});

	it("starts a new project on the most preferred agent for every role", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/new-project");
		renderSidebar({ onCreateProject });

		await openLocalProjectSources(user);
		expect(screen.getByRole("dialog", { name: "New project" })).toBeInTheDocument();
		expect(window.ao!.app.chooseDirectory).not.toHaveBeenCalled();
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));

		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		expect(window.ao!.app.chooseDirectory).toHaveBeenCalledWith("Choose a project repository");
		const dialog = screen.getByRole("dialog", { name: "Set up project" });
		expect(dialog).toHaveAttribute("data-dialog-surface", "frame");
		expect(dialog).toHaveClass("left-[50%]", "top-[50%]", "translate-x-[-50%]", "translate-y-[-50%]");
		await user.click(screen.getByRole("button", { name: "Create and start" }));

		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith(
				expect.objectContaining({
					path: "/repo/new-project",
					workerAgent: "claude-code",
					orchestratorAgent: "claude-code",
					reviewerAgent: "claude-code",
				}),
			),
		);
	});

	it("opens an already registered project before agent setup", async () => {
		const user = userEvent.setup();
		useUiStore.getState().clearGlobalToast();
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/project-one/");
		renderSidebar();

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));

		await waitFor(() => expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId",
			params: { projectId: "proj-1" },
		}));
		expect(screen.queryByRole("dialog", { name: "Set up project" })).not.toBeInTheDocument();
		expect(postMock).not.toHaveBeenCalledWith("/api/v1/imports/validate", expect.anything());
		expect(useUiStore.getState().globalToasts).toHaveLength(1);
		expect(useUiStore.getState().globalToast).toMatchObject({
			title: "Project already added",
			body: "Opened the registered project for this folder.",
		});
	});

	it("clones a Git URL into the selected folder before starting agents", async () => {
		const user = userEvent.setup();
		const onCloneProject = vi.fn().mockResolvedValue(undefined) as CloneProjectHandler;
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo");
		renderSidebar({ onCloneProject, onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: "Import a repo" }));
		expect(await screen.findByRole("dialog", { name: "Clone a Git repository" })).toBeInTheDocument();

		await user.type(
			await screen.findByRole("textbox", { name: "Repository URL" }),
			"git@github.com:acme/web-app.git",
		);
		await user.click(screen.getByRole("button", { name: "Choose where to clone the repository" }));
		expect(window.ao!.app.chooseDirectory).toHaveBeenCalledWith({ title: "Choose where to clone the repository", defaultPath: "~/ao/projects" });
		await waitFor(() => expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled());
		await user.click(screen.getByRole("button", { name: "Continue" }));

		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create and start" }));
		await waitFor(() => expect(onCreateProject).toHaveBeenCalledWith(expect.objectContaining({
			path: "/repo/web-app",
			clonePreparationId: "prep-web-app",
			workerAgent: "claude-code",
			orchestratorAgent: "claude-code",
		})));
		expect(onCloneProject).not.toHaveBeenCalled();
	});

	it("creates the selected local repository after backing out of a clone", async () => {
		const user = userEvent.setup();
		const onCloneProject = vi.fn().mockResolvedValue(undefined) as CloneProjectHandler;
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi
			.fn()
			.mockResolvedValueOnce("/repo")
			.mockResolvedValueOnce("/repo/local-project");
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue({
			path: "/repo/local-project",
			repos: [
				{
					name: "local-project",
					path: "/repo/local-project",
					relativePath: ".",
					branch: "main",
					remote: "origin",
					hasRemote: true,
					status: "ok",
				},
			],
		});
		renderSidebar({ onCloneProject, onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: "Import a repo" }));
		await user.type(
			await screen.findByRole("textbox", { name: "Repository URL" }),
			"git@github.com:acme/web-app.git",
		);
		await user.click(screen.getByRole("button", { name: "Choose where to clone the repository" }));
		await waitFor(() => expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled());
		await user.click(await screen.findByRole("button", { name: "Continue" }));

		await user.click(await screen.findByRole("button", { name: "Back to clone details" }));
		await user.click(await screen.findByRole("button", { name: "Back to code source" }));
		await user.click(await screen.findByRole("button", { name: /^Open a local folder$/i }));

		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create and start" }));

		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith(
				expect.objectContaining({
					path: "/repo/local-project",
					workerAgent: "claude-code",
					orchestratorAgent: "claude-code",
				}),
			),
		);
		expect(onCloneProject).not.toHaveBeenCalled();
	});

	it("prioritizes authorized project agents by preferred agent order", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/new-project");
		mockAgentReadinessResponse({
			data: {
				agents: [
					agentReadiness("goose", "Goose"),
					agentReadiness("devin", "Devin"),
					agentReadiness("aider", "Aider"),
					agentReadiness("opencode", "OpenCode"),
					agentReadiness("cursor", "Cursor"),
				],
			},
			error: undefined,
		});
		renderSidebar({ onCreateProject, seedAgents: false });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));
		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		expect(screen.queryByRole("combobox", { name: "Worker agent" })).not.toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Create and start" }));
		// Cursor leads AO's priority among these but is not an unattended-safe
		// reviewer; OpenCode is the best one installed, so it reviews.
		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith(
				expect.objectContaining({
					workerAgent: "cursor",
					orchestratorAgent: "cursor",
					reviewerAgent: "opencode",
				}),
			),
		);
	});

	it("opens the agent sheet after project validation", async () => {
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		renderSidebar({ onCreateProject, onInitializeProject });
		const user = await openCreateProjectDialog("/repo/new-project", { path: "/repo/new-project", repos: [] });

		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		expect(onInitializeProject).not.toHaveBeenCalled();
		await user.click(screen.getByRole("button", { name: "Create and start" }));
		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
	});

	it("opens agent setup for a validated project folder nested inside a parent repo", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/parent/universe");
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue({
			path: "/repo/parent/universe",
			repos: [],
			setupWarning:
				"Selected folder is inside an existing Git repository at /repo/parent. Orchestrator will initialize this folder as a separate repository.",
		});
		renderSidebar({ onCreateProject, onInitializeProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));

		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		expect(onInitializeProject).not.toHaveBeenCalled();
		expect(onCreateProject).not.toHaveBeenCalled();

		await user.click(screen.getByRole("button", { name: "Create and start" }));
		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
	});

	it("shows repository initialization recovery for git repos with no commits", async () => {
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		renderSidebar({ onCreateProject, onInitializeProject });
		const user = await openCreateProjectDialog("/repo/unborn", {
			path: "/repo/unborn",
			repos: [
				{
					name: "unborn",
					path: "/repo/unborn",
					relativePath: ".",
					branch: "HEAD",
					remote: "",
					hasRemote: false,
					status: "error",
					reason: "Repository must have at least one commit.",
				},
			],
		});
		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create and start" }));
		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
	});

	it("does not initialize Git when the project creation is cancelled", async () => {
		const onCreateProject = vi
			.fn()
			.mockRejectedValueOnce(
				codedError("This folder is not a Git repository.", "NOT_A_GIT_REPO"),
			) as unknown as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		renderSidebar({ onCreateProject, onInitializeProject });
		const user = await openCreateProjectDialog("/repo/new-project", { path: "/repo/new-project", repos: [] });
	await user.click(screen.getByRole("button", { name: "Close project agents dialog" }));
		expect(onInitializeProject).not.toHaveBeenCalled();
		expect(screen.queryByRole("dialog", { name: "Set up project" })).not.toBeInTheDocument();
	});

	it("does not initialize Git a second time after validation", async () => {
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockRejectedValue(new Error("git init failed")) as InitializeProjectHandler;
		renderSidebar({ onCreateProject, onInitializeProject });
		const user = await openCreateProjectDialog("/repo/new-project", { path: "/repo/new-project", repos: [] });
		await user.click(screen.getByRole("button", { name: "Create and start" }));
		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
		expect(onInitializeProject).not.toHaveBeenCalled();
	});

	it("can create a workspace project from the project add flow", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		renderSidebar({ onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));

		expect(window.ao!.app.chooseDirectory).toHaveBeenCalledWith("Choose a workspace folder");
		await screen.findByRole("dialog", { name: "Import workspace" });
		await user.click(screen.getByRole("button", { name: "Continue" }));
		await user.click(screen.getByRole("button", { name: "Create workspace and start" }));

		// The project starts on the most preferred ready agent; no picker in the sheet.
		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith({
				path: "/repo/workspace",
				workerAgent: "claude-code",
				orchestratorAgent: "claude-code",
				reviewerAgent: "claude-code",
				asWorkspace: true,
			}),
		);
	});

	it("does not run single-repo Git setup recovery for workspace imports", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi
			.fn()
			.mockRejectedValueOnce(
				codedError("This folder is not a Git repository.", "NOT_A_GIT_REPO"),
			) as unknown as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		renderSidebar({ onCreateProject, onInitializeProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		await screen.findByRole("dialog", { name: "Import workspace" });
		await user.click(screen.getByRole("button", { name: "Continue" }));
		await user.click(screen.getByRole("button", { name: "Create workspace and start" }));

		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
		expect(onInitializeProject).not.toHaveBeenCalled();
		await waitFor(() => expect(useUiStore.getState().globalToast?.body).toBe("This folder is not a Git repository."));
		expect(screen.queryByText(/Import failed · workspace not registered/i)).not.toBeInTheDocument();
		expect(window.ao!.app.checkAncestorRepo).toHaveBeenCalledWith("/repo/workspace");
		expect(window.ao!.app.scanImportFolder).toHaveBeenCalledTimes(2);
	});

	it("shows detected repository validation when workspace import fails", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockRejectedValue(new Error("workspace not registered")) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/Users/test/dev/acme");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		postMock.mockImplementation(async (path: string, options?: { body?: { importKind?: string; path?: string } }) => {
			if (path === "/api/v1/imports/validate") {
				return {
					data: importValidation(options?.body?.path ?? "/Users/test/dev/acme", {
						childRepos: [repoStatus("/Users/test/dev/acme/api", { isRepo: true, hasCommit: true, hasOrigin: true })],
					}),
					error: undefined,
				};
			}
			return { data: undefined, error: undefined };
		});
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValueOnce({
			path: "/Users/test/dev/acme",
			repos: [],
		}).mockResolvedValueOnce({
			path: "/Users/test/dev/acme",
			repos: [
				{
					name: "web",
					path: "/Users/test/dev/acme/web",
					relativePath: "web",
					branch: "HEAD",
					remote: "",
					hasRemote: false,
					status: "error",
					reason: "Repository name is reserved by Orchestrator.",
				},
				{
					name: "api",
					path: "/Users/test/dev/acme/api",
					relativePath: "api",
					branch: "main",
					remote: "git@github.com:acme/api.git",
					hasRemote: true,
					status: "ok",
				},
			],
		});
		renderSidebar({ onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		await screen.findByRole("dialog", { name: "Import workspace" });
		await user.click(screen.getByRole("button", { name: "Continue" }));
		await user.click(screen.getByRole("button", { name: "Create workspace and start" }));

		await waitFor(() => expect(useUiStore.getState().globalToast?.body).toBe("workspace not registered"));
		expect(screen.queryByText(/Import failed · workspace not registered/i)).not.toBeInTheDocument();
		expect(screen.queryByText("workspace not registered")).not.toBeInTheDocument();
		expect(window.ao!.app.checkAncestorRepo).toHaveBeenCalledWith("/Users/test/dev/acme");
		expect(window.ao!.app.scanImportFolder).toHaveBeenCalledTimes(2);
	});

	it("blocks workspace import when no child repository is initialized", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockRejectedValue(new Error("workspace not registered")) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		postMock.mockImplementation(async (path: string, options?: { body?: { importKind?: string; path?: string } }) => {
			if (path === "/api/v1/imports/validate") {
				return {
					data: importValidation(options?.body?.path ?? "/repo/workspace", {
						isValid: false,
						blockingErrors: ["WORKSPACE_CHILD_REPO_REQUIRED"],
						nextStep: "error",
					}),
					error: undefined,
				};
			}
			return { data: undefined, error: undefined };
		});
		renderSidebar({ onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		expect(screen.getByText("Importing a workspace requires at least one direct child Git repository that already has a commit and an origin remote. You can import this folder as a project instead.")).toBeInTheDocument();
		expect(screen.queryByText("No repositories detected in this folder.")).not.toBeInTheDocument();
		expect(screen.queryByText("/repo/workspace")).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Continue" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Import as project" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Cancel" })).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Back" }));
		expect(screen.getByRole("dialog", { name: "New project" })).toBeInTheDocument();
		expect(onCreateProject).not.toHaveBeenCalled();
	});

	it("imports a workspace without initialized repositories that need fixes", async () => {
		const user = userEvent.setup();
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		postMock.mockImplementation(async (path: string, options?: { body?: { importKind?: string; path?: string } }) => {
			if (path === "/api/v1/imports/validate") {
				return {
					data: importValidation(options?.body?.path ?? "/repo/workspace", {
						childRepos: [
							repoStatus("/repo/workspace/api", { isRepo: true, hasCommit: true, hasOrigin: true }),
							repoStatus("/repo/workspace/unborn", { isRepo: true, requiredActions: ["git_commit", "set_remote"] }),
							repoStatus("/repo/workspace/no-remote", { isRepo: true, hasCommit: true, requiredActions: ["set_remote"] }),
						],
						nextStep: "prepare_git",
					}),
					error: undefined,
				};
			}
			return { data: undefined, error: undefined };
		});
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue({
			path: "/repo/workspace",
			repos: [
				{ name: "api", path: "/repo/workspace/api", relativePath: "api", branch: "main", remote: "origin", hasRemote: true, status: "ok" },
				{ name: "unborn", path: "/repo/workspace/unborn", relativePath: "unborn", branch: "", remote: "", hasRemote: false, status: "ok", needsGitInit: true },
				{ name: "no-remote", path: "/repo/workspace/no-remote", relativePath: "no-remote", branch: "main", remote: "", hasRemote: false, status: "ok", needsGitInit: true },
			],
		});
		renderSidebar({ onCreateProject: vi.fn().mockResolvedValue(undefined) as CreateProjectHandler });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		await screen.findByRole("dialog", { name: "Import workspace" });

		expect(screen.getByText("unborn")).toBeInTheDocument();
		expect(screen.queryByText("Set an origin remote for the child repositories marked below before importing this workspace.")).not.toBeInTheDocument();
		expect(screen.getByText("The 2 repositories marked below have no commit or origin remote yet. Orchestrator will import this workspace without them, and agents will not work in them.")).toBeInTheDocument();
		expect(screen.getByText("Git setup needed · Not included")).toBeInTheDocument();
		expect(screen.getByText("No remote · Not included")).toBeInTheDocument();
		expect(screen.queryByRole("dialog", { name: "Prepare project" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled();
		expect(screen.queryByRole("button", { name: /Set up|Hide setup/i })).not.toBeInTheDocument();
		expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
	});

	it("blocks workspace repositories until their remotes are configured", async () => {
		const user = userEvent.setup();
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		postMock.mockImplementation(async (path: string, options?: { body?: { importKind?: string; path?: string } }) => {
			if (path === "/api/v1/imports/validate") {
				return {
					data: importValidation(options?.body?.path ?? "/repo/workspace", {
						childRepos: [repoStatus("/repo/workspace/temp", { isRepo: true, hasCommit: true, requiredActions: ["set_remote"] })],
						nextStep: "prepare_git",
					}),
					error: undefined,
				};
			}
			return { data: undefined, error: undefined };
		});
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue({
			path: "/repo/workspace",
			repos: [{ name: "temp", path: "/repo/workspace/temp", relativePath: "temp", branch: "main", remote: "", hasRemote: false, isRepo: true, hasCommit: true, status: "ok", needsGitInit: false }],
		});
		renderSidebar({ onCreateProject: vi.fn().mockResolvedValue(undefined) as CreateProjectHandler });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		expect(screen.getByRole("dialog", { name: "Import workspace" })).toBeInTheDocument();
		expect(screen.getByText("temp")).toBeInTheDocument();
		expect(screen.getByText("Set an origin remote for the child repositories marked below before importing this workspace.")).toBeInTheDocument();
		expect(screen.queryByRole("textbox", { name: "Origin remote URL" })).not.toBeInTheDocument();
		expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: /Set up|Hide setup/i })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
	});

	it("offers project import when all workspace children are plain folders", async () => {
		const user = userEvent.setup();
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		postMock.mockResolvedValue({
				data: importValidation("/repo/workspace", {
					isValid: false,
					blockingErrors: ["WORKSPACE_CHILD_REPO_REQUIRED"],
					root: repoStatus("/repo/workspace", { needsGitInit: true, requiredActions: ["git_init", "git_commit", "set_remote"] }),
					nextStep: "error",
				}),
				error: undefined,
		});
		window.ao!.app.scanImportFolder = vi.fn().mockResolvedValue({
			path: "/repo/workspace",
			repos: [
				{ name: "app", path: "/repo/workspace/app", relativePath: "app", branch: "", remote: "", hasRemote: false, isRepo: false, hasCommit: false, status: "ok", needsGitInit: true },
				{ name: "docs", path: "/repo/workspace/docs", relativePath: "docs", branch: "", remote: "", hasRemote: false, isRepo: false, hasCommit: false, status: "ok", needsGitInit: true },
			],
		});
		renderSidebar({ onCreateProject: vi.fn().mockResolvedValue(undefined) as CreateProjectHandler });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		expect(screen.queryByRole("button", { name: "Continue" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Import as project" })).toBeInTheDocument();
		expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
	});

	it("does not rescan folders for non-validation create failures", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockRejectedValue(new Error("Orchestrator daemon is not ready.")) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/workspace");
		window.ao!.app.checkAncestorRepo = vi.fn().mockResolvedValue(undefined);
		renderSidebar({ onCreateProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		await screen.findByRole("dialog", { name: "Import workspace" });
		await user.click(screen.getByRole("button", { name: "Continue" }));
		await user.click(screen.getByRole("button", { name: "Create workspace and start" }));

		await waitFor(() => expect(useUiStore.getState().globalToast).toMatchObject({
			title: "Project setup failed",
			body: "Orchestrator daemon is not ready.",
		}));
		expect(screen.getByRole("dialog", { name: "New project" })).toBeInTheDocument();
		// The initial folder validation is required by the import step. The
		// non-validation create failure must not trigger a second scan.
		expect(window.ao!.app.checkAncestorRepo).toHaveBeenCalledWith("/repo/workspace");
		expect(window.ao!.app.scanImportFolder).toHaveBeenCalledTimes(1);
	});

	it("shows ancestor repo warning in agent sheet for workspace inside existing repo", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue({
			data: { project: { id: "ws-1", name: "My Workspace", kind: "workspace", path: "/repo/inner" } },
			error: null,
		}) as unknown as CreateProjectHandler;
		const onInitializeProject = vi.fn().mockResolvedValue(undefined) as InitializeProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/inner");
		window.ao!.app.checkAncestorRepo = vi
			.fn()
			.mockResolvedValue(
				"Selected folder is inside an existing Git repository at /repo. Orchestrator will initialize this folder as a separate repository.",
			);
		renderSidebar({ onCreateProject, onInitializeProject });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a workspace$/i }));
		await screen.findByRole("dialog", { name: "Import workspace" });
		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(
			screen.getByText(
				"Selected folder is inside an existing Git repository at /repo. Orchestrator will initialize this folder as a separate repository.",
			),
		).toBeInTheDocument();
		expect(
			screen.getByText(
				"If this folder needs Git setup, Orchestrator will initialize it and create the first commit before starting.",
			),
		).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create workspace and start" }));

		await waitFor(() => expect(onCreateProject).toHaveBeenCalledTimes(1));
		expect(onCreateProject).toHaveBeenCalledWith(
			expect.objectContaining({ path: "/repo/inner", asWorkspace: true }),
		);
		expect(onInitializeProject).not.toHaveBeenCalled();
		expect(window.ao!.app.checkAncestorRepo).toHaveBeenCalledWith("/repo/inner");
	});

	it("opens global settings from the footer menu when no project is selected", async () => {
		const user = userEvent.setup();
		renderSidebar();

		await user.click(screen.getByRole("button", { name: /project actions/i }));

		expect(await screen.findByRole("menuitem", { name: /settings/i })).toBeInTheDocument();
	});

	it("skips agents that are missing or signed out when picking the project's agent", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/new-project");
		mockAgentReadinessResponse({
			data: {
				agents: [
					agentReadiness("cursor", "Cursor", { authentication: "unauthorized" }),
					agentReadiness("aider", "Aider", { installation: "not_installed", authentication: "unknown" }),
					agentReadiness("opencode", "OpenCode"),
				],
			},
			error: undefined,
		});
		renderSidebar({ onCreateProject, seedAgents: false });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));
		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create and start" }));

		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith(expect.objectContaining({
				workerAgent: "opencode",
				orchestratorAgent: "opencode",
				reviewerAgent: "opencode",
			})),
		);
	});

	it("waits for the agent catalog before choosing the project's agent", async () => {
		const user = userEvent.setup();
		const onCreateProject = vi.fn().mockResolvedValue(undefined) as CreateProjectHandler;
		window.ao!.app.chooseDirectory = vi.fn().mockResolvedValue("/repo/new-project");
		let resolveAgents!: (value: {
			data: { agents: ReturnType<typeof agentReadiness>[] };
			error: undefined;
		}) => void;
		mockAgentReadinessResponse(
			new Promise((resolve) => {
				resolveAgents = resolve;
			}),
		);
		renderSidebar({ onCreateProject, seedAgents: false });

		await openLocalProjectSources(user);
		await user.click(screen.getByRole("button", { name: /^Open a local folder$/i }));
		expect(await screen.findByRole("dialog", { name: "Set up project" })).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Create and start" }));
		expect(onCreateProject).not.toHaveBeenCalled();

		resolveAgents({
			data: {
				agents: [agentReadiness("codex", "Codex")],
			},
			error: undefined,
		});

		await waitFor(() =>
			expect(onCreateProject).toHaveBeenCalledWith({
				path: "/repo/new-project",
				workerAgent: "codex",
				orchestratorAgent: "codex",
				reviewerAgent: "codex",
				trackerIntake: undefined,
				asWorkspace: false,
			}),
		);
	});

	it("opens settings when the footer Settings button is clicked", async () => {
		const user = userEvent.setup();
		renderSidebar();
		await user.click(screen.getAllByRole("button", { name: "Settings" })[0]);
		expect(useUiStore.getState().settingsModal).toEqual({ scope: "global" });
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("mounts a fresh collapsed footer rail instead of reusing the Settings Back row when closing Settings", async () => {
		// Regression: both branches of SidebarFooter previously returned unkeyed
		// two-div fragments, so leaving Settings reused the opaque Back row div
		// as the opacity-0 collapsed rail div, triggering transition-opacity 1->0
		// and flashing the centered Settings icon in the middle of the footer.
		const user = userEvent.setup();
		renderSidebar({ withSettingsProvider: true });

		await user.click(screen.getAllByRole("button", { name: "Settings" })[0]);
		const backButton = await screen.findByRole("button", { name: "Back" });
		const settingsBackRow = backButton.parentElement;
		expect(settingsBackRow).not.toBeNull();

		await user.click(backButton);
		await waitFor(() => expect(useUiStore.getState().settingsModal).toBeNull());

		const settingsButtons = Array.from(document.querySelectorAll<HTMLButtonElement>('button[aria-label="Settings"]'));
		const collapsedRailSettings = settingsButtons.find((button) => !button.textContent?.includes("Settings"));
		const collapsedRailContainer = collapsedRailSettings?.closest('[aria-hidden="true"]');
		expect(collapsedRailContainer).toBeInTheDocument();
		expect(collapsedRailContainer).not.toBe(settingsBackRow);
	});

	it("has no bell without the Notifications revamp", () => {
		renderSidebar();
		expect(screen.queryByTestId("notification-bell")).not.toBeInTheDocument();
	});

	it("keeps one bell in the footer, in Settings and in the collapsed rail with the Notifications revamp", async () => {
		useUiStore.setState({ developerMode: true, notificationsRevamp: true });
		const user = userEvent.setup();
		renderSidebar({ withSettingsProvider: true });
		const bell = () => screen.getByTestId("notification-bell");
		expect(bell().closest("[data-sidebar-footer-expanded]")).not.toBeNull();

		await user.click(screen.getAllByRole("button", { name: "Settings" })[0]);
		await screen.findByRole("button", { name: "Back" });
		expect(bell().closest("[data-sidebar-footer-expanded]")).not.toBeNull();
		cleanup();
		useUiStore.setState({ settingsModal: null });

		renderSidebar({ initialOpen: false });
		expect(bell().closest("[data-sidebar-rail-footer]")).not.toBeNull();
		useUiStore.setState({ developerMode: false, notificationsRevamp: false });
	});

	it("opens the Mobile settings page from the footer and starts pairing", async () => {
		const user = userEvent.setup();
		renderSidebar();
		await user.click((await screen.findAllByRole("button", { name: "Mobile" }))[0]);
		await user.click(await screen.findByRole("menuitem", { name: "Connect mobile" }));
		expect(useUiStore.getState().settingsModal).toEqual({ scope: "global", section: "mobile", startPairing: true });
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("always shows the Mobile menu", () => {
		renderSidebar();

		expect(screen.getByRole("button", { name: "Mobile" })).toBeVisible();
	});

	it("keeps Stay Awake inside the Mobile menu", async () => {
		const user = userEvent.setup();
		renderSidebar();

		expect(screen.queryByRole("button", { name: "Stay Awake" })).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Mobile" }));
		const awake = await screen.findByTestId("awake-menu-item");
		expect(awake).toHaveTextContent("Stay Awake");
		// A switch row, not a nested control: the row itself carries the checked state.
		expect(awake).toHaveAttribute("role", "menuitemcheckbox");
		expect(awake).toHaveAttribute("aria-checked", "false");
		expect(within(awake).queryByRole("switch")).not.toBeInTheDocument();
	});

	it("opens the command palette when Search is clicked", async () => {
		const user = userEvent.setup();
		renderSidebar();
		expect(useUiStore.getState().isCommandPaletteOpen).toBe(false);
		await user.click(screen.getByRole("button", { name: /Search/ }));
		expect(useUiStore.getState().isCommandPaletteOpen).toBe(true);
		expect(screen.getByRole("button", { name: /Search/ })).toHaveTextContent(/(?:⌘ |Ctrl\+)K/);
		expect(screen.getByRole("button", { name: /Search/ }).querySelector('[data-trailing-tone="shortcut"]')).toHaveClass("text-muted-foreground");
	});

	it("defers opening the palette until the Search click has been dispatched", async () => {
		renderSidebar();
		fireEvent.click(screen.getByRole("button", { name: /Search/ }));
		// Still closed inside the click's task: the palette dialog must not mount
		// while the pointer sequence that opened it is still being handled.
		expect(useUiStore.getState().isCommandPaletteOpen).toBe(false);
		await act(async () => {});
		expect(useUiStore.getState().isCommandPaletteOpen).toBe(true);
	});

	it("shows the project name and context in the ConfirmDialog description", async () => {
		const user = userEvent.setup();
		renderSidebar();

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Remove project" }));

		const dialog = await screen.findByRole("dialog", { name: "Remove project" });
		expect(dialog).toHaveTextContent("Project One");
		expect(dialog).toHaveTextContent("live sessions");
		expect(dialog).toHaveTextContent("repository folder");
	});

	it("names a Cloud project's removal as a permanent delete, unlike a local one", async () => {
		const user = userEvent.setup();
		const cloudProject: WorkspaceSummary = { ...workspace, id: "cloud-1", name: "Cloud One", kind: "cloud", cloudOrgId: "org-1", path: "", sessions: [] };
		const onRemoveProject = renderSidebar({ workspaces: [cloudProject] });

		await user.click(screen.getByLabelText("Project actions for Cloud One"));
		await openOrganize();
		expect(screen.queryByRole("menuitem", { name: "Remove project" })).not.toBeInTheDocument();
		await user.click(await screen.findByRole("menuitem", { name: "Delete project" }));

		const dialog = await screen.findByRole("dialog", { name: "Delete project" });
		expect(dialog).toHaveTextContent("This will permanently delete Cloud One");
		// No grey explainer under the lead: it said what the lead already says.
		expect(dialog).not.toHaveTextContent("sandboxes");
		expect(within(dialog).queryByRole("button", { name: "Remove" })).not.toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: "Delete permanently" }));
		await waitFor(() => expect(onRemoveProject).toHaveBeenCalledWith("cloud-1", true));
	});

	it("offers no Delete project on a Cloud project someone else shared: only its own organization deletes it", async () => {
		const user = userEvent.setup();
		const sharedProject: WorkspaceSummary = { ...workspace, id: "their-cloud", name: "Their Cloud", kind: "cloud", cloudOrgId: "org-2", path: "", sessions: [], shared: { source: "link" } };
		renderSidebar({ workspaces: [sharedProject] });

		// The guest's row has no project ⋮ menu; its right-click menu is the way in.
		expect(screen.queryByLabelText("Project actions for Their Cloud")).toBeNull();
		const row = document.querySelector('li[data-project-id="their-cloud"]') as HTMLElement;
		fireEvent.contextMenu(within(row).getAllByText("Their Cloud")[0]!);
		await openOrganize();
		expect(await screen.findByRole("menuitem", { name: /Pin to top/ })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Delete project" })).not.toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Remove project" })).not.toBeInTheDocument();
		await user.keyboard("{Escape}");
	});

	it("warns when removing a project would hide open pull requests", async () => {
		const user = userEvent.setup();
		const workspaceWithPullRequests = {
			...workspace,
			sessions: [
				{ ...session, prs: [sidebarPR()] },
				{
					...session,
					id: "proj-1-2",
					prs: [
						sidebarPR(),
						sidebarPR({ number: 8, state: "draft", url: "https://github.com/acme/project-one/pull/8" }),
						sidebarPR({ number: 9, state: "merged", url: "https://github.com/acme/project-one/pull/9" }),
					],
				},
			],
		};
		renderSidebar({ workspaces: [workspaceWithPullRequests] });

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Remove project" }));

		expect(await screen.findByRole("dialog", { name: "Remove project" })).toHaveTextContent(
			"2 open pull requests belong to this project. Removing it will hide those pull requests from Orchestrator, but will not close them.",
		);
	});

	it("nests a stacked session under the session whose PR it is based on", () => {
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [
					{ ...session, id: "proj-1-top", title: "settings page", prs: [sidebarPR({ number: 8, stackParent: 7 })] },
					{ ...session, id: "proj-1-base", title: "fix login", prs: [sidebarPR({ number: 7 })] },
				],
			}],
		});
		const rows = within(screen.getByTestId("session-list-proj-1")).getAllByRole("treeitem", { name: /^Open / });
		expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual(["Open fix login · Bottom of a PR stack", "Open settings page · Stacked on #7"]);
		expect(screen.getByRole("treeitem", { name: "Open settings page · Stacked on #7" })).toBeInTheDocument();
		expect(screen.getAllByTestId("sidebar-stack-elbow")).toHaveLength(1);
	});

	it("renames a session inline by double-clicking its name", async () => {
		const user = userEvent.setup();
		const workspaceWithSession = { ...workspace, sessions: [session] };
		renderSidebar({ workspaces: [workspaceWithSession] });

		await user.dblClick(screen.getByRole("treeitem", { name: "Open fix login" }));
		expect(navigateMock).toHaveBeenCalledTimes(1);
		const input = screen.getByLabelText("Rename fix login");
		await user.clear(input);
		await user.type(input, "polish login{Enter}");

		await waitFor(() => expect(renameSessionMock).toHaveBeenCalledWith("proj-1-1", "polish login"));
		expect(navigateMock).toHaveBeenCalledTimes(1);
	});

	it("still opens a session after an unpaired single click", async () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.click(screen.getByRole("treeitem", { name: "Open fix login" }), { detail: 1 });
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId/sessions/$sessionId",
			params: { projectId: "proj-1", sessionId: "proj-1-1" },
		});
	});

	it("starts the same inline rename from the session context menu", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		const renameItem = await screen.findByRole("menuitem", { name: "Rename fix login" });
		const menu = renameItem.closest('[role="menu"]');
		if (!menu) throw new Error("Session context menu not found");
		await within(menu as HTMLElement).findByRole("menuitem", { name: "Open in" });
		// Each row's label, without its key hint; the hint is the row's letter.
		const label = (item: Element) =>
			[...item.childNodes].filter((node) => !(node instanceof Element && node.matches('[data-slot="menu-shortcut"]'))).map((node) => node.textContent).join("");
		expect(within(menu as HTMLElement).getAllByRole("menuitem").map((item) => [label(item), item.getAttribute("aria-keyshortcuts")])).toEqual([
			["Open in", null],
			["Copy path", "C"],
			["Rename", "R"],
			["Pin session", "P"],
			["Fork session", "F"],
			["Move to cloud…", null],
			["Copy session link", null],
			["Archive session", "A"],
		]);
		expect(label(renameItem)).toBe("Rename");
		expect(renameItem.querySelector("svg")).toBeInTheDocument();
		await user.click(renameItem);

		expect(screen.getByRole("textbox", { name: "Rename fix login" })).toHaveFocus();
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("runs a session menu row from its letter while the menu is open", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		const menu = (await screen.findByRole("menuitem", { name: "Rename fix login" })).closest('[role="menu"]') as HTMLElement;
		await waitFor(() => expect(menu).toContainElement(document.activeElement as HTMLElement));
		await user.keyboard("r");

		expect(await screen.findByRole("textbox", { name: "Rename fix login" })).toBeInTheDocument();
		expect(screen.queryByRole("menu")).not.toBeInTheDocument();
	});

	it("lists every open target in the editor row's submenu", async () => {
		const user = userEvent.setup();
		const open = vi.spyOn(aoBridge.editorHandoff, "open");
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		await user.click(await screen.findByRole("menuitem", { name: "Open in" }));
		const finder = await screen.findByRole("menuitem", { name: "Finder" });
		const submenu = finder.closest('[role="menu"]');
		if (!submenu) throw new Error("Editor submenu not found");
		expect(within(submenu as HTMLElement).getAllByRole("menuitem").map((item) => item.textContent)).toEqual([
			"Cursor",
			"Finder",
			"Terminal",
		]);
		// A synthetic pointer path from the trigger to the item can close the submenu
		// in jsdom (no layout for Radix's pointer-grace area), so select directly.
		fireEvent.click(finder);

		await waitFor(() => expect(open).toHaveBeenCalledWith({ sessionId: "proj-1-1", targetId: "file-manager" }));
		open.mockRestore();
	});

	it("asks before archiving from the session context menu", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		await user.click(await screen.findByRole("menuitem", { name: "Archive session" }));

		expect(await screen.findByRole("dialog")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Confirm, archive session" })).toBeInTheDocument();
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("does not open the project menu when the session menu is right-clicked", async () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		fireEvent.contextMenu(screen.getByRole("treeitem", { name: "Open fix login" }));
		const renameItem = await screen.findByRole("menuitem", { name: "Rename fix login" });
		fireEvent.contextMenu(renameItem);

		expect(screen.queryByRole("menuitem", { name: "Project settings" })).not.toBeInTheDocument();
		expect(screen.getAllByRole("menu")).toHaveLength(1);
	});

	it("caps the inline rename input at 100 characters", async () => {
		const user = userEvent.setup();
		const workspaceWithSession = { ...workspace, sessions: [session] };
		renderSidebar({ workspaces: [workspaceWithSession] });

		await user.dblClick(screen.getByText("fix login"));
		expect(screen.getByLabelText("Rename fix login")).toHaveAttribute("maxlength", "100");
	});

	it("renders rename as an unboxed inline label editor", async () => {
		const user = userEvent.setup();
		const lastUserMessageAt = "2026-06-29T23:55:00Z";
		mockParams.sessionId = session.id;
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [{ ...session, lastUserMessageAt }] }],
		});

		await user.dblClick(screen.getByText("fix login"));
		const input = screen.getByLabelText("Rename fix login");
		const time = input.parentElement?.querySelector("time");

		expect(input).toHaveAttribute("data-session-inline-editor");
		expect(input).toHaveClass("border-0", "bg-transparent!", "p-0", "ring-0");
		expect(input).not.toHaveClass("rounded-xs", "border-accent", "px-1", "focus-visible:ring-1");
		expect(input.parentElement).toHaveAttribute("data-session-row");
		expect(input.parentElement?.className).toContain("group/nav-row");
		expect(input.parentElement).toHaveClass("text-foreground", "pr-1");
		expect(input.parentElement).not.toHaveClass("bg-interactive-active");
		const highlight = input.parentElement?.querySelector("[data-nav-row-highlight]");
		expect(highlight).toBeTruthy();
		expect(highlight?.className).toMatch(/bg-interactive-active/);
		expect(highlight?.className).toMatch(/opacity-100/);
		expect(time).toHaveAttribute("data-session-message-age", "");
		expect(time).toHaveAttribute("datetime", lastUserMessageAt);
		expect(time).toHaveClass("font-sans", "tabular-nums");
		expect(time).not.toHaveClass("font-mono");
	});

	it("offers F2 as a keyboard rename path", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const openSession = screen.getByLabelText("Open fix login");
		expect(openSession).toHaveAttribute("aria-keyshortcuts", "F2");
		openSession.focus();
		await user.keyboard("{F2}");

		expect(screen.getByLabelText("Rename fix login")).toHaveFocus();
	});

	it("retains a double-tap rename path for touch", () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const label = screen.getByText("fix login");
		fireEvent.pointerUp(label, { pointerType: "touch" });
		fireEvent.pointerUp(label, { pointerType: "touch" });

		expect(screen.getByLabelText("Rename fix login")).toBeInTheDocument();
	});

	it("cancels the inline rename on Escape without calling the daemon", async () => {
		const user = userEvent.setup();
		const workspaceWithSession = { ...workspace, sessions: [session] };
		renderSidebar({ workspaces: [workspaceWithSession] });

		await user.dblClick(screen.getByText("fix login"));
		const input = screen.getByLabelText("Rename fix login");
		await user.clear(input);
		await user.type(input, "discard me{Escape}");

		expect(renameSessionMock).not.toHaveBeenCalled();
		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
	});

	it("shows a project row's buttons on hover or focus and keeps caption space reserved", async () => {
		const user = userEvent.setup();
		renderSidebar();

		const projectRow = screen.getByText("Project One").closest('button, [role="button"]');
		const menuButton = screen.getByLabelText("Project actions for Project One");
		const actionCluster = menuButton.parentElement;
		const dragRow = projectRow?.closest("[data-project-drag-row]");

		if (!projectRow || !dragRow) throw new Error("Project row button not found");
		expect(projectRow).toHaveClass(
			"pr-sidebar-project-actions",
		);
		expect(dragRow).toHaveClass("group/project-row");
		expect(actionCluster).toHaveAttribute("data-project-actions");
		expect(actionCluster).toHaveClass("right-1", "gap-0.5");
		const buttons = within(actionCluster as HTMLElement).getAllByRole("button");
		expect(buttons).toHaveLength(2);
		for (const button of buttons) expect(button.closest("[data-project-hover-action]")).not.toBeNull();

		// While the ⋯ menu is open the buttons stay shown.
		expect(dragRow).not.toHaveAttribute("data-menu-open");
		await user.click(menuButton);
		expect(dragRow).toHaveAttribute("data-menu-open", "");
	});

	it("reserves caption space on shared project rows with fewer actions", () => {
		const sharedWithoutOrchestrator: WorkspaceSummary = {
			...workspace,
			id: "shared-no-orc",
			name: "Shared Agent",
			kind: "cloud",
			cloudOrgId: "org-elsewhere",
			standaloneAgent: true,
			shared: { byName: "Alice" },
			sessions: [{ ...session, id: "shared-sess", workspaceId: "shared-no-orc", cloud: { orgId: "org-elsewhere", shared: true } }],
		};
		const sharedWithOrchestrator: WorkspaceSummary = {
			...workspace,
			id: "shared-with-orc",
			name: "Shared Project",
			kind: "cloud",
			cloudOrgId: "org-elsewhere",
			shared: { byName: "Alice" },
			sessions: [{ ...session, id: "shared-orc", workspaceId: "shared-with-orc", kind: "orchestrator", title: "Orchestrator" }],
		};
		renderSidebar({ workspaces: [sharedWithoutOrchestrator, sharedWithOrchestrator] });

		const noActionItem = document.querySelector('li[data-project-id="shared-no-orc"]') as HTMLElement;
		const noActionRow = within(noActionItem).getByText("Shared Agent").closest('button, [role="button"]');
		expect(noActionRow).toHaveClass("pr-sidebar-project-actions");
		expect(noActionRow).not.toHaveClass("pr-sidebar-project-actions-single");
		expect(noActionRow).not.toHaveClass("pr-sidebar-project-actions-pinned");
		expect(noActionRow?.className).toContain("pr-sidebar-project-actions");
		expect(noActionItem.querySelector("[data-project-actions]")).toBeNull();

		const oneActionItem = document.querySelector('li[data-project-id="shared-with-orc"]') as HTMLElement;
		const oneActionRow = within(oneActionItem).getByText("Shared Project").closest('button, [role="button"]');
		expect(oneActionRow).toHaveClass("pr-sidebar-project-actions");
		expect(oneActionRow).not.toHaveClass("pr-sidebar-project-actions-single");
		expect(oneActionRow).not.toHaveClass("group-hover/project-row:pr-sidebar-project-actions");
		const actionCluster = oneActionItem.querySelector("[data-project-actions]") as HTMLElement;
		expect(actionCluster).not.toBeNull();
		expect(within(actionCluster).getAllByRole("button")).toHaveLength(1);
	});

	it("optically aligns the project folder and label with its action icons", () => {
		renderSidebar();

		const projectRow = screen.getByText("Project One").closest('button, [role="button"]');
		expect(projectRow?.querySelector("[data-project-folder-visual]")).toHaveClass("translate-y-px");
		expect(projectRow?.querySelector("[data-project-label]")).toHaveClass("translate-y-px");
	});

	it("caps the project list at 10 until Show more is clicked", async () => {
		const user = userEvent.setup();
		const manyProjects = Array.from({ length: 14 }, (_, index) => ({
			...workspace,
			id: `proj-${index + 1}`,
			name: `Project ${index + 1}`,
			path: `/repo/project-${index + 1}`,
		}));
		renderSidebar({ workspaces: manyProjects });

		expect(screen.getByText("Project 10")).toBeInTheDocument();
		expect(screen.queryByText("Project 11")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 4 more projects" })).toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Show 4 more projects" }));

		expect(screen.getByText("Project 11")).toBeInTheDocument();
		expect(screen.getByText("Project 14")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show fewer projects" })).toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Show fewer projects" }));

		expect(screen.queryByText("Project 11")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 4 more projects" })).toBeInTheDocument();
	});

	it("keeps the active project row at the top of the scroller", () => {
		mockParams.projectId = "proj-1";
		const other: WorkspaceSummary = {
			...workspace,
			id: "proj-2",
			name: "Project Two",
			path: "/repo/project-two",
		};

		renderSidebar({ workspaces: [workspace, other] });

		const activeRow = document.querySelector('[data-project-drag-row][data-project-id="proj-1"]');
		expect(activeRow).toHaveClass("sticky", "top-0", "z-20", "bg-sidebar");
	});

	it("caps each project's agent list at 6 until its Show more is clicked", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: Array.from({ length: 9 }, (_, index) => ({
						...session,
						id: `proj-1-${index + 1}`,
						title: `Agent ${index + 1}`,
						// Descending so sortedWorkerSessions keeps the fixture order.
						updatedAt: `2026-06-${30 - index}T00:00:00Z`,
					})),
				},
			],
		});

		const list = screen.getByTestId("session-list-proj-1");
		expect(within(list).getByText("Agent 6")).toBeInTheDocument();
		expect(screen.queryByText("Agent 7")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 3 more agents" })).toBeInTheDocument();
		// Show more is the tree's last leaf, so the rail's elbow ends on it.
		expect(list.closest(".sidebar-tree")).toHaveAttribute("data-tree-more", "");
		expect(screen.getByRole("button", { name: "Show 3 more agents" }).closest(".sidebar-tree-item")).toHaveAttribute("data-tree-more", "");

		await user.click(screen.getByRole("button", { name: "Show 3 more agents" }));

		expect(screen.getByText("Agent 7")).toBeInTheDocument();
		expect(screen.getByText("Agent 9")).toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Show fewer agents" }));

		expect(screen.queryByText("Agent 7")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 3 more agents" })).toBeInTheDocument();

		// The toggle relabels in place, with no outgoing copy left behind: the
		// keyboard keeps its focus on the same button in both directions.
		const toggle = screen.getByRole("button", { name: "Show 3 more agents" });
		toggle.focus();
		await user.keyboard("{Enter}");
		expect(screen.getByRole("button", { name: "Show fewer agents" })).toBe(toggle);
		expect(toggle).toHaveFocus();
		expect(screen.getByText("Agent 7")).toBeInTheDocument();
		await user.keyboard("{Enter}");
		expect(screen.getByRole("button", { name: "Show 3 more agents" })).toBe(toggle);
		expect(toggle).toHaveFocus();
		expect(screen.queryByText("Agent 7")).not.toBeInTheDocument();
	});

	it("lifts a project's agent cap when the open session sits past it", () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-8";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: Array.from({ length: 9 }, (_, index) => ({
						...session,
						id: `proj-1-${index + 1}`,
						title: `Agent ${index + 1}`,
						updatedAt: `2026-06-${30 - index}T00:00:00Z`,
					})),
				},
			],
		});

		expect(screen.getByText("Agent 8")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show fewer agents" })).toBeInTheDocument();
	});

	it("keeps Scratchpad mounted, bounded and un-clipped by a long Projects list", () => {
		const manyProjects = Array.from({ length: 14 }, (_, index) => ({
			...workspace,
			id: `proj-${index + 1}`,
			name: `Project ${index + 1}`,
			path: `/repo/project-${index + 1}`,
		}));
		renderSidebar({
			workspaces: [
				...manyProjects,
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					sessions: [{ ...session, id: "adhoc-1", title: "adhoc one", workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad" }],
				},
			],
		});

		const section = document.querySelector<HTMLElement>("[data-scratchpad-section]")!;
		expect(section).toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toBeVisible();
		expect(section).toContainElement(screen.getByText("adhoc one"));
		// Both sections sit in auto-sized grid rows: each takes its content height,
		// spare space goes to whichever needs it, and a tie splits the column evenly.
		expect(section).not.toHaveClass("shrink-0");
		expect(section.style.maxHeight).toBe("");
		const projects = screen.getByTestId("sidebar-projects-scroller");
		expect(projects).toHaveClass("min-h-0", "flex-1", "overflow-y-auto");
		expect(projects.style.maxHeight).toBe("");
		expect(projects).toContainElement(section);
		expect(section.parentElement?.style.getPropertyValue("--sidebar-scratchpad-reserved-height")).toBe("");
	});

	it("fits the project list to content up to the full available height", async () => {
		const user = userEvent.setup();
		const manyProjects = Array.from({ length: 14 }, (_, index) => ({
			...workspace,
			id: `proj-${index + 1}`,
			name: `Project ${index + 1}`,
			path: `/repo/project-${index + 1}`,
		}));
		renderSidebar({ workspaces: manyProjects });

		const scroller = screen.getByTestId("sidebar-projects-scroller");
		expect(scroller).toHaveClass("overflow-y-auto");
		expect(scroller).toContainElement(screen.getByText("Project 1"));
		expect(scroller.style.height).toBe("");
		// Height comes from flex layout, not a measured CSS variable.
		expect(scroller.style.maxHeight).toBe("");
		expect(scroller).toHaveClass("min-h-0", "flex-1");

		// Show more stays directly beneath the project list and reveals the remainder.
		const showMore = screen.getByRole("button", { name: "Show 4 more projects" });
		expect(showMore.parentElement).toBe(scroller.parentElement?.parentElement);
		await user.click(showMore);
		expect(scroller.style.maxHeight).toBe("");
		expect(scroller).toHaveClass("overflow-y-auto");
	});

	it("collapses the project list from the Projects header", async () => {
		const user = userEvent.setup();
		renderSidebar();

		await user.click(screen.getByRole("treeitem", { name: "Projects" }));
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByTestId("sidebar-projects-scroller")).not.toBeInTheDocument();
		expect(screen.queryByText("Project One")).not.toBeInTheDocument();

		await user.click(screen.getByRole("treeitem", { name: "Projects" }));
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByText("Project One")).toBeInTheDocument();
		expect(screen.getByTestId("sidebar-projects-scroller")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: /Show (more|fewer) projects/ })).not.toBeInTheDocument();

		// The row's own padding beside the trailing + toggles it as well.
		await user.click(screen.getByRole("treeitem", { name: "Projects" }).parentElement as HTMLElement);
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "false");
	});

	it("keeps the project list capped behind Show more while the sidebar is toggled off", () => {
		const manyProjects = Array.from({ length: 14 }, (_, index) => ({
			...workspace,
			id: `proj-${index + 1}`,
			name: `Project ${index + 1}`,
			path: `/repo/project-${index + 1}`,
		}));
		renderSidebar({ workspaces: manyProjects, initialOpen: false });

		// The sidebar slides away (offcanvas); it has no icon rail, so its lists
		// must not lift their caps just because it is collapsed.
		expect(screen.queryByText("Project 11")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { hidden: true, name: /more projects/ })).toBeInTheDocument();
	});

	it("does not reopen a closed Projects section when the sidebar is toggled off and on", async () => {
		const user = userEvent.setup();
		renderSidebar();

		await user.click(screen.getByRole("treeitem", { name: "Projects" }));
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "false");
		await waitFor(() => expect(screen.queryByText(workspace.name)).not.toBeInTheDocument());

		await user.click(screen.getByRole("button", { name: "Collapse sidebar" }));
		// While the sidebar is off, the closed section must not be forced open.
		expect(screen.queryByText(workspace.name)).not.toBeInTheDocument();
		await user.click(screen.getAllByRole("button", { hidden: true, name: "Expand sidebar" })[0]);

		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByText(workspace.name)).not.toBeInTheDocument();
	});

	it("clamps width at minimum when dragged past the resize floor (no auto-collapse)", async () => {
		renderSidebar();

		const resizeHandle = screen.getByTestId("resize-handle");
		expect(resizeHandle).toBeInTheDocument();
		expect(document.querySelector('[data-slot="sidebar"][data-state="expanded"]')).toBeInTheDocument();
		expect(document.documentElement.style.getPropertyValue("--ao-sidebar-w")).toBe("");

		fireEvent.pointerDown(resizeHandle, { clientX: SIDEBAR_DEFAULT_WIDTH });
		// Drag well past minimum — sidebar should stay expanded and clamp at min.
		fireEvent.pointerMove(window, { clientX: SIDEBAR_MIN_WIDTH - 50 });
		fireEvent.pointerUp(window);

		// Sidebar stays expanded; dragging no longer collapses it.
		expect(document.querySelector('[data-slot="sidebar"][data-state="expanded"]')).toBeInTheDocument();
		expect(
			document
				.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')
				?.style.getPropertyValue("--ao-sidebar-w"),
		).toBe(`${SIDEBAR_MIN_WIDTH}px`);
	});

	it("keeps the resize grip out of the tab order and still under the arrow keys", () => {
		renderSidebar();
		const resizeHandle = screen.getByTestId("resize-handle");
		const gap = document.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')!;
		const width = gap.style.getPropertyValue("--ao-sidebar-w");
		resizeHandle.focus();
		expect(resizeHandle).not.toHaveFocus();
		expect(resizeHandle).not.toHaveAttribute("tabindex");
		expect(resizeHandle.innerHTML).not.toMatch(/focus/);
		for (const key of ["ArrowLeft", "ArrowRight"]) fireEvent.keyDown(resizeHandle, { key });
		expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe(width);
		expect(window.localStorage.getItem("ao-sidebar-w")).toBeNull();
	});

	it("persists the latest clamped width on pointer-up before the queued frame", () => {
		renderSidebar();
		const resizeHandle = screen.getByTestId("resize-handle");
		const gap = document.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')!;
		const initialWidth = gap.style.getPropertyValue("--ao-sidebar-w");
		fireEvent.pointerDown(resizeHandle, { clientX: SIDEBAR_DEFAULT_WIDTH });
		fireEvent.pointerMove(window, { clientX: SIDEBAR_MIN_WIDTH + 5 });
		expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe(initialWidth);
		fireEvent.pointerUp(window);
		expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe(`${SIDEBAR_MIN_WIDTH + 5}px`);
		expect(window.localStorage.getItem("ao-sidebar-w")).toBe(String(SIDEBAR_MIN_WIDTH + 5));
	});

	it("keeps the fixed navigation clear of the center panel when window zoom moves it right", async () => {
		const nav = document.createElement("div");
		nav.setAttribute("data-slot", "titlebar-nav");
		let right = 176;
		nav.getBoundingClientRect = () => ({ width: 92, right }) as DOMRect;
		document.body.append(nav);
		try {
			renderSidebar();
			const gap = document.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')!;
			fireEvent.pointerDown(screen.getByTestId("resize-handle"), { clientX: SIDEBAR_DEFAULT_WIDTH });
			fireEvent.pointerMove(window, { clientX: 0 });
			fireEvent.pointerUp(window);
			expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe(`${SIDEBAR_MIN_WIDTH}px`);

			right = 260;
			window.dispatchEvent(new Event("resize"));
			await waitFor(() => expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe("272px"));
		} finally {
			nav.remove();
		}
	});

	it("never drops the floor below SIDEBAR_MIN_WIDTH and grows when the brand moves right", async () => {
		// Titlebar brand as in native fullscreen: no traffic-light reserve, so the
		// label alone would fit a sidebar narrower than the footer needs.
		const brand = document.createElement("span");
		brand.setAttribute("data-sidebar-brand", "");
		const label = document.createElement("span");
		label.setAttribute("data-brand-label", "");
		brand.append(label);
		document.body.append(brand);
		brand.getBoundingClientRect = () => ({ width: 130 }) as DOMRect;
		label.getBoundingClientRect = () => ({ left: 60 }) as DOMRect;
		Object.defineProperty(label, "scrollWidth", { value: 100 });
		try {
			renderSidebar();
			const gap = document.querySelector<HTMLElement>('[data-slot="sidebar-gap"]')!;
			fireEvent.pointerDown(screen.getByTestId("resize-handle"), { clientX: SIDEBAR_DEFAULT_WIDTH });
			fireEvent.pointerMove(window, { clientX: 0 });
			fireEvent.pointerUp(window);
			expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe(`${SIDEBAR_MIN_WIDTH}px`);

			// Leaving fullscreen moves the label right; TitlebarNav's resize nudge
			// must grow the sidebar to fit it (60 → 140, + 100 label + 13 gap).
			label.getBoundingClientRect = () => ({ left: 140 }) as DOMRect;
			window.dispatchEvent(new Event("resize"));
			await waitFor(() => expect(gap.style.getPropertyValue("--ao-sidebar-w")).toBe("253px"));
		} finally {
			brand.remove();
		}
	});

	it("shows a quiet dot when idle, the spinner while working, and markers once the agent stops", () => {
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{
							...session,
							id: "proj-1-idle",
							title: "idle task",
							status: "idle",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
						{
							...session,
							id: "proj-1-work",
							title: "working task",
							status: "working",
							activity: { state: "active", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
						{
							...session,
							id: "proj-1-ci",
							title: "ci failed task",
							status: "working",
							scmStatus: "ci_failed",
							kanbanColumn: "validating",
							displayStatus: "Fixing CI failures",
							activity: { state: "active", lastActivityAt: "2026-06-30T00:00:00Z" },
							prs: [sidebarPR({ ci: "failing" })],
						},
						{
							...session,
							id: "proj-1-review",
							title: "review task",
							status: "idle",
							scmStatus: "pr_open",
							kanbanColumn: "needs_review",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
							prs: [sidebarPR()],
						},
						{
							...session,
							id: "proj-1-ready",
							title: "ready task",
							status: "idle",
							scmStatus: "mergeable",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
							prs: [sidebarPR({ mergeability: "mergeable" })],
						},
						{
							...session,
							id: "proj-1-merged",
							title: "merged task",
							status: "idle",
							scmStatus: "merged",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
							prs: [sidebarPR({ state: "merged" })],
						},
					],
				},
			],
		});
		const sessionDot = (title: string) =>
			screen.getByLabelText(`Open ${title}`).querySelector<HTMLElement>("[data-session-status]");

		expect(sessionDot("idle task")).toHaveAttribute("data-session-idle", "idle");

		const workingDot = sessionDot("working task");
		expect(workingDot).toHaveAttribute("data-session-spinner");
		expect(workingDot).toHaveClass("session-spinner", "text-status-working");
		expect(workingDot).not.toHaveClass("animate-spin");

		const fixingCiDot = sessionDot("ci failed task");
		expect(fixingCiDot).toHaveAttribute("data-session-spinner");
		expect(fixingCiDot).toHaveClass("session-spinner", "text-status-validating");
		expect(sessionDot("review task")).toHaveAttribute("data-session-marker", "review");
		expect(sessionDot("review task")).toHaveClass("icon-circle-alert", "text-status-in-review");
		expect(sessionDot("ready task")).toHaveAttribute("data-session-marker", "ready");
		expect(sessionDot("merged task")).toHaveAttribute("data-session-marker", "merged");
		expect(sessionDot("merged task")).not.toHaveAttribute("data-session-spinner");
	});

	it("shows a red alert icon instead of a dot when a session needs input", () => {
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{
							...session,
							id: "proj-1-input",
							title: "input task",
							status: "needs_input",
							activity: { state: "waiting_input", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
						{
							...session,
							id: "proj-1-ci",
							title: "ci task",
							status: "ci_failed",
							displayStatus: "CI failing",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
					],
				},
			],
		});

		const marker = (title: string) =>
			screen.getByLabelText(`Open ${title}`).querySelector<SVGElement | HTMLElement>("[data-session-status]");

		expect(marker("input task")).toHaveAttribute("data-session-marker", "input");
		expect(marker("input task")).toHaveClass("icon-question-mark", "text-status-in-review");
		expect(marker("input task")).not.toHaveClass("text-destructive");
		expect(marker("input task")).not.toHaveClass("rounded-full");
		expect(marker("ci task")).toHaveAttribute("data-session-marker", "attention");
		expect(marker("ci task")).toHaveClass("icon-circle-alert", "text-destructive");
	});

	describe("a session whose start failed", () => {
		const at = "2026-06-30T00:00:00Z";
		const working: WorkspaceSession = { ...session, id: "proj-1-work", title: "working task", status: "working", updatedAt: "2026-06-30T03:00:00Z", activity: { state: "active", lastActivityAt: at } };
		const resting: WorkspaceSession = { ...session, id: "proj-1-rest", title: "resting task", status: "idle", updatedAt: "2026-06-30T02:00:00Z", activity: { state: "idle", lastActivityAt: at } };
		const failed: WorkspaceSession = { ...resting, id: "proj-1-failed", title: "failed task", updatedAt: "2026-06-30T01:00:00Z", provisionState: "failed", provisionError: "The agent exited while it was starting." };
		const mark = (row: HTMLElement) => row.querySelector<SVGElement | HTMLElement>("[data-session-status]");

		it("shows the red alert, moves up like a row with failing checks, and says what failed", () => {
			renderSidebar({ workspaces: [{ ...workspace, sessions: [working, resting, failed] }] });

			const row = screen.getByRole("treeitem", { name: "Open failed task · Failed to start" });
			expect(mark(row)).toHaveAttribute("data-session-marker", "attention");
			expect(mark(row)).toHaveClass("icon-circle-alert", "text-destructive");
			const titles = screen.getAllByLabelText(/^Open (working|resting|failed) task/).map((item) => item.getAttribute("aria-label"));
			expect(titles).toEqual(["Open failed task · Failed to start", "Open working task", "Open resting task"]);
			// A working and a resting session keep their own marks.
			expect(mark(screen.getByLabelText("Open working task"))).toHaveAttribute("data-session-spinner");
			expect(mark(screen.getByLabelText("Open resting task"))).toHaveAttribute("data-session-idle", "idle");
		});

		it("loses the alert once it is started again and works", () => {
			const starting: WorkspaceSession = { ...resting, id: "proj-1-starting", title: "starting task", provisionState: "provisioning" };
			const restarted: WorkspaceSession = { ...working, id: "proj-1-restarted", title: "restarted task", provisionState: "ready" };
			renderSidebar({ workspaces: [{ ...workspace, sessions: [starting, restarted] }] });

			for (const title of ["starting task", "restarted task"]) {
				const row = screen.getByRole("treeitem", { name: `Open ${title}` });
				expect(mark(row)).toHaveAttribute("data-session-spinner");
				expect(row.querySelector("[data-session-marker]")).not.toBeInTheDocument();
			}
		});

		it("says it in the app's language", async () => {
			await act(() => appI18n.changeLanguage("de"));
			try {
				renderSidebar({ workspaces: [{ ...workspace, sessions: [failed] }] });
				expect(screen.getByRole("treeitem", { name: "failed task · Start fehlgeschlagen öffnen" })).toBeInTheDocument();
			} finally {
				await act(() => appI18n.changeLanguage("en"));
			}
		});
	});

	it("gives Scratchpad rows the same status icons and age as project rows", () => {
		const adhoc = { ...session, workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Scratchpad", lastUserMessageAt: "2026-06-29T23:55:00Z" };
		renderSidebar({
			workspaces: [{
				id: STANDALONE_WORKSPACE_ID,
				name: "Scratchpad",
				kind: STANDALONE_PROJECT_KIND,
				path: "",
				sessions: [
					{ ...adhoc, id: "adhoc-idle", title: "idle chat", activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" } },
					{ ...adhoc, id: "adhoc-working", title: "working chat", activity: { state: "active", lastActivityAt: "2026-06-30T00:00:00Z" } },
					{ ...adhoc, id: "adhoc-input", title: "input chat", status: "needs_input", activity: { state: "waiting_input", lastActivityAt: "2026-06-30T00:00:00Z" } },
				],
			}],
		});
		const row = (title: string) => screen.getByLabelText(`Open ${title}`);
		const dot = (title: string) => row(title).querySelector<HTMLElement>("[data-session-status]");

		expect(dot("idle chat")).toHaveAttribute("data-session-idle", "idle");
		expect(dot("working chat")).toHaveAttribute("data-session-spinner");
		expect(dot("input chat")).toHaveAttribute("data-session-marker", "input");
		expect(row("idle chat").closest("[data-session-row]")?.querySelector("[data-session-message-age]")).toBeInTheDocument();
		expect(document.querySelector("[data-scratchpad-section] img")).toBeNull();
	});

	it("keeps AO's pending review quiet on the session and its project folder", async () => {
		useUiStore.setState({ projectAvatars: false });
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [{ ...session, status: "commented", scmStatus: "commented", kanbanColumn: "validating", displayStatus: "Review scheduled" }],
			}],
		});
		expect(screen.getByLabelText("Open fix login").querySelector("[data-session-marker]")).not.toBeInTheDocument();
		expect(document.querySelector("[data-project-folder-icon] .icon-folder-open")).toBeInTheDocument();
		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(document.querySelector("[data-project-folder-icon] [data-project-marker]")).not.toBeInTheDocument();
		expect(document.querySelector("[data-project-folder-icon] .icon-folder")).toBeInTheDocument();
	});

	it("replaces the folder with a question mark when a collapsed project waits on the user", () => {
		useUiStore.setState({ projectAvatars: false });
		renderSidebar({
			expandedProjectIds: [],
			workspaces: [{ ...workspace, sessions: [{ ...session, status: "needs_input" }] }],
		});
		expect(document.querySelector('[data-project-folder-icon] [data-project-marker="input"]')).toHaveClass("icon-question-mark", "text-status-in-review");
		expect(document.querySelector("[data-project-folder-icon] .icon-folder")).not.toBeInTheDocument();
	});

	it("fills the dot for a session the user has not opened since it changed, and leaves a hollow ring once read", () => {
		useSessionReadStore.setState({ baseline: 0, readAt: { [sessionReadKey({ id: "proj-1-read" })]: Date.parse("2026-07-01T00:00:00Z") } });
		const idle = { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" } as const;
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [
					{ ...session, id: "proj-1-unread", title: "unread task", status: "idle", activity: idle },
					{ ...session, id: "proj-1-read", title: "read task", status: "idle", activity: idle },
				],
			}],
		});
		const dot = (title: string) => screen.getByLabelText(`Open ${title}`).querySelector("[data-session-idle] > span");

		expect(dot("unread task")).toHaveAttribute("data-session-unread");
		expect(dot("unread task")).toHaveClass("bg-muted-foreground/60");
		expect(dot("read task")).not.toHaveAttribute("data-session-unread");
		expect(dot("read task")).toHaveClass("border");
		expect(dot("read task")).not.toHaveClass("bg-muted-foreground/60");
	});

	it("badges a collapsed project's icon like the orchestrator button: a question, then working, then an unread finished turn", () => {
		useUiStore.setState({ projectAvatars: false });
		useSessionReadStore.setState({ baseline: 0, readAt: {} });
		const idle = { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" } as const;
		const unread = { ...session, id: "proj-1-unread", status: "idle", activity: idle } as const;
		const working = { ...session, id: "proj-1-working", activity: { state: "active", lastActivityAt: "2026-06-30T00:00:00Z" } } as const;
		const input = { ...session, id: "proj-1-input", status: "needs_input" } as const;
		const projectMarker = () => document.querySelector<HTMLElement>("[data-project-folder-icon] [data-project-marker]");

		// The folder stays; the state is a corner dot on it.
		renderSidebar({ expandedProjectIds: [], workspaces: [{ ...workspace, sessions: [unread] }] });
		expect(projectMarker()).toHaveAttribute("data-project-marker", "unread");
		expect(projectMarker()).toHaveClass("bg-primary", "ring-sidebar");
		expect(document.querySelector("[data-project-folder-icon] .icon-folder")).toBeInTheDocument();

		cleanup();
		renderSidebar({ expandedProjectIds: [], workspaces: [{ ...workspace, sessions: [unread, working] }] });
		expect(projectMarker()).toHaveAttribute("data-project-marker", "working");
		expect(projectMarker()).toHaveClass("bg-muted-foreground", "animate-status-pulse");
		expect(document.querySelector("[data-project-folder-icon] .icon-folder")).toBeInTheDocument();

		cleanup();
		renderSidebar({ expandedProjectIds: [], workspaces: [{ ...workspace, sessions: [unread, working, input] }] });
		expect(projectMarker()).toHaveAttribute("data-project-marker", "input");
		expect(projectMarker()).toHaveClass("icon-question-mark", "text-status-in-review");
	});

	it("keeps the unread dot of a collapsed project whose news is a failed start", () => {
		useUiStore.setState({ projectAvatars: false });
		useSessionReadStore.setState({ baseline: 0, readAt: {} });
		const failed = { ...session, status: "idle", activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" }, provisionState: "failed" } as const;
		renderSidebar({ expandedProjectIds: [], workspaces: [{ ...workspace, sessions: [failed] }] });
		expect(document.querySelector("[data-project-folder-icon] [data-project-marker]")).toHaveAttribute("data-project-marker", "unread");
	});

	it("keeps the open session read while its project is collapsed", () => {
		useUiStore.setState({ projectAvatars: false });
		useSessionReadStore.setState({ baseline: 0, readAt: {} });
		window.localStorage.setItem("ao.sidebar.expanded-projects", "[]");
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-open";
		const open = { ...session, id: "proj-1-open", title: "open task", status: "idle", activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" } } as const;
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const noop = vi.fn().mockResolvedValue(undefined);
		const tree = (sessions: WorkspaceSession[]) => (
			<QueryClientProvider client={client}><TooltipProvider><SidebarProvider>
				<Sidebar workspaces={[{ ...workspace, sessions }]} onCloneProject={noop} onCreateProject={noop} onInitializeProject={noop} onRemoveProject={noop} onCreateRemoteProject={noop} onInitializeRemoteProject={noop} />
			</SidebarProvider></TooltipProvider></QueryClientProvider>
		);
		// The open session's project starts expanded; the user collapses it.
		const view = render(tree([open]));
		fireEvent.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open open task")).not.toBeInTheDocument();

		// It updates while collapsed: still read, so no corner dot.
		const updated = { ...open, updatedAt: "2026-07-02T00:00:00Z" };
		view.rerender(tree([updated]));
		expect(useSessionReadStore.getState().readAt[sessionReadKey(updated)]).toBe(Date.parse(updated.updatedAt));
		expect(document.querySelector("[data-project-folder-icon] [data-project-marker]")).not.toBeInTheDocument();
	});

	it.each(["ci_failed", "exited"] as const)("keeps the folder for a collapsed project with a %s session", (status) => {
		useUiStore.setState({ projectAvatars: false });
		renderSidebar({
			expandedProjectIds: [],
			workspaces: [{ ...workspace, sessions: [{ ...session, status }] }],
		});
		expect(document.querySelector("[data-project-folder-icon] [data-project-marker]")).not.toBeInTheDocument();
		expect(document.querySelector("[data-project-folder-icon] .icon-folder")).toBeInTheDocument();
	});

	it("shows a first-letter tile for a project without a repository avatar", () => {
		useUiStore.setState({ projectAvatars: true });
		renderSidebar({ expandedProjectIds: [], workspaces: [{ ...workspace, sessions: [] }] });
		const icon = document.querySelector("[data-project-folder-icon]");
		expect(icon).toHaveTextContent("P");
		expect(icon?.querySelector(".icon-folder")).not.toBeInTheDocument();
	});

	it("renders the owning host's avatar beside a remote project with the same ID as a local project", async () => {
		useUiStore.setState({ projectAvatars: true, remoteHosts: true });
		const url = "http://box-avatar:3001";
		const connection = vi.spyOn(aoBridge.remotes, "connect").mockResolvedValue({ hostId: "box-avatar", label: "Box", url, base: "http://127.0.0.1:4000" });
		await connectHost(url);
		const remoteUrl = "https://avatars.githubusercontent.com/remote?s=64";
		try {
			renderSidebar({
				workspaces: [{ ...workspace, sessions: [] }],
				remoteHosts: [{ hostId: "box-avatar", label: "Box", url, status: "connected" }],
				remoteWorkspaces: [{ ...workspace, hostId: "box-avatar", sessions: [] }],
				seed: (client) => {
					client.setQueryData(["project", workspace.id], { repo: "https://github.com/local/repo" });
					client.setQueryData(["project", "box-avatar", workspace.id], { repo: "https://github.com/remote/repo" });
				},
			});
			await waitFor(() => expect(document.querySelector("[data-remote-project-row] img")).toHaveAttribute("src", remoteUrl));
			expect(document.querySelector('[data-project-id]:not([data-remote-project-row]) img')).toHaveAttribute("src", "https://avatars.githubusercontent.com/local?s=64");
		} finally {
			cleanup();
			await disconnectHost("box-avatar");
			connection.mockRestore();
		}
	});

	it("previews the board card to the right of a hovered session row", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{
							...session,
							id: "proj-1-preview",
							title: "preview task",
							status: "needs_input",
							displayStatus: "Blocked",
							kanbanColumn: "building",
							activity: { state: "waiting_input", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
					],
				},
			],
		});

		resetSessionPreviewWarmth();
		expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument();
		await user.hover(screen.getByLabelText("Open preview task"));
		// The preview opens after the brief hover-intent delay.
		const card = await screen.findByTestId("board-session-card");
		expect(card).toHaveTextContent("preview task");
		expect(within(card).getByTestId("session-status")).toHaveTextContent("Blocked");
		// Static: attention styling without the pulse, and no card-level click target.
		expect(card).not.toHaveClass("animate-attention-card-pulse");
		expect(card).not.toHaveClass("cursor-pointer");
		// One elevated surface with no outline, even for a session that needs input.
		expect(card.className).toMatch(/bg-popover|var\(--popover\)/);
		expect(card).not.toHaveClass("border", "border-status-needs-you");
		expect(card.querySelector(".border-t")).toBeNull();
		// The first preview appears instantly: no fade or zoom in, and none out.
		const content = card.closest('[data-slot="hover-card-content"]');
		expect(content).not.toBeNull();
		expect(content?.className).not.toMatch(/animate-in|zoom-|animate-out/);

		await user.unhover(screen.getByLabelText("Open preview task"));
		await waitFor(() => expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument());
	});

	it("replaces the preview straight away when the pointer moves to another row", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-first", title: "first task", status: "working" },
						{ ...session, id: "proj-1-second", title: "second task", status: "idle" },
					],
				},
			],
		});

		resetSessionPreviewWarmth();
		await user.hover(screen.getByLabelText("Open first task"));
		expect(await screen.findByTestId("board-session-card")).toHaveTextContent("first task");

		await user.hover(screen.getByLabelText("Open second task"));
		await waitFor(
			() => {
				const cards = screen.getAllByTestId("board-session-card");
				expect(cards).toHaveLength(1);
				expect(cards[0]).toHaveTextContent("second task");
			},
			{ timeout: 150 },
		);
		const content = screen.getByTestId("board-session-card").closest('[data-slot="hover-card-content"]');
		expect(content?.className).not.toMatch(/animate-|zoom-|fade-|slide-/);
	});

	it("keeps the preview open while the pointer is on the card, and closes it once it leaves", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ ...workspace, sessions: [{ ...session, id: "proj-1-card", title: "card task", status: "working" }] },
			],
		});

		resetSessionPreviewWarmth();
		const row = screen.getByLabelText("Open card task");
		await user.hover(row);
		const card = await screen.findByTestId("board-session-card");

		// Off the row and onto the card: past the leave grace, it is still there.
		await user.hover(card);
		await new Promise((resolve) => setTimeout(resolve, 300));
		expect(screen.getByTestId("board-session-card")).toBeInTheDocument();
		// The card takes the pointer: it is not click-through.
		expect(card.closest('[data-slot="hover-card-content"]')?.className).not.toMatch(/pointer-events-none/);

		await user.unhover(card);
		await waitFor(() => expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument());
	});

	it("opens a PR from the preview card in its tab beside the chat with Developer Mode off", async () => {
		const user = userEvent.setup();
		const openExternal = vi.spyOn(aoBridge.app, "openExternal").mockResolvedValue(undefined);
		renderSidebar({
			workspaces: [
				{ ...workspace, sessions: [{ ...session, id: "proj-1-pr", title: "pr task", status: "working", prs: [sidebarPR()] }] },
			],
		});

		resetSessionPreviewWarmth();
		await user.hover(screen.getByLabelText("Open pr task"));
		const card = await screen.findByTestId("board-session-card");
		const tabs = renderHook(() => usePRTabs("proj-1-pr"));
		await user.click(within(card).getByRole("link", { name: /PR #7/ }));

		expect(tabs.result.current).toMatchObject({ sidebar: { url: sidebarPR().url }, open: [] });
		expect(navigateMock).toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "proj-1-pr" }) }));
		expect(openExternal).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument());
	});

	it("still opens a PR from the preview card in the browser on a modified click", async () => {
		const user = userEvent.setup();
		const openExternal = vi.spyOn(aoBridge.app, "openExternal").mockResolvedValue(undefined);
		renderSidebar({
			workspaces: [
				{ ...workspace, sessions: [{ ...session, id: "proj-1-pr", title: "pr task", status: "working", prs: [sidebarPR()] }] },
			],
		});

		resetSessionPreviewWarmth();
		await user.hover(screen.getByLabelText("Open pr task"));
		const card = await screen.findByTestId("board-session-card");
		const tabs = renderHook(() => usePRTabs("proj-1-pr"));
		fireEvent.click(within(card).getByRole("link", { name: /PR #7/ }), { metaKey: true });

		await waitFor(() => expect(openExternal).toHaveBeenCalledWith(sidebarPR().url));
		expect(tabs.result.current.sidebar).toBeUndefined();
	});

	it("shows only the last row's preview after a quick sweep across cold rows", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-a", title: "sweep a", status: "working" },
						{ ...session, id: "proj-1-b", title: "sweep b", status: "idle" },
						{ ...session, id: "proj-1-c", title: "sweep c", status: "idle" },
					],
				},
			],
		});

		resetSessionPreviewWarmth();
		// Each hover replaces the previous row's preview.
		await user.hover(screen.getByLabelText("Open sweep a"));
		await user.hover(screen.getByLabelText("Open sweep b"));
		await user.hover(screen.getByLabelText("Open sweep c"));

		const card = await screen.findByTestId("board-session-card");
		expect(card).toHaveTextContent("sweep c");
		// Nothing from the rows swept over may open late.
		await new Promise((resolve) => setTimeout(resolve, 600));
		const cards = screen.getAllByTestId("board-session-card");
		expect(cards).toHaveLength(1);
		expect(cards[0]).toHaveTextContent("sweep c");
	});

	it("opens the preview instantly again after the pointer has left every row", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ ...workspace, sessions: [{ ...session, id: "proj-1-cool", title: "cool task", status: "working" }] },
			],
		});

		resetSessionPreviewWarmth();
		const row = screen.getByLabelText("Open cool task");
		await user.hover(row);
		await screen.findByTestId("board-session-card");
		await user.unhover(row);
		await waitFor(() => expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument());

		await new Promise((resolve) => setTimeout(resolve, 400));
		await user.hover(row);
		const card = await screen.findByTestId("board-session-card");
		expect(card.closest('[data-slot="hover-card-content"]')?.className).not.toMatch(/animate-in/);
	});

	it("closes the preview when the row's archive confirm opens", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		resetSessionPreviewWarmth();
		const row = screen.getByLabelText("Open fix login").closest<HTMLElement>("[data-session-row]")!;
		await user.hover(screen.getByLabelText("Open fix login"));
		await screen.findByTestId("board-session-card");

		await user.click(within(row).getByLabelText("Archive session"));
		const dialog = await screen.findByRole("dialog", { name: "Are you sure you want to archive this session?" });
		await waitFor(() => expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument());

		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		await waitFor(() => expect(within(row).getByLabelText("Archive session")).toHaveFocus());
		await new Promise((resolve) => setTimeout(resolve, 300));
		expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument();
	});

	it("closes the row's archive confirm on the first Escape", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const row = screen.getByLabelText("Open fix login").closest<HTMLElement>("[data-session-row]")!;
		await user.click(within(row).getByLabelText("Archive session"));
		await screen.findByRole("dialog");

		await user.keyboard("{Escape}");
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
	});

	it("closes the row's archive confirm when its backdrop is pressed", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const row = screen.getByLabelText("Open fix login").closest<HTMLElement>("[data-session-row]")!;
		await user.click(within(row).getByLabelText("Archive session"));
		await screen.findByRole("dialog");
		// Radix starts listening for presses outside the dialog a tick after it opens.
		await new Promise((resolve) => setTimeout(resolve, 0));

		// The portalled backdrop's press bubbles through the row's actions in the
		// React tree; it has to reach `document`, where Radix closes the dialog.
		fireEvent.pointerDown(document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]')!);
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
	});

	it("keeps the preview closed through the archive confirm opened from the context menu", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		resetSessionPreviewWarmth();
		const row = screen.getByLabelText("Open fix login");
		await user.hover(row);
		await screen.findByTestId("board-session-card");

		fireEvent.contextMenu(row);
		await user.click(await screen.findByRole("menuitem", { name: "Archive session" }));
		const dialog = await screen.findByRole("dialog", { name: "Are you sure you want to archive this session?" });
		await new Promise((resolve) => setTimeout(resolve, 300));
		expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument();

		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		await new Promise((resolve) => setTimeout(resolve, 300));
		expect(screen.queryByTestId("board-session-card")).not.toBeInTheDocument();
	});

	it("previews a row again after renaming it from the context menu", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		resetSessionPreviewWarmth();
		fireEvent.contextMenu(screen.getByLabelText("Open fix login"));
		await user.click(await screen.findByRole("menuitem", { name: "Rename fix login" }));
		const input = screen.getByRole("textbox", { name: "Rename fix login" });
		await user.clear(input);
		await user.type(input, "polish login{Enter}");
		await waitFor(() => expect(renameSessionMock).toHaveBeenCalledWith("proj-1-1", "polish login"));

		await user.hover(screen.getByLabelText("Open fix login"));
		expect(await screen.findByTestId("board-session-card")).toHaveTextContent("fix login");
	});

	it("previews a row when focus moves to it from another control", async () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		resetSessionPreviewWarmth();
		act(() => {
			screen.getByRole("button", { name: "Search" }).focus();
			screen.getByLabelText("Open fix login").focus();
		});

		await screen.findByTestId("board-session-card");
	});

	it("lists sessions that need input above the rest", () => {
		const at = "2026-06-30T00:00:00Z";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-a", title: "newest calm task", status: "working", updatedAt: "2026-06-30T03:00:00Z", activity: { state: "active", lastActivityAt: at } },
						{ ...session, id: "proj-1-b", title: "older input task", status: "needs_input", updatedAt: "2026-06-30T01:00:00Z", activity: { state: "waiting_input", lastActivityAt: at } },
						{ ...session, id: "proj-1-c", title: "middle calm task", status: "idle", updatedAt: "2026-06-30T02:00:00Z", activity: { state: "idle", lastActivityAt: at } },
					],
				},
			],
		});

		const titles = screen
			.getAllByLabelText(/^Open (newest calm|older input|middle calm) task$/)
			.map((row) => row.getAttribute("aria-label"));
		expect(titles).toEqual(["Open older input task", "Open newest calm task", "Open middle calm task"]);
	});

	it("shows a spinner when an idle-section session has working activity", () => {
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{
							...session,
							id: "proj-1-idle-working",
							title: "idle task receiving work",
							status: "idle",
							activity: { state: "active", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
					],
				},
			],
		});

		const dot = screen
			.getByLabelText("Open idle task receiving work")
			.querySelector<HTMLElement>("[data-session-status]");
		expect(dot).toHaveAttribute("data-session-spinner");
		expect(dot).toHaveClass("session-spinner");
	});

	it("keeps idle sessions quiet and shows a review marker without motion", async () => {
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{
							...session,
							id: "proj-1-idle-activity",
							title: "idle activity task",
							status: "idle",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
						},
						{
							...session,
							id: "proj-1-idle-draft",
							title: "idle draft task",
							status: "draft",
							scmStatus: "draft",
							kanbanColumn: "needs_review",
							activity: { state: "idle", lastActivityAt: "2026-06-30T00:00:00Z" },
							prs: [sidebarPR({ state: "draft" })],
						},
					],
				},
			],
		});


		const idleActivityDot = screen.getByLabelText("Open idle activity task").querySelector("[data-session-idle]");
		const idleDraft = screen.getByLabelText("Open idle draft task");

		expect(idleActivityDot).toHaveAttribute("data-session-idle", "idle");
		// A draft is still the author's, so it gets the quiet dot, not a review marker.
		expect(idleDraft.querySelector("[data-session-marker]")).not.toBeInTheDocument();
		expect(idleDraft.querySelector("[data-session-idle]")).toBeInTheDocument();
	});

	it("shows sessions on load and hides them once collapsed", async () => {
		const user = userEvent.setup();
		const workspaceWithSessions = {
			...workspace,
			sessions: [session, { ...session, id: "proj-1-2", title: "second task" }],
		};
		renderSidebar({ workspaces: [workspaceWithSessions] });

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(screen.getByLabelText("Open second task")).toBeInTheDocument();

		// Collapse via folder icon
		const folder = screen.getByLabelText("Toggle Project One sessions");
		expect(folder).toBeTruthy();
		await user.click(folder);

		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.queryByLabelText("Open second task")).not.toBeInTheDocument();
	});

	it("starts every project collapsed when the expanded-project store is empty", () => {
		renderSidebar({
			expandedProjectIds: [],
			workspaces: [{ ...workspace, sessions: [session] }],
		});

		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute(
			"aria-expanded",
			"false",
		);
	});

	it("expands a project once chats are imported into it", () => {
		renderSidebar({
			expandedProjectIds: [],
			workspaces: [{ ...workspace, sessions: [session] }],
		});
		act(() => useSessionImportStore.getState().recordImport(workspace.id, 1));

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(window.localStorage.getItem("ao.sidebar.expanded-projects")).toBe(JSON.stringify([workspace.id]));
	});

	it("reveals the active project when opening a worker-session deep link", async () => {
		const user = userEvent.setup();
		mockParams.projectId = workspace.id;
		mockParams.sessionId = session.id;
		renderSidebar({
			expandedProjectIds: [],
			workspaces: [{ ...workspace, sessions: [session] }],
		});

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute(
			"aria-expanded",
			"true",
		);

		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute(
			"aria-expanded",
			"false",
		);
	});

	it("restores only the projects saved as expanded and persists toggles", async () => {
		const user = userEvent.setup();
		const secondWorkspace = {
			...workspace,
			id: "proj-2",
			name: "Project Two",
			sessions: [{ ...session, id: "proj-2-1", title: "second task" }],
		};
		renderSidebar({
			expandedProjectIds: [workspace.id],
			workspaces: [{ ...workspace, sessions: [session] }, secondWorkspace],
		});

		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(screen.queryByLabelText("Open second task")).not.toBeInTheDocument();

		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual([]);
	});

	it("hides all sessions when project is collapsed via folder icon", async () => {
		const user = userEvent.setup();
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-2";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [session, { ...session, id: "proj-1-2", title: "second task" }],
				},
			],
		});

		const projectRow = screen.getByText("Project One").closest('button, [role="button"]')!;
		// Project starts expanded — sessions visible
		expect(screen.getByLabelText("Open second task")).toBeInTheDocument();
		expect(screen.getByLabelText("Open fix login")).toBeInTheDocument();
		expect(projectRow).toHaveAttribute("aria-expanded", "true");

		// Collapse via folder icon
		const folder = screen.getByLabelText("Toggle Project One sessions");
		expect(folder).toBeTruthy();
		await user.click(folder);

		expect(projectRow).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open second task")).not.toBeInTheDocument();
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
	});

	it("keeps merged sessions in the list until they are terminated", async () => {
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "merged-live", title: "merged live task", status: "merged", isTerminated: false },
						{ ...session, id: "merged-done", title: "merged terminated task", status: "merged", isTerminated: true },
					],
				},
			],
		});


		expect(screen.getByLabelText("Open merged live task")).toBeInTheDocument();
		expect(screen.queryByLabelText("Open merged terminated task")).not.toBeInTheDocument();
	});

	it("confirms before archiving a session and names the action archive, not delete", async () => {
		renderSidebar({ workspaces: [{ ...workspace, sessions: [session] }] });

		const row = screen.getByLabelText("Open fix login").closest<HTMLElement>("[data-session-row]")!;
		const archiveButton = within(row).getByLabelText("Archive session");
		expect(archiveButton.querySelector("svg")).toHaveClass("icon-archive");

		fireEvent.click(archiveButton);
		expect(postMock).not.toHaveBeenCalled();

		const dialog = await screen.findByRole("dialog", {
			name: "Are you sure you want to archive this session?",
		});
		expect(dialog).toHaveTextContent("You can always restore it from the Archive section later.");
		fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(postMock).not.toHaveBeenCalled();

		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-1" } } }),
			),
		);
	});

	it("shifts to the adjacent session when deleting the active session", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-2";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-1", title: "first task", updatedAt: "2026-06-30T00:00:00Z" },
						{ ...session, id: "proj-1-2", title: "second task", updatedAt: "2026-06-30T01:00:00Z" },
					],
				},
			],
		});

		const row = screen.getByLabelText("Open second task").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-2" } } }),
			),
		);
		await waitFor(() =>
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/projects/$projectId/sessions/$sessionId",
				params: { projectId: "proj-1", sessionId: "proj-1-1" },
			}),
		);
	});

	it("shifts to the orchestrator when killing the only worker session in a project with an active orchestrator", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-1", title: "sole worker" },
						{
							...session,
							id: "orch-1",
							title: "Orchestrator",
							kind: "orchestrator",
							isTerminated: false,
						},
					],
				},
			],
		});

		const row = screen.getByLabelText("Open sole worker").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-1" } } }),
			),
		);

		await waitFor(() =>
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/projects/$projectId/sessions/$sessionId",
				params: { projectId: "proj-1", sessionId: "orch-1" },
			}),
		);
	});

	it("shifts to the project board when killing the only worker session in a project without an orchestrator", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [{ ...session, id: "proj-1-1", title: "sole worker" }],
				},
			],
		});

		const row = screen.getByLabelText("Open sole worker").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-1" } } }),
			),
		);

		await waitFor(() =>
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/projects/$projectId",
				params: { projectId: "proj-1" },
			}),
		);
	});

	it("does not navigate away when killing an inactive session", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-1", title: "active task", updatedAt: "2026-06-30T00:00:00Z" },
						{ ...session, id: "proj-1-2", title: "inactive task", updatedAt: "2026-06-30T01:00:00Z" },
					],
				},
			],
		});

		const row = screen.getByLabelText("Open inactive task").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-2" } } }),
			),
		);
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("shifts to the next session when killing an active pinned session", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-2";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-1", title: "first task", isPinned: false, updatedAt: "2026-06-30T00:00:00Z" },
						{ ...session, id: "proj-1-2", title: "pinned task", isPinned: true, pinnedAt: "2026-06-30T01:00:00Z", updatedAt: "2026-06-30T01:00:00Z" },
					],
				},
			],
		});

		const projectList = screen.getByTestId("session-list-proj-1");
		const row = within(projectList).getByLabelText("Open pinned task").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-2" } } }),
			),
		);
		await waitFor(() =>
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/projects/$projectId/sessions/$sessionId",
				params: { projectId: "proj-1", sessionId: "proj-1-1" },
			}),
		);
	});

	it("goes Home, not to a board, when archiving the active pinned Cloud standalone agent", async () => {
		mockParams.projectId = "agent-1";
		mockParams.sessionId = "cloud-agent";
		renderSidebar({
			workspaces: [
				workspace,
				{
					id: "agent-1",
					name: "Fix the flake",
					kind: "cloud",
					cloudOrgId: "org-1",
					standaloneAgent: true,
					path: "",
					sessions: [{
						...session, id: "cloud-agent", title: "Fix the flake", workspaceId: "agent-1", workspaceName: "Fix the flake",
						cloud: { orgId: "org-1" }, isPinned: true, pinnedAt: "2026-06-30T01:00:00Z",
					}],
				},
			],
		});

		const sessionsList = screen.getByTestId(`session-list-${STANDALONE_WORKSPACE_ID}`);
		// The Sessions list badges Cloud agents in their label.
		const row = within(sessionsList).getByLabelText("Open Fix the flake · Cloud").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() => expect(navigateMock).toHaveBeenCalledWith({ to: "/" }));
		expect(navigateMock).not.toHaveBeenCalledWith(expect.objectContaining({ to: "/projects/$projectId" }));
	});

	it("keeps pinned sessions with the same ID distinct across local and two hosts", () => {
		mockParams.hostId = "box-b";
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "shared";
		const pinned = { ...session, id: "shared", title: "shared task", isPinned: true, pinnedAt: "2026-06-30T01:00:00Z" };
		renderSidebar({
			workspaces: [{ ...workspace, sessions: [pinned] }],
			remoteHosts: [
				{ hostId: "box-a", label: "Host A", url: "http://box-a:3011", status: "connected" },
				{ hostId: "box-b", label: "Host B", url: "http://box-b:3011", status: "connected" },
			],
			remoteWorkspaces: [
				{ ...workspace, hostId: "box-a", sessions: [{ ...pinned, hostId: "box-a" }] },
				{ ...workspace, hostId: "box-b", sessions: [{ ...pinned, hostId: "box-b" }] },
			],
		});
		// Each copy is listed once, at the top of its own host's project.
		const local = within(screen.getByTestId("session-list-proj-1")).getByRole("treeitem", { name: "Open shared task" });
		const hostA = within(screen.getByTestId(`session-list-${sessionUiKey("proj-1", "box-a")}`)).getByRole("treeitem", { name: "Open shared task" });
		const hostB = within(screen.getByTestId(`session-list-${sessionUiKey("proj-1", "box-b")}`)).getByRole("treeitem", { name: "Open shared task" });
		expect(screen.getAllByRole("treeitem", { name: "Open shared task" })).toHaveLength(3);
		expect(screen.queryByTestId("pinned-session-list")).not.toBeInTheDocument();
		expect(local).not.toHaveAttribute("aria-current");
		expect(hostA).not.toHaveAttribute("aria-current");
		expect(hostB).toHaveAttribute("aria-current", "page");
		fireEvent.click(hostA);
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/host/$hostId/project/$projectId/session/$sessionId", params: { hostId: "box-a", projectId: "proj-1", sessionId: "shared" } });
		fireEvent.click(hostB);
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/host/$hostId/project/$projectId/session/$sessionId", params: { hostId: "box-b", projectId: "proj-1", sessionId: "shared" } });
		fireEvent.click(local);
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "proj-1", sessionId: "shared" } });
	});

	it("shifts to the adjacent session when killing an active pinned session with multiple remaining sessions", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-3", title: "newest task", updatedAt: "2026-06-30T02:00:00Z" },
						{ ...session, id: "proj-1-2", title: "middle task", updatedAt: "2026-06-30T01:00:00Z" },
						{ ...session, id: "proj-1-1", title: "oldest pinned task", isPinned: true, pinnedAt: "2026-06-30T00:00:00Z", updatedAt: "2026-06-30T00:00:00Z" },
					],
				},
			],
		});

		const projectList = screen.getByTestId("session-list-proj-1");
		const row = within(projectList).getByLabelText("Open oldest pinned task").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith(
				"/api/v1/sessions/{sessionId}/kill",
				expect.objectContaining({ params: { path: { sessionId: "proj-1-1" } } }),
			),
		);
		await waitFor(() =>
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/projects/$projectId/sessions/$sessionId",
				// The pin leads the list, so the row below it is the neighbour.
				params: { projectId: "proj-1", sessionId: "proj-1-3" },
			}),
		);
	});

	it("navigates optimistically when killing the active session", async () => {
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		let resolveKill: (() => void) | undefined;
		postMock.mockImplementation(
			() =>
				new Promise((resolve) => {
					resolveKill = () => resolve({ data: { ok: true }, error: undefined, response: new Response(null, { status: 200 }) });
				}),
		);
		renderSidebar({
			workspaces: [
				{
					...workspace,
					sessions: [
						{ ...session, id: "proj-1-1", title: "first task", updatedAt: "2026-06-30T00:00:00Z" },
					],
				},
			],
		});

		const row = screen.getByLabelText("Open first task").closest<HTMLElement>("[data-session-row]")!;
		await confirmArchiveFromRow(row);

		// Navigation occurs optimistically on click rather than waiting for daemon round-trip.
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/projects/$projectId",
			params: { projectId: "proj-1" },
		});

		resolveKill?.();
	});

	it("downloads the update from the available row's pill", async () => {
		updateStatusMock.mockResolvedValue({ state: "available", version: "9.9.9", releaseNotes: "### Fixes\n- Faster boot" });
		renderSidebar();

		const availableRow = await screen.findByTestId("sidebar-update-available");
		expect(availableRow).toHaveTextContent(/^Update available/);
		// The whole row is the one action, and its label names the version.
		const pill = availableRow;
		expect(pill).toHaveRole("button");
		expect(pill).toHaveAccessibleName("Download update v9.9.9");
		// No dismiss control or second button inside it.
		expect(within(availableRow).queryAllByRole("button")).toHaveLength(0);
		// Nothing is staged yet, so the restart action must not be offered.
		expect(screen.queryByLabelText(/Restart to install update/)).not.toBeInTheDocument();

		await userEvent.click(pill);
		expect(downloadUpdateMock).toHaveBeenCalledTimes(1);
	});

	it("says \"Update available\" in plain text with the dimmed base version beside it", async () => {
		updateStatusMock.mockResolvedValue({ state: "available", version: "0.12.11-nightly.202609021713", releaseNotes: "Faster boot" });
		renderSidebar();

		const availableRow = await screen.findByTestId("sidebar-update-available");
		const word = within(availableRow).getByText(/^Update available/);
		expect(word).not.toHaveClass("decoration-dotted");
		// The nightly's base version, one "v", no build stamp.
		expect(within(availableRow).getByText("v0.12.11", { exact: true })).toHaveClass("text-passive");
		expect(availableRow).not.toHaveTextContent(/Nightly|202609021713/);
		await userEvent.hover(word);
		expect(screen.queryByText("Faster boot")).not.toBeInTheDocument();
		expect(document.querySelector('[data-slot="hover-card-content"]')).toBeNull();
	});

	it("shows download progress as a bar, not a percentage", async () => {
		updateStatusMock.mockResolvedValue({ state: "downloading", version: "9.9.9", percent: 42 });
		renderSidebar();

		const downloadingRow = await screen.findByTestId("sidebar-update-downloading");
		expect(within(downloadingRow).getByText("Downloading update")).toBeVisible();
		expect(within(downloadingRow).getByRole("progressbar")).toHaveAttribute("aria-valuenow", "42");
		expect(downloadingRow).not.toHaveTextContent("%");
		// A download already in flight must not offer a second one.
		expect(screen.queryByLabelText(/Download update/)).not.toBeInTheDocument();
		expect(screen.queryByLabelText(/Restart to install update/)).not.toBeInTheDocument();
	});

	it("keeps failing update checks out of the sidebar", async () => {
		updateStatusMock.mockResolvedValue({ state: "idle", checksFailing: true });
		renderSidebar();

		await waitFor(() => expect(updateStatusMock).toHaveBeenCalled());
		expect(screen.queryByTestId("sidebar-update-failed")).not.toBeInTheDocument();
		expect(screen.queryByLabelText("Retry update")).not.toBeInTheDocument();
	});

	it("keeps a failed check's error out of the sidebar", async () => {
		updateStatusMock.mockResolvedValue({
			state: "error",
			message: "net::ERR_SSL_PROTOCOL_ERROR",
			netError: true,
			errorInfo: { kind: "unreachable", phase: "check" },
		});
		renderSidebar();

		await waitFor(() => expect(updateStatusMock).toHaveBeenCalled());
		expect(screen.queryByText("net::ERR_SSL_PROTOCOL_ERROR")).not.toBeInTheDocument();
		expect(screen.queryByTestId("sidebar-update-failed")).not.toBeInTheDocument();
	});

	it("offers a retry when a download fails", async () => {
		updateStatusMock.mockResolvedValue({
			state: "error",
			message: "Download failed.",
			version: "9.9.9",
			errorInfo: { kind: "generic", phase: "download" },
		});
		renderSidebar();

		const failedRow = await screen.findByTestId("sidebar-update-failed");
		expect(within(failedRow).getByText("Retry")).toBeVisible();
		expect(failedRow).toHaveAccessibleName("Retry");
		expect(failedRow).toHaveAccessibleDescription("Update failed · Couldn't download");
		await userEvent.click(failedRow);
		expect(downloadUpdateMock).toHaveBeenCalledTimes(1);
	});

	it("retries a failed install through the restart confirmation", async () => {
		updateStatusMock.mockResolvedValue({
			state: "error",
			message: "Install failed.",
			errorInfo: { kind: "generic", phase: "install" },
			staged: { version: "9.9.9", stagedAt: Date.now(), escalated: false },
		});
		renderSidebar();

		const failedRow = await screen.findByTestId("sidebar-update-failed");
		expect(failedRow).toHaveTextContent("Update failed · Couldn't install");
		await userEvent.click(failedRow);
		expect(useUiStore.getState().updateInstallPromptOpen).toBe(true);
		expect(downloadUpdateMock).not.toHaveBeenCalled();
	});

	it("checks for updates again when a failed install left nothing staged", async () => {
		updateStatusMock.mockResolvedValue({
			state: "error",
			message: "Couldn't prepare the update.",
			errorInfo: { kind: "generic", phase: "install" },
		});
		renderSidebar();

		const failedRow = await screen.findByTestId("sidebar-update-failed");
		await userEvent.click(failedRow);
		expect(checkUpdateMock).toHaveBeenCalledTimes(1);
		expect(useUiStore.getState().updateInstallPromptOpen).toBe(false);
		expect(downloadUpdateMock).not.toHaveBeenCalled();
	});

	it("keeps a ready install action when a later check fails", async () => {
		updateStatusMock.mockResolvedValue({
			state: "error",
			message: "net::ERR_SSL_PROTOCOL_ERROR",
			staged: { version: "9.9.9", stagedAt: Date.now(), escalated: false },
		});
		renderSidebar();

		expect(await screen.findByTestId("sidebar-update-ready")).toBeVisible();
		expect(screen.getAllByLabelText("Restart to install update v9.9.9")).not.toHaveLength(0);
		expect(screen.queryByText("net::ERR_SSL_PROTOCOL_ERROR")).not.toBeInTheDocument();
	});

	it("keeps restart available for a stalled native stage", async () => {
		updateStatusMock.mockResolvedValue({
			state: "downloaded",
			version: "9.9.9",
			staged: { version: "9.9.9", stagedAt: Date.now(), escalated: false, ready: false },
		});
		renderSidebar();

		expect(await screen.findByTestId("sidebar-update-ready")).toBeVisible();
		expect(screen.getAllByLabelText("Restart to install update v9.9.9")).not.toHaveLength(0);
	});

	it("asks to restart a staged build from a neutral Restart button", async () => {
		updateStatusMock.mockResolvedValue({
			state: "downloaded",
			version: "9.9.9",
			stagedAt: Date.now(),
			escalated: true,
			checksFailing: true,
		});
		renderSidebar();

		const readyRow = await screen.findByTestId("sidebar-update-ready");
		expect(within(readyRow).getByText("Update ready")).toBeVisible();
		// The next step is named in words, on the app's primary surface, not brand blue.
		const action = within(readyRow).getByText("Restart");
		expect(action).toHaveClass("button-raised", "[--button-color:var(--primary)]");
		expect(readyRow.querySelector(".bg-logo-accent")).toBeNull();
		const pill = readyRow;
		expect(pill).toHaveRole("button");
		expect(pill).toHaveAccessibleName("Restart to install update v9.9.9");
		expect(screen.queryByTestId("sidebar-update-failed")).not.toBeInTheDocument();
		// Sits above the account and Settings rows, not overlaid on them.
		const settings = screen.getAllByRole("button", { name: "Settings" })[0];
		expect(readyRow.compareDocumentPosition(settings) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

		await userEvent.click(pill);
		expect(useUiStore.getState().updateInstallPromptOpen).toBe(true);
	});

	it("keeps the staged restart row up while a background check runs", async () => {
		// Regression: the row keyed off `state`, which a routine check drives
		// through checking/available/not-available while the staged build is
		// untouched, so the row blinked out of existence every 15 minutes on
		// nightly. `staged` is stamped on every status for exactly this reason.
		const stagedAt = Date.now();
		updateStatusMock.mockResolvedValue({
			state: "checking",
			staged: { version: "9.9.9", stagedAt, escalated: false },
		});
		renderSidebar();

		expect(await screen.findAllByLabelText("Restart to install update v9.9.9")).not.toHaveLength(0);
		expect(screen.getByTestId("sidebar-update-ready")).toBeVisible();
	});

	it("names a staged nightly by its base version", async () => {
		updateStatusMock.mockResolvedValue({
			state: "downloaded",
			version: "0.12.11-nightly.202609021713",
			stagedAt: Date.now(),
		});
		renderSidebar();

		const readyRow = await screen.findByTestId("sidebar-update-ready");
		expect(within(readyRow).queryByText(/Nightly|Sep/)).not.toBeInTheDocument();
		expect(screen.getAllByLabelText("Restart to install update v0.12.11")).not.toHaveLength(0);
	});

	it("shows nothing while AO is up to date", async () => {
		updateStatusMock.mockResolvedValue({ state: "idle" });
		renderSidebar();

		await waitFor(() => expect(updateStatusMock).toHaveBeenCalled());
		expect(screen.queryByTestId(/^sidebar-update-/)).not.toBeInTheDocument();
	});

	it("commits a project drop", () => {
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha" },
				{ ...workspace, id: "bravo", name: "Bravo" },
			],
		});

		const bravoRow = document.querySelector('[data-project-drag-row][data-project-id="bravo"]')!;
		const alphaTarget = document.querySelector('li[data-project-drop-target][data-project-id="alpha"]')!;
		fireDrag("dragStart", bravoRow, {});
		// jsdom rows measure as zero-height, so clientY 0 lands in the top half — drop before Alpha.
		fireDrag("dragOver", alphaTarget, { clientY: 0 });
		fireDrag("drop", alphaTarget, {});

		expect(Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent)).toEqual(["Bravo", "Alpha"]);
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.project-order") ?? "null")).toEqual(["bravo", "alpha"]);
	});

	it("pins a project to the top from its context menu and unpins it from the row", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha" },
				{ ...workspace, id: "bravo", name: "Bravo" },
			],
		});
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);

		fireEvent.contextMenu(document.querySelector('[data-project-id="bravo"] [data-project-label]')!);
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Pin to top" }));

		expect(labels()).toEqual(["Bravo", "Alpha"]);
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.pinned-projects") ?? "null")).toEqual(["bravo"]);
		const unpin = screen.getByRole("button", { name: "Unpin" });
		expect(unpin.closest("[data-project-id]")).toHaveAttribute("data-project-id", "bravo");

		await user.click(unpin);
		expect(labels()).toEqual(["Bravo", "Alpha"]);
		expect(screen.queryByRole("button", { name: "Unpin" })).not.toBeInTheDocument();
		expect(useSidebarOrderStore.getState().pinnedProjectIds).toEqual([]);
	});

	it("hides a project on one machine from its menu, leaving the same project elsewhere listed", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{ ...workspace, id: "web", name: "web", sessions: [] }],
			remoteHosts: [
				{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" },
				{ hostId: "m6", label: "Studio box", url: "http://m6:3001", status: "connected" },
			],
			remoteWorkspaces: [
				{ ...workspace, id: "web", name: "web", hostId: "m4", sessions: [] },
				{ ...workspace, id: "web", name: "web", hostId: "m6", sessions: [] },
			],
		});
		const rows = () => Array.from(document.querySelectorAll("li[data-project-id]"), (node) => `${node.getAttribute("data-project-id")}@${node.getAttribute("data-host-id") ?? "local"}`);
		expect(rows()).toEqual(["web@local", "web@m4", "web@m6"]);

		await user.click(screen.getByRole("button", { name: "Project actions for web · Build box" }));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));

		expect(rows()).toEqual(["web@local", "web@m6"]);
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.hidden-projects") ?? "null")).toEqual(["remote:m4:web"]);
	});

	it("lists hidden projects behind one N hidden row and shows them again", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha", sessions: [] },
				{ ...workspace, id: "bravo", name: "Bravo", sessions: [] },
			],
		});
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);
		expect(screen.queryByRole("treeitem", { name: /Hidden projects/ })).not.toBeInTheDocument();

		fireEvent.contextMenu(document.querySelector('[data-project-id="bravo"] [data-project-label]')!);
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));
		expect(labels()).toEqual(["Alpha"]);

		const toggle = screen.getByRole("treeitem", { name: "Hidden projects: 1" });
		expect(toggle).toHaveTextContent("1 hidden");
		expect(toggle).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("button", { name: "Show Bravo" })).not.toBeInTheDocument();

		await user.click(toggle);
		expect(toggle).toHaveAttribute("aria-expanded", "true");
		const group = screen.getByRole("list", { name: "Hidden projects" });
		expect(toggle).toHaveAttribute("aria-controls", group.id);
		await user.click(within(group).getByRole("button", { name: "Show Bravo" }));

		expect(labels()).toEqual(["Alpha", "Bravo"]);
		expect(screen.queryByRole("treeitem", { name: /Hidden projects/ })).not.toBeInTheDocument();
		expect(window.localStorage.getItem("ao.sidebar.hidden-projects")).toBeNull();
		await waitFor(() => expect(document.activeElement?.closest("li[data-project-id]")).toHaveAttribute("data-project-id", "bravo"));
	});

	it("hides a remote machine's Sessions row and brings it back the same way", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" }],
			remoteWorkspaces: [
				{ id: STANDALONE_WORKSPACE_ID, name: "Sessions", kind: STANDALONE_PROJECT_KIND, path: "", hostId: "m4", sessions: [] },
			],
		});
		const sessionsRow = () => document.querySelector(`li[data-project-id="${STANDALONE_WORKSPACE_ID}"][data-host-id="m4"]`);
		expect(sessionsRow()).not.toBeNull();

		await user.click(screen.getByRole("button", { name: "Project actions for Sessions · Build box" }));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));
		expect(sessionsRow()).toBeNull();
		expect(useSidebarOrderStore.getState().hiddenProjectKeys).toEqual([`remote:m4:${encodeURIComponent(STANDALONE_WORKSPACE_ID)}`]);


		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		const group = screen.getByRole("list", { name: "Hidden projects" });
		await user.click(within(group).getByRole("button", { name: "Show Sessions · Build box" }));
		expect(sessionsRow()).not.toBeNull();
	});

	it("keeps hidden projects out of the list after a restart, per machine", () => {
		window.localStorage.setItem("ao.sidebar.hidden-projects", JSON.stringify(["remote:m6:web", "alpha"]));
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["remote:m6:web", "alpha"] });
		renderSidebar({
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }, { ...workspace, id: "web", name: "web", sessions: [] }],
			remoteHosts: [
				{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" },
				{ hostId: "m6", label: "Studio box", url: "http://m6:3001", status: "connected" },
			],
			remoteWorkspaces: [
				{ ...workspace, id: "web", name: "web", hostId: "m4", sessions: [] },
				{ ...workspace, id: "web", name: "web", hostId: "m6", sessions: [] },
			],
		});
		const rows = Array.from(document.querySelectorAll("li[data-project-id]"), (node) => `${node.getAttribute("data-project-id")}@${node.getAttribute("data-host-id") ?? "local"}`);
		expect(rows).toEqual(["web@local", "web@m4"]);
		expect(screen.getAllByRole("treeitem", { name: "Hidden projects: 2" })).toHaveLength(1);
	});

	it("lists quiet rows in saved machine order with passive machine captions", () => {
		renderSidebar({
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [
				{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" },
				{ hostId: "m6", label: "Studio box", url: "http://m6:3001", status: "connected" },
			],
			remoteWorkspaces: [
				{ ...workspace, id: "web", name: "web", hostId: "m4", sessions: [] },
				{ ...workspace, id: "web", name: "web", hostId: "m6", sessions: [] },
			],
		});
		const order = Array.from(document.querySelectorAll("[data-machine-header], li[data-project-id]"), (node) =>
			node.hasAttribute("data-machine-header") ? `# ${node.textContent}` : `${node.getAttribute("data-project-id")}@${node.getAttribute("data-host-id") ?? "local"}`);
		expect(order).toEqual(["alpha@local", "web@m4", "web@m6"]);
		for (const row of document.querySelectorAll("li[data-project-id]")) {
			expect(row.querySelector("[data-machine-caption]")).toHaveClass("text-caption", "text-passive");
		}
		// The machine is still in the row's accessible name.
		expect(screen.getByRole("button", { name: "Project actions for web · Build box" })).toBeInTheDocument();
	});

	it("folds the Projects list and remembers it without machine sections", async () => {
		const user = userEvent.setup();
		renderSidebar({
			remoteHosts: [{ hostId: "box", label: "Build box", url: "http://box.test", status: "connected" }],
			remoteWorkspaces: [{ ...workspace, hostId: "box", sessions: [] }],
		});
		const toggle = screen.getByRole("treeitem", { name: "Projects" });
		await user.click(toggle);
		expect(toggle).toHaveAttribute("aria-expanded", "false");
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.sections") ?? "null").projects).toBe(false);
		await user.click(toggle);
		expect(toggle).toHaveAttribute("aria-expanded", "true");
		expect(document.querySelectorAll("[data-machine-header]")).toHaveLength(0);
	});

	it("keeps hidden preferences on load error and excludes unavailable or unauthorized hosts", async () => {
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["alpha", "remote:offline:web", "remote:denied:web", "remote:removed:web"] });
		renderSidebar({
			workspaceError: "Load failed",
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [
				{ hostId: "offline", label: "Build box", url: "http://build.test", status: "offline" },
				{ hostId: "denied", label: "Studio box", url: "http://studio.test", status: "offline", failureReason: "unauthorized" },
			],
			remoteWorkspaces: ["offline", "denied", "removed"].map((hostId) => ({ ...workspace, id: "web", name: "Web", hostId, sessions: [] })),
		});
		const user = userEvent.setup();
		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		expect(screen.queryByRole("button", { name: "Show Alpha" })).toBeNull();
		expect(useSidebarOrderStore.getState().hiddenProjectKeys).toContain("alpha");
		expect(screen.getByRole("button", { name: "Show Web · Build box" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Show Web · Studio box" })).toBeNull();
		expect(screen.getByRole("button", { name: "Retry Studio box" })).toBeInTheDocument();
	});

	it("reveals a remote session opened before its host list arrives", async () => {
		window.localStorage.setItem("ao.sidebar.machines-closed", JSON.stringify(["m4"]));
		mockParams.hostId = "m4";
		mockParams.projectId = "web";
		mockParams.sessionId = "web-1";
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const noop = vi.fn().mockResolvedValue(undefined);
		const hosts = [{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" as const }];
		const web = { ...workspace, id: "web", name: "web", hostId: "m4" };
		const tree = (remoteWorkspaces: WorkspaceSummary[]) => (
			<QueryClientProvider client={client}><TooltipProvider><SidebarProvider>
				<Sidebar workspaces={[{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }]} remoteHosts={hosts} remoteWorkspaces={remoteWorkspaces} onCloneProject={noop} onCreateProject={noop} onInitializeProject={noop} onRemoveProject={noop} onCreateRemoteProject={noop} onInitializeRemoteProject={noop} />
			</SidebarProvider></TooltipProvider></QueryClientProvider>
		);
		const webRow = () => document.querySelector('li[data-project-id="web"][data-host-id="m4"]');
		// The route is there before the host's sessions are.
		const view = render(tree([{ ...web, sessions: [] }]));
		expect(webRow()).not.toBeNull();

		const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
		try {
			view.rerender(tree([{ ...web, sessions: [{ ...session, id: "web-1", workspaceId: "web", title: "Web task" }] }]));
			await waitFor(() => expect(webRow()).not.toBeNull());
			// The active row is brought into view after the late reveal.
			await waitFor(() => expect(scroll.mock.contexts.some((element) => (element as Element).getAttribute("aria-label")?.includes("Web task"))).toBe(true));
		} finally {
			scroll.mockRestore();
		}
	});

	it("drops a pending remote reveal when a namesake session on another machine is opened", async () => {
		window.localStorage.setItem("ao.sidebar.machines-closed", JSON.stringify(["m4", "m6"]));
		mockParams.hostId = "m4";
		mockParams.projectId = "web";
		mockParams.sessionId = "web-1";
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const noop = vi.fn().mockResolvedValue(undefined);
		const hosts = [
			{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" as const },
			{ hostId: "m6", label: "Studio box", url: "http://m6:3001", status: "connected" as const },
		];
		const web = (hostId: string, loaded: boolean) => ({ ...workspace, id: "web", name: "web", hostId, sessions: loaded ? [{ ...session, id: "web-1", workspaceId: "web", title: `Web task ${hostId}` }] : [] });
		const tree = (remoteWorkspaces: WorkspaceSummary[]) => (
			<QueryClientProvider client={client}><TooltipProvider><SidebarProvider>
				<Sidebar workspaces={[{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }]} remoteHosts={hosts} remoteWorkspaces={remoteWorkspaces} onCloneProject={noop} onCreateProject={noop} onInitializeProject={noop} onRemoveProject={noop} onCreateRemoteProject={noop} onInitializeRemoteProject={noop} />
			</SidebarProvider></TooltipProvider></QueryClientProvider>
		);
		const row = (hostId: string) => document.querySelector(`li[data-project-id="web"][data-host-id="${hostId}"]`);
		// M4's session is pending; the person moves to the same id on M6, which is loaded.
		const view = render(tree([web("m4", false), web("m6", true)]));
		act(() => {
			mockParams.hostId = "m6";
			notifyRouteChange();
		});
		await waitFor(() => expect(row("m6")).not.toBeNull());
		// A late load must not steal selection from the other machine.
		view.rerender(tree([web("m4", true), web("m6", true)]));
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
		expect(row("m4")?.querySelector("[aria-current=page]")).toBeNull();
	});

	it("keeps cached rows visible with offline captions even with legacy machine folds", () => {
		window.localStorage.setItem("ao.sidebar.machines-closed", JSON.stringify(["m4"]));
		renderSidebar({
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "offline", cantReach: true }],
			remoteWorkspaces: [{ ...workspace, id: "web", name: "web", hostId: "m4", sessions: [] }],
		});
		expect(screen.queryByRole("button", { name: "Retry Build box" })).toBeNull();
		expect(document.querySelector('li[data-project-id="web"][data-host-id="m4"] [data-machine-caption]')).toHaveTextContent("Build boxCan't reach");
		expect(document.querySelector('li[data-project-id="web"][data-host-id="m4"] [data-sidebar-nav-row]')).toHaveAttribute("aria-description", "Build box · Can't reach this host");
	});

	it.each(["v1", "v2"] as const)("opens Add Project on an empty machine from the Projects + menu in %s", async (mode) => {
		mockOrchestratorMode = mode;
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" }],
			remoteWorkspaces: [],
		});
		const before = useUiStore.getState().createProjectNonce;

		await user.click(screen.getByRole("button", { name: mode === "v2" ? "New orchestrator" : "New project" }));
		await user.click(await screen.findByRole("menuitem", { name: "New project on Build box" }));
		expect(useUiStore.getState().createProjectNonce).toBe(before + 1);
		expect(useUiStore.getState().createProjectHostId).toBe("m4");
		expect(await screen.findByRole("combobox", { name: "Machine" })).toHaveTextContent("Build box");

		await user.keyboard("{Escape}");
		await user.click(screen.getByRole("button", { name: mode === "v2" ? "New orchestrator" : "New project" }));
		await user.click(await screen.findByRole("menuitem", { name: "New project on this computer" }));
		expect(useUiStore.getState().createProjectHostId).toBeUndefined();
	});

	it("shows no machine sections while no other machine is saved", () => {
		renderSidebar({ workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }] });
		expect(document.querySelector("[data-machine-header]")).toBeNull();
	});

	it("hides a Cloud project without hiding a local project with the same id", async () => {
		const user = userEvent.setup();
		// A local project "web" (not loaded here) is hidden under its bare id.
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["web"] });
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha", sessions: [] },
				{ ...workspace, id: "web", name: "web cloud", kind: "cloud", cloudOrgId: "org-1", path: "", sessions: [] },
			],
		});
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);
		expect(labels()).toEqual(["Alpha", "web cloud"]);

		fireEvent.contextMenu(screen.getByText("web cloud"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));
		expect(labels()).toEqual(["Alpha"]);
		// Showing the Cloud project again leaves the local project's hide alone.
		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		await user.click(screen.getByRole("button", { name: "Show web cloud" }));
		expect(labels()).toEqual(["Alpha", "web cloud"]);
		expect(useSidebarOrderStore.getState().hiddenProjectKeys).toEqual(["web"]);
	});

	it("keeps a hidden project's place when another project is dragged", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha", sessions: [] },
				{ ...workspace, id: "bravo", name: "Bravo", sessions: [] },
				{ ...workspace, id: "charlie", name: "Charlie", sessions: [] },
			],
		});
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);
		fireEvent.contextMenu(document.querySelector('[data-project-id="bravo"] [data-project-label]')!);
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));

		const charlieRow = document.querySelector('[data-project-drag-row][data-project-id="charlie"]')!;
		const alphaTarget = document.querySelector('li[data-project-drop-target][data-project-id="alpha"]')!;
		fireDrag("dragStart", charlieRow, {});
		fireDrag("dragOver", alphaTarget, { clientY: 0 });
		fireDrag("drop", alphaTarget, {});
		expect(labels()).toEqual(["Charlie", "Alpha"]);
		expect(useSidebarOrderStore.getState().projectOrder).toEqual(["charlie", "bravo", "alpha"]);

		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		await user.click(screen.getByRole("button", { name: "Show Bravo" }));
		expect(labels()).toEqual(["Charlie", "Bravo", "Alpha"]);
	});

	it("keeps a project's dragged session order through hide and show", async () => {
		const user = userEvent.setup();
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [
					{ ...session, id: "first", title: "First", updatedAt: "2026-06-30T01:00:00Z" },
					{ ...session, id: "second", title: "Second", updatedAt: "2026-06-30T00:00:00Z" },
				],
			}],
		});
		const order = () => Array.from(document.querySelectorAll('[data-testid="session-list-proj-1"] button[aria-label^="Open "]'), (node) => node.getAttribute("aria-label"));
		act(() => dragEnds.get("sidebar-sessions-proj-1")?.({ active: { id: "second" }, over: { id: "first" } }));
		expect(order()).toEqual(["Open Second", "Open First"]);

		fireEvent.contextMenu(document.querySelector('[data-project-id="proj-1"] [data-project-label]')!);
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "Hide project" }));
		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		await user.click(screen.getByRole("button", { name: "Show Project One" }));

		expect(order()).toEqual(["Open Second", "Open First"]);
		expect(useSidebarOrderStore.getState().sessionOrders["proj-1"]).toEqual(["second", "first"]);
	});

	it("still lists hidden remote projects while the local project list fails", async () => {
		const user = userEvent.setup();
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["remote:m4:web", "alpha"] });
		renderSidebar({
			workspaceError: "daemon unreachable",
			workspaces: [{ ...workspace, id: "alpha", name: "Alpha", sessions: [] }],
			remoteHosts: [{ hostId: "m4", label: "Build box", url: "http://m4:3001", status: "connected" }],
			remoteWorkspaces: [{ ...workspace, id: "web", name: "web", hostId: "m4", sessions: [] }],
		});

		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		const group = screen.getByRole("list", { name: "Hidden projects" });
		expect(within(group).queryByText("Alpha")).not.toBeInTheDocument();
		await user.click(within(group).getByRole("button", { name: "Show web · Build box" }));
		expect(document.querySelector('li[data-project-id="web"][data-host-id="m4"]')).not.toBeNull();
	});

	it("reveals and focuses a shown project that lands past Show more", async () => {
		const user = userEvent.setup();
		const projects = Array.from({ length: 12 }, (_, index) => ({ ...workspace, id: `p${index}`, name: `P${index}`, sessions: [] }));
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["p11"] });
		renderSidebar({ workspaces: projects });
		expect(document.querySelector('li[data-project-id="p11"]')).toBeNull();
		expect(screen.getByRole("button", { name: /Show 1 more/ })).toBeInTheDocument();

		await user.click(screen.getByRole("treeitem", { name: "Hidden projects: 1" }));
		await user.click(screen.getByRole("button", { name: "Show P11" }));

		await waitFor(() => expect(document.activeElement?.closest("li[data-project-id]")).toHaveAttribute("data-project-id", "p11"));
	});

	it("lists a project whose id is an Object property name", () => {
		renderSidebar({
			workspaces: [{ ...workspace, id: "constructor", name: "constructor", sessions: [{ ...session, id: "c-1", workspaceId: "constructor", title: "Ship it" }] }],
		});
		expect(document.querySelector('li[data-project-id="constructor"]')).not.toBeNull();
		expect(screen.getByRole("treeitem", { name: /Open Ship it/ })).toBeInTheDocument();
	});

	it("offers Hide project on a local row right after Pin to top", async () => {
		renderSidebar({ workspaces: [{ ...workspace, id: "alpha", name: "Alpha" }] });
		fireEvent.contextMenu(document.querySelector('[data-project-id="alpha"] [data-project-label]')!);
		await openOrganize();
		const items = await screen.findAllByRole("menuitem");
		expect(items.indexOf(screen.getByRole("menuitem", { name: "Hide project" }))).toBe(items.indexOf(screen.getByRole("menuitem", { name: /^Pin to top\b/ })) + 1);
	});

	it("does not drop an unpinned project into the pinned group", () => {
		useSidebarOrderStore.setState({ pinnedProjectIds: ["alpha"] });
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha" },
				{ ...workspace, id: "bravo", name: "Bravo" },
			],
		});

		const bravoRow = document.querySelector('[data-project-drag-row][data-project-id="bravo"]')!;
		const alphaTarget = document.querySelector('li[data-project-drop-target][data-project-id="alpha"]')!;
		fireDrag("dragStart", bravoRow, {});
		fireDrag("dragOver", alphaTarget, { clientY: 0 });
		fireDrag("drop", alphaTarget, {});

		expect(Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent)).toEqual(["Alpha", "Bravo"]);
	});

	it("keeps the ad hoc group out of the project list and its drag ordering", () => {
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha" },
				{ ...workspace, id: "bravo", name: "Bravo" },
				{
					id: STANDALONE_WORKSPACE_ID,
					name: "Scratchpad",
					kind: STANDALONE_PROJECT_KIND,
					path: "",
					// One agent, so the section shows beside the projects.
					sessions: [{ ...session, id: "adhoc-1", workspaceId: STANDALONE_WORKSPACE_ID, title: "Ad hoc agent" }],
				},
			],
		});
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);

		// The ad hoc group is its own section, never a row in the project list.
		expect(labels()).toEqual(["Alpha", "Bravo"]);
		expect(document.querySelector(`li[data-project-id="${STANDALONE_WORKSPACE_ID}"]`)).toBeNull();
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toBeInTheDocument();

		const bravoRow = document.querySelector('[data-project-drag-row][data-project-id="bravo"]')!;
		const alphaTarget = document.querySelector('li[data-project-drop-target][data-project-id="alpha"]')!;
		fireDrag("dragStart", bravoRow, {});
		// jsdom rows measure as zero-height, so clientY 0 lands in the top half — drop before Alpha.
		fireDrag("dragOver", alphaTarget, { clientY: 0 });
		fireDrag("drop", alphaTarget, {});
		expect(labels()).toEqual(["Bravo", "Alpha"]);
	});

	it("commits a session drop within its project", () => {
		renderSidebar({
			workspaces: [{
				...workspace,
				sessions: [
					{ ...session, id: "first", title: "First", updatedAt: "2026-06-30T01:00:00Z" },
					{ ...session, id: "second", title: "Second", updatedAt: "2026-06-30T00:00:00Z" },
				],
			}],
		});

		act(() => dragEnds.get("sidebar-sessions-proj-1")?.({ active: { id: "second" }, over: { id: "first" } }));

		expect(Array.from(document.querySelectorAll('[data-testid="session-list-proj-1"] button[aria-label^="Open "]'), (node) => node.getAttribute("aria-label"))).toEqual([
			"Open Second",
			"Open First",
		]);
	});

	it("shows the shared drop line over a project drop target until the drag ends", () => {
		renderSidebar({
			workspaces: [
				{ ...workspace, id: "alpha", name: "Alpha" },
				{ ...workspace, id: "bravo", name: "Bravo" },
			],
		});

		const bravoRow = document.querySelector('[data-project-drag-row][data-project-id="bravo"]')!;
		const alphaTarget = document.querySelector('li[data-project-drop-target][data-project-id="alpha"]')!;
		fireDrag("dragStart", bravoRow, {});
		fireDrag("dragOver", alphaTarget, { clientY: 0 });
		expect(document.querySelector(".drop-line")).not.toBeNull();

		fireDrag("dragEnd", bravoRow, {});
		expect(document.querySelector(".drop-line")).toBeNull();
	});
});

describe("resolveNextNavigationAfterSessionKill", () => {
	const ws: WorkspaceSummary = {
		...workspace,
		sessions: [
			{ ...session, id: "s-1", title: "Task 1", updatedAt: "2026-06-30T00:00:00Z" },
			{ ...session, id: "s-2", title: "Task 2", updatedAt: "2026-06-30T01:00:00Z" },
			{ ...session, id: "s-3", title: "Task 3", updatedAt: "2026-06-30T02:00:00Z" },
		],
	};

	it("selects previous session when killing middle session in default order", () => {
		// sortedWorkerSessions orders newest first: [s-3, s-2, s-1]
		const route = resolveNextNavigationAfterSessionKill(ws, "s-2");
		expect(route).toEqual({ target: "session", sessionId: "s-3" });
	});

	it("selects first remaining session when killing the first session", () => {
		const route = resolveNextNavigationAfterSessionKill(ws, "s-3");
		expect(route).toEqual({ target: "session", sessionId: "s-2" });
	});

	it("respects custom display order when provided", () => {
		const customOrder: WorkspaceSession[] = [
			{ ...session, id: "s-1", title: "Task 1" },
			{ ...session, id: "s-2", title: "Task 2" },
			{ ...session, id: "s-3", title: "Task 3" },
		];
		const route = resolveNextNavigationAfterSessionKill(ws, "s-2", customOrder);
		expect(route).toEqual({ target: "session", sessionId: "s-1" });
	});

	it("falls back to active orchestrator if no worker sessions remain", () => {
		const wsWithOrch: WorkspaceSummary = {
			...workspace,
			sessions: [
				{ ...session, id: "s-1", title: "Task 1" },
				{ ...session, id: "orch-1", kind: "orchestrator", isTerminated: false },
			],
		};
		const route = resolveNextNavigationAfterSessionKill(wsWithOrch, "s-1");
		expect(route).toEqual({ target: "session", sessionId: "orch-1" });
	});

	it("falls back to project board if orchestrator is terminated", () => {
		const wsWithDeadOrch: WorkspaceSummary = {
			...workspace,
			sessions: [
				{ ...session, id: "s-1", title: "Task 1" },
				{ ...session, id: "orch-1", kind: "orchestrator", isTerminated: true },
			],
		};
		const route = resolveNextNavigationAfterSessionKill(wsWithDeadOrch, "s-1");
		expect(route).toEqual({ target: "project" });
	});

	it("falls back to project board if workspace is undefined", () => {
		const route = resolveNextNavigationAfterSessionKill(undefined, "s-1");
		expect(route).toEqual({ target: "project" });
	});
});

describe("Sidebar session switch rendering", () => {
	it("re-renders only the rows whose active state changed when switching across projects", () => {
		const noop = () => vi.fn().mockResolvedValue(undefined);
		const p1 = { ...workspace, sessions: [{ ...session, id: "p1-a", title: "one a" }, { ...session, id: "p1-b", title: "one b" }] };
		const p2: WorkspaceSummary = {
			...workspace,
			id: "proj-2",
			name: "Project Two",
			path: "/repo/project-two",
			sessions: [
				{ ...session, id: "p2-a", workspaceId: "proj-2", workspaceName: "Project Two", title: "two a" },
				{ ...session, id: "p2-b", workspaceId: "proj-2", workspaceName: "Project Two", title: "two b" },
			],
		};
		let workspaces = [p1, p2];
		window.localStorage.setItem("ao.sidebar.expanded-projects", JSON.stringify([p1.id, p2.id]));
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const handlers = {
			onCloneProject: noop(),
			onCreateProject: noop(),
			onInitializeProject: noop(),
			onRemoveProject: noop(),
			onCreateRemoteProject: noop(),
			onInitializeRemoteProject: noop(),
		};
		const tree = () => (
			<QueryClientProvider client={client}>
				<TooltipProvider>
					<SidebarProvider>
						<Sidebar workspaces={workspaces} {...handlers} />
					</SidebarProvider>
				</TooltipProvider>
			</QueryClientProvider>
		);
		mockParams.projectId = p1.id;
		mockParams.sessionId = "p1-a";
		const view = render(tree());
		expect(screen.getByLabelText("Open two b")).toBeInTheDocument();

		sessionRowRenders.clear();
		mockParams.projectId = p2.id;
		mockParams.sessionId = "p2-a";
		act(() => notifyRouteChange());

		expect([...sessionRowRenders.keys()].sort()).toEqual(["p1-a", "p2-a"]);

		// Opening a session refreshes its project (its viewed state changes). Only
		// the changed row may re-render, not every sortable row in that project.
		const refreshed = { ...p2, sessions: [{ ...p2.sessions[0]!, updatedAt: "2026-07-01T00:00:00Z" }, p2.sessions[1]!] };
		workspaces = [p1, refreshed];
		sessionRowRenders.clear();
		view.rerender(tree());

		expect([...sessionRowRenders.keys()]).toEqual(["p2-a"]);
	});
});

describe("Sidebar active-session reveal", () => {
	const noop = () => vi.fn().mockResolvedValue(undefined);
	const other: WorkspaceSession = { ...session, id: "proj-1-2", title: "second task" };
	const orchestrator: WorkspaceSession = { ...session, id: "proj-1-orc", kind: "orchestrator", title: "Orchestrator" };
	const scratch: WorkspaceSession = {
		...session,
		id: "adhoc-1",
		title: "scratch note",
		workspaceId: STANDALONE_WORKSPACE_ID,
		workspaceName: "Scratchpad",
	};
	const scratchpad = {
		id: STANDALONE_WORKSPACE_ID,
		name: "Scratchpad",
		kind: STANDALONE_PROJECT_KIND,
		path: "",
		sessions: [scratch],
	};

	const projectTwo: WorkspaceSummary = {
		...workspace,
		id: "proj-2",
		name: "Project Two",
		path: "/repo/project-two",
		sessions: [{ ...session, id: "proj-2-1", workspaceId: "proj-2", workspaceName: "Project Two", title: "other task" }],
	};
	const orchestratorRoute = {
		to: "/projects/$projectId/sessions/$sessionId",
		params: { projectId: workspace.id, sessionId: orchestrator.id },
	};

	function mount(expandedProjectIds: string[], extraProjects: WorkspaceSummary[] = []) {
		window.localStorage.setItem("ao.sidebar.expanded-projects", JSON.stringify(expandedProjectIds));
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const tree = () => (
			<QueryClientProvider client={client}>
				<TooltipProvider>
					<SidebarProvider>
						<Sidebar
							workspaces={[{ ...workspace, sessions: [session, other, orchestrator] }, ...extraProjects, scratchpad]}
							onCloneProject={noop()}
							onCreateProject={noop()}
							onInitializeProject={noop()}
							onRemoveProject={noop()}
							onCreateRemoteProject={noop()}
							onInitializeRemoteProject={noop()}
						/>
					</SidebarProvider>
				</TooltipProvider>
			</QueryClientProvider>
		);
		const view = render(tree());
		return {
			// Pass null for a projectless route such as /sessions/$sessionId.
			go: (sessionId: string | undefined, projectId: string | null = sessionId ? workspace.id : null) => {
				mockParams.projectId = projectId ?? undefined;
				mockParams.sessionId = sessionId;
				view.rerender(tree());
			},
		};
	}

	// Lets the reveal's animation frames run.
	async function settle() {
		await act(async () => {
			await new Promise((resolve) => setTimeout(resolve, 50));
		});
	}

	// The mocked router only records navigation; `go` then lands on the route,
	// as the real router would, so the reveal sees the session change.
	async function pressOrchestratorButton(user: ReturnType<typeof userEvent.setup>, key?: "{Enter}" | " ") {
		const button = screen.getByRole("button", { name: "Open Project One orchestrator" });
		if (key) {
			button.focus();
			await user.keyboard(key);
		} else {
			await user.click(button);
		}
		expect(navigateMock).toHaveBeenLastCalledWith(orchestratorRoute);
	}

	it.each([
		["a click", undefined],
		["Enter", "{Enter}"],
		["Space", " "],
	] as const)("opens the orchestrator chat on %s without expanding its collapsed project or touching another", async (_, key) => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const user = userEvent.setup();
		const { go } = mount([projectTwo.id], [projectTwo]);

		await pressOrchestratorButton(user, key);
		go(orchestrator.id);
		await settle();

		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Open Project One orchestrator" })).toHaveAttribute("aria-current", "page");
		expect(screen.getByLabelText("Toggle Project Two sessions")).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByLabelText("Open other task")).toBeInTheDocument();
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual([projectTwo.id]);
	});

	it("keeps an expanded project's sessions listed when its orchestrator opens from a worker", async () => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const user = userEvent.setup();
		const { go } = mount([workspace.id], [projectTwo]);
		go(session.id);
		expect(await screen.findByLabelText("Open fix login")).toHaveAttribute("aria-current", "page");

		await pressOrchestratorButton(user);
		go(orchestrator.id);
		await settle();

		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByLabelText("Open fix login")).not.toHaveAttribute("aria-current");
		expect(screen.getByLabelText("Open second task")).toBeInTheDocument();
		expect(screen.getByLabelText("Toggle Project Two sessions")).toHaveAttribute("aria-expanded", "false");
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual([workspace.id]);
	});

	it("leaves a collapsed project collapsed when its orchestrator chat is already open", async () => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const user = userEvent.setup();
		const { go } = mount([]);
		go(orchestrator.id);
		await settle();
		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");

		await pressOrchestratorButton(user);
		go(orchestrator.id);
		await settle();

		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual([]);
	});

	it("still reveals the next session after the orchestrator opened from its button", async () => {
		useUiStore.setState({ openOrchestratorOnProjectClick: false });
		const user = userEvent.setup();
		const { go } = mount([]);
		await pressOrchestratorButton(user);
		go(orchestrator.id);
		await settle();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");

		go(other.id);

		expect(await screen.findByLabelText("Open second task")).toHaveAttribute("aria-current", "page");
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "true");
	});

	it("keeps a closed Scratchpad closed when a project's orchestrator opens", async () => {
		window.localStorage.setItem("ao.sidebar.sections", JSON.stringify({ scratchpad: false }));
		const { go } = mount([workspace.id]);
		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toHaveAttribute("aria-expanded", "false");

		go(orchestrator.id);
		await act(async () => {
			await new Promise((resolve) => setTimeout(resolve, 50));
		});

		expect(screen.getByRole("treeitem", { name: "Scratchpad" })).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByText("scratch note")).not.toBeInTheDocument();
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.sections") ?? "null")).toMatchObject({ scratchpad: false });
	});

	it("reopens Projects and its closed Sessions row to reveal an active standalone session", async () => {
		window.localStorage.setItem("ao.sidebar.sections", JSON.stringify({ projects: false, scratchpad: false }));
		const { go } = mount([workspace.id]);

		go(scratch.id, null);

		expect(await screen.findByLabelText("Open scratch note")).toHaveAttribute("aria-current", "page");
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "true");
	});

	it("expands the collapsed project and scrolls the active row into view when the session changes", async () => {
		const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
		const { go } = mount([]);
		expect(screen.queryByLabelText("Open second task")).not.toBeInTheDocument();

		go(other.id);

		const row = await screen.findByLabelText("Open second task");
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "true");
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual([workspace.id]);
		await waitFor(() => expect(scroll).toHaveBeenCalledWith({ block: "nearest" }));
		expect(scroll.mock.contexts.at(-1)).toBe(row);
	});

	it("reopens a closed Projects section to reveal the active session", async () => {
		const user = userEvent.setup();
		const { go } = mount([workspace.id]);
		await user.click(screen.getByRole("treeitem", { name: "Projects" }));
		expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "false");

		go(session.id);

		await waitFor(() => expect(screen.getByRole("treeitem", { name: "Projects" })).toHaveAttribute("aria-expanded", "true"));
		expect(await screen.findByLabelText("Open fix login")).toHaveAttribute("aria-current", "page");
	});

	it("does not re-expand a project the user collapses while staying on the same session", async () => {
		const user = userEvent.setup();
		const { go } = mount([workspace.id]);
		go(session.id);
		await screen.findByLabelText("Open fix login");

		await user.click(screen.getByLabelText("Toggle Project One sessions"));
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();

		go(session.id);
		await act(async () => {
			await new Promise((resolve) => setTimeout(resolve, 50));
		});
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open fix login")).not.toBeInTheDocument();
	});
});

// The shell's re-renders no longer reach the memoized Sidebar, so it has to
// follow every store it reads by itself. Each test renders it once with props
// that keep their identity, then changes only the real store.
describe("Memoized Sidebar with unchanged props", () => {
	const handlers = {
		onCloneProject: vi.fn().mockResolvedValue(undefined),
		onCreateProject: vi.fn().mockResolvedValue(undefined),
		onInitializeProject: vi.fn().mockResolvedValue(undefined),
		onRemoveProject: vi.fn().mockResolvedValue(undefined),
		onCreateRemoteProject: vi.fn().mockResolvedValue(undefined),
		onInitializeRemoteProject: vi.fn().mockResolvedValue(undefined),
	};
	const alpha: WorkspaceSummary = {
		...workspace,
		id: "alpha",
		name: "Alpha",
		path: "/repo/alpha",
		sessions: [{ ...session, id: "alpha-1", workspaceId: "alpha", workspaceName: "Alpha", title: "alpha task" }],
	};
	const bravo: WorkspaceSummary = {
		...workspace,
		id: "bravo",
		name: "Bravo",
		path: "/repo/bravo",
		sessions: [{ ...session, id: "bravo-1", workspaceId: "bravo", workspaceName: "Bravo", title: "bravo task" }],
	};

	function newClient() {
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		client.setQueryData(agentReadinessQueryKey, {
			agents: [agentReadiness("claude-code", "Claude Code"), agentReadiness("codex", "Codex")],
		});
		return client;
	}

	function shell(client: QueryClient, children: React.ReactNode) {
		return (
			<QueryClientProvider client={client}>
				<TooltipProvider>
					<SidebarProvider>{children}</SidebarProvider>
				</TooltipProvider>
			</QueryClientProvider>
		);
	}

	afterEach(() => {
		useRemoteUnpinStore.setState({ unpins: {} });
	});

	it("moves a project pinned through the order store to the top, and back", () => {
		const workspaces = [alpha, bravo];
		render(shell(newClient(), <Sidebar workspaces={workspaces} {...handlers} />));
		const labels = () => Array.from(document.querySelectorAll("[data-project-label]"), (node) => node.textContent);
		expect(labels()).toEqual(["Alpha", "Bravo"]);

		act(() => useSidebarOrderStore.getState().setProjectPinned("bravo", true));

		expect(labels()).toEqual(["Bravo", "Alpha"]);
		expect(screen.getByRole("button", { name: "Unpin" }).closest("[data-project-id]")).toHaveAttribute("data-project-id", "bravo");

		act(() => useSidebarOrderStore.getState().setProjectPinned("bravo", false));

		expect(screen.queryByRole("button", { name: "Unpin" })).not.toBeInTheDocument();
	});

	it("opens a collapsed project when the import store reports sessions imported into it", () => {
		const workspaces = [alpha];
		render(shell(newClient(), <Sidebar workspaces={workspaces} {...handlers} />));
		expect(screen.queryByLabelText("Open alpha task")).not.toBeInTheDocument();

		act(() => useSessionImportStore.getState().recordImport("alpha", 1));

		expect(screen.getByLabelText("Open alpha task")).toBeInTheDocument();
		expect(screen.getByLabelText("Toggle Alpha sessions")).toHaveAttribute("aria-expanded", "true");
	});

	it("opens and closes projects in turn, each click seeing the state the last one left", async () => {
		const user = userEvent.setup();
		const workspaces = [alpha, bravo];
		render(shell(newClient(), <Sidebar workspaces={workspaces} {...handlers} />));

		await user.click(screen.getByLabelText("Toggle Alpha sessions"));
		await user.click(screen.getByLabelText("Toggle Bravo sessions"));
		expect(screen.getByLabelText("Open alpha task")).toBeInTheDocument();
		expect(screen.getByLabelText("Open bravo task")).toBeInTheDocument();

		await user.click(screen.getByLabelText("Toggle Alpha sessions"));

		expect(screen.queryByLabelText("Open alpha task")).not.toBeInTheDocument();
		expect(screen.getByLabelText("Open bravo task")).toBeInTheDocument();
		expect(JSON.parse(window.localStorage.getItem("ao.sidebar.expanded-projects") ?? "null")).toEqual(["bravo"]);
	});

	it("counts archived sessions from the latest workspaces and opens that archive in place", async () => {
		const user = userEvent.setup();
		useUiStore.setState({ archiveModal: null });
		const client = newClient();
		const view = render(shell(client, <Sidebar workspaces={[alpha]} {...handlers} />));
		fireEvent.contextMenu(document.querySelector('[data-project-id="alpha"] [data-project-label]')!);
		expect(await screen.findByRole("menuitem", { name: "Open board" })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: /^Archived sessions/ })).not.toBeInTheDocument();
		await user.keyboard("{Escape}");
		await waitFor(() => expect(screen.queryByRole("menuitem", { name: "Open board" })).not.toBeInTheDocument());

		const archived = { ...alpha, sessions: [...alpha.sessions, { ...alpha.sessions[0]!, id: "alpha-2", title: "old task", kanbanColumn: "archive" as const }] };
		view.rerender(shell(client, <Sidebar workspaces={[archived]} {...handlers} />));
		fireEvent.contextMenu(document.querySelector('[data-project-id="alpha"] [data-project-label]')!);
		await user.click(await screen.findByRole("menuitem", { name: "Archived sessions, 1" }));

		expect(useUiStore.getState().archiveModal).toMatchObject({ projectId: "alpha" });
		// The modal opens over the current page; the menu never goes to the board.
		expect(navigateMock).not.toHaveBeenCalled();
	});

	describe("remote pins through the real remote hook", () => {
		const hosts: RemoteHost[] = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3011", status: "offline" }];
		const savedHostIds = ["box-a"];
		const noLocalWorkspaces: WorkspaceSummary[] = [];
		const pinnedAt = "2026-11-01T00:00:00Z";
		// A pinned remote row lives in its host project's own list, at the top.
		const pinnedRow = () => {
			const list = screen.queryByTestId(`session-list-${sessionUiKey("remote-project", "box-a")}`);
			const row = list?.querySelector<HTMLElement>("[data-session-row]");
			if (!row || !within(row).queryByRole("treeitem", { name: "Open remote task" })) return null;
			return within(row).queryByRole("button", { name: "Unpin session" });
		};

		// The shell's wiring: a saved, offline host's cached lists go through
		// useRemoteWorkspaces into the memoized Sidebar.
		function RemoteShell() {
			const remote = useRemoteWorkspaces({ cachedHostIds: savedHostIds });
			return <Sidebar workspaces={noLocalWorkspaces} remoteHosts={hosts} remoteWorkspaces={remote.data} {...handlers} />;
		}

		function renderRemote() {
			const client = newClient();
			client.setQueryData(["remote-workspaces", "box-a", "projects"], [{ id: "remote-project", name: "Remote Project", path: "/remote" }]);
			client.setQueryData(["remote-workspaces", "box-a", "sessions"], [{
				id: "remote-1",
				projectId: "remote-project",
				harness: "codex",
				status: "working",
				prs: [],
				displayName: "remote task",
				isPinned: true,
				pinnedAt,
			}]);
			render(shell(client, <RemoteShell />));
		}

		it("drops a pinned row unpinned here while its host is offline, and restores it when the unpin is cleared", () => {
			renderRemote();
			expect(pinnedRow()).toBeInTheDocument();

			act(() => useRemoteUnpinStore.getState().add("box-a", "remote-1", pinnedAt));

			expect(pinnedRow()).not.toBeInTheDocument();

			act(() => useRemoteUnpinStore.getState().remove([sessionUiKey("remote-1", "box-a")]));

			expect(pinnedRow()).toBeInTheDocument();
		});

		it("drops a pinned remote row while its kill is in flight, before the host's lists change", () => {
			renderRemote();
			expect(pinnedRow()).toBeInTheDocument();
			try {
				act(() => trackOptimisticSessionKill("remote-1", "box-a"));

				expect(pinnedRow()).not.toBeInTheDocument();
			} finally {
				act(() => clearOptimisticSessionKill("remote-1", "box-a"));
			}
			expect(pinnedRow()).toBeInTheDocument();
		});
	});
it("does not recover an unavailable session merely on hover", async () => {
		vi.useFakeTimers();
		try {
			renderSidebar({ workspaces: [{ ...workspace, sessions: [{
				...session, mode: "chat", statusReadiness: "unavailable",
			}] }] });
			trustedApi.current = true;
			fireEvent.mouseEnter(screen.getByRole("treeitem", { name: "Open fix login" }));
			await act(async () => { await vi.advanceTimersByTimeAsync(1_000); });
			expect(postMock).not.toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/resume-agent", expect.anything());
		} finally {
			vi.useRealTimers();
		}
	});
});

describe("Sidebar pins in their home group", () => {
	const noop = () => vi.fn().mockResolvedValue(undefined);
	const worker = (id: string, title: string, minute: number, pinnedMinute?: number, projectId = workspace.id): WorkspaceSession => ({
		...session,
		id,
		title,
		workspaceId: projectId,
		updatedAt: `2026-06-30T00:${String(minute).padStart(2, "0")}:00Z`,
		lastUserMessageAt: `2026-06-30T00:${String(minute).padStart(2, "0")}:00Z`,
		...(pinnedMinute === undefined ? {} : { isPinned: true, pinnedAt: `2026-06-30T01:${String(pinnedMinute).padStart(2, "0")}:00Z` }),
	});
	const project = (id: string, name: string, sessions: WorkspaceSession[]): WorkspaceSummary => ({
		...workspace,
		id,
		name,
		path: `/repo/${id}`,
		sessions: sessions.map((item) => ({ ...item, workspaceId: id, workspaceName: name })),
	});
	const scratchpad = (sessions: WorkspaceSession[]): WorkspaceSummary => ({
		id: STANDALONE_WORKSPACE_ID,
		name: "Sessions",
		kind: STANDALONE_PROJECT_KIND,
		path: "",
		sessions: sessions.map((item) => ({ ...item, workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Sessions" })),
	});
	const titlesIn = (testId: string) =>
		Array.from(
			screen.getByTestId(testId).querySelectorAll<HTMLElement>("[data-session-row] button[aria-label^='Open ']"),
			(node) => node.getAttribute("aria-label")?.replace(/^Open /, ""),
		);

	function mount(workspaces: WorkspaceSummary[], expandedProjectIds: string[], remote?: { hosts: RemoteHost[]; workspaces: WorkspaceSummary[] }) {
		window.localStorage.setItem("ao.sidebar.expanded-projects", JSON.stringify(expandedProjectIds));
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const tree = (current: WorkspaceSummary[]) => (
			<QueryClientProvider client={client}>
				<TooltipProvider>
					<SidebarProvider>
						<Sidebar
							workspaces={current}
							remoteHosts={remote?.hosts}
							remoteWorkspaces={remote?.workspaces}
							onCloneProject={noop()}
							onCreateProject={noop()}
							onInitializeProject={noop()}
							onRemoveProject={noop()}
							onCreateRemoteProject={noop()}
							onInitializeRemoteProject={noop()}
						/>
					</SidebarProvider>
				</TooltipProvider>
			</QueryClientProvider>
		);
		const view = render(tree(workspaces));
		return { rerender: (next: WorkspaceSummary[]) => view.rerender(tree(next)), unmount: view.unmount };
	}

	async function settle() {
		await act(async () => {
			await new Promise((resolve) => setTimeout(resolve, 50));
		});
	}

	it("lists each pin once, at the top of its own project or Sessions, newest pin first, with no Pinned section", () => {
		mount([
			scratchpad([worker("adhoc-1", "loose note", 9), worker("adhoc-2", "pinned note", 1, 5)]),
			project("alpha", "Alpha", [
				worker("a-1", "alpha recent", 8),
				worker("a-2", "alpha old pin", 2, 1),
				worker("a-3", "alpha new pin", 3, 4),
				worker("a-4", "alpha older", 4),
			]),
			project("bravo", "Bravo", [worker("b-1", "bravo recent", 7), worker("b-2", "bravo pin", 1, 2)]),
		], ["alpha", "bravo"]);

		expect(screen.queryByTestId("pinned-session-list")).not.toBeInTheDocument();
		expect(screen.queryByText("Pinned", { exact: true })).not.toBeInTheDocument();
		expect(titlesIn(`session-list-${STANDALONE_WORKSPACE_ID}`)).toEqual(["pinned note", "loose note"]);
		expect(titlesIn("session-list-alpha")).toEqual(["alpha new pin", "alpha old pin", "alpha recent", "alpha older"]);
		expect(titlesIn("session-list-bravo")).toEqual(["bravo pin", "bravo recent"]);
		for (const title of ["pinned note", "alpha new pin", "alpha old pin", "bravo pin"]) {
			expect(screen.getAllByRole("treeitem", { name: `Open ${title}` })).toHaveLength(1);
		}
	});

	it("places new workers above old alerts without moving the current selection or promoting stream updates", () => {
		const pin = worker("pin", "pin", 1, 1);
		const question = { ...worker("ask", "question", 2), status: "needs_input" as const };
		const alert = { ...worker("alert", "alert", 3), status: "ci_failed" as const };
		const running = worker("busy", "busy", 4);
		const alpha = (...rows: WorkspaceSession[]) => project("alpha", "Alpha", [pin, question, alert, ...rows]);
		const view = mount([alpha(running)], ["alpha"]);
		const open = screen.getByLabelText("Open busy");
		open.focus();
		const spawned = { ...worker("auto", "spawned", 6), createdAt: "2026-06-30T00:05:00Z" };
		const empty = { ...session, id: "blank", title: "empty", createdAt: "2026-06-30T00:07:00Z" };
		view.rerender([alpha(running, spawned)]);
		expect(titlesIn("session-list-alpha")).toEqual(["pin", "spawned", "alert", "question", "busy"]);
		view.rerender([alpha(empty, spawned, { ...running, updatedAt: "2026-06-30T00:09:00Z" })]);
		expect(titlesIn("session-list-alpha")).toEqual(["pin", "empty", "spawned", "alert", "question", "busy"]);
		expect(useSidebarOrderStore.getState().sessionOrders.alpha).toEqual(["pin", "blank", "auto", "alert", "ask", "busy"]);
		expect(open).toHaveFocus();
		expect(navigateMock).not.toHaveBeenCalled();

		view.rerender([alpha(empty, spawned, worker("busy", "busy", 10))]);
		expect(titlesIn("session-list-alpha")).toEqual(["pin", "alert", "question", "busy", "empty", "spawned"]);
	});

	it("keeps normal attention and recency when Cloud history loads after local sessions", () => {
		const cloud = { orgId: "org-1" };
		const local = worker("local", "local", 5);
		const note = { ...worker("note", "old note", 1), cloud, createdAt: "2020-01-01T00:01:00Z" };
		const question = { ...worker("ask", "question", 2), cloud, createdAt: "2020-01-01T00:02:00Z", status: "needs_input" as const };
		const busy = { ...worker("busy", "busy", 3), cloud, createdAt: "2020-01-01T00:03:00Z" };
		const alpha = (...rows: WorkspaceSession[]): WorkspaceSummary => ({ ...project("alpha", "Alpha", rows), kind: "cloud", cloudOrgId: cloud.orgId });
		const view = mount([scratchpad([local]), alpha()], ["alpha"]);
		view.rerender([scratchpad([local, note]), alpha(question, busy)]);
		expect(titlesIn("session-list-alpha")).toEqual(["question", "busy"]);
		expect(titlesIn(`session-list-${STANDALONE_WORKSPACE_ID}`)).toEqual(["local", "old note · Cloud"]);

		const next = { ...worker("new", "new", 6), cloud, createdAt: new Date().toISOString() };
		view.rerender([scratchpad([local, note]), alpha(question, busy, next)]);
		expect(titlesIn("session-list-alpha")).toEqual(["new", "question", "busy"]);
	});

	it("floats a new question again after successive arrivals into an empty project", () => {
		const view = mount([project("alpha", "Alpha", [])], ["alpha"]);
		const first = worker("first", "first", 1);
		const next = worker("next", "next", 2);
		view.rerender([project("alpha", "Alpha", [first, next])]);
		expect(titlesIn("session-list-alpha")).toEqual(["next", "first"]);
		view.rerender([project("alpha", "Alpha", [{ ...first, status: "needs_input" }, next])]);
		expect(titlesIn("session-list-alpha")).toEqual(["first", "next"]);
	});

	it("inserts an unselected worker ahead of a manual order without pins", () => {
		const before = [worker("first", "first", 3), worker("second", "second", 2)];
		const view = mount([project("alpha", "Alpha", before)], ["alpha"]);
		act(() => dragEnds.get("sidebar-sessions-alpha")?.({ active: { id: "second" }, over: { id: "first" } }));
		view.rerender([project("alpha", "Alpha", [...before, worker("new", "new", 4)])]);
		expect(titlesIn("session-list-alpha")).toEqual(["new", "second", "first"]);
	});

	it("ignores a drop across the pin boundary and still commits one within the unpinned rows", () => {
		mount([project("alpha", "Alpha", [
			worker("a-1", "alpha recent", 8),
			worker("a-2", "alpha pin", 2, 1),
			worker("a-3", "alpha older", 4),
		])], ["alpha"]);
		const drop = (active: string, over: string) => act(() => dragEnds.get("sidebar-sessions-alpha")?.({ active: { id: active }, over: { id: over } }));

		drop("a-3", "a-2");
		expect(titlesIn("session-list-alpha")).toEqual(["alpha pin", "alpha recent", "alpha older"]);
		drop("a-2", "a-3");
		expect(titlesIn("session-list-alpha")).toEqual(["alpha pin", "alpha recent", "alpha older"]);
		drop("a-3", "a-1");
		expect(titlesIn("session-list-alpha")).toEqual(["alpha pin", "alpha older", "alpha recent"]);
	});

	it("puts a session pinned after a drag on top of the older pins", () => {
		const before = [worker("a-1", "alpha recent", 8), worker("a-2", "alpha pin", 2, 1), worker("a-3", "alpha older", 4)];
		const view = mount([project("alpha", "Alpha", before)], ["alpha"]);
		act(() => dragEnds.get("sidebar-sessions-alpha")?.({ active: { id: "a-3" }, over: { id: "a-1" } }));
		expect(titlesIn("session-list-alpha")).toEqual(["alpha pin", "alpha older", "alpha recent"]);

		// Pinning the last row makes it the newest pin, so it leads, whatever
		// slot the drag gave it while it was unpinned.
		view.rerender([project("alpha", "Alpha", [before[0], before[1], worker("a-3", "alpha older", 4, 9)])]);
		expect(titlesIn("session-list-alpha")).toEqual(["alpha older", "alpha pin", "alpha recent"]);
	});

	it("sorts a session unpinned and pinned again after a drag by its new pin time", () => {
		const plain = worker("r-1", "plain", 9);
		const view = mount([project("alpha", "Alpha", [worker("p-a", "pin a", 1, 1), worker("p-b", "pin b", 2, 2), plain])], ["alpha"]);
		// Drag "pin a" above "pin b": the saved pinned order is [a, b].
		act(() => dragEnds.get("sidebar-sessions-alpha")?.({ active: { id: "p-a" }, over: { id: "p-b" } }));
		expect(titlesIn("session-list-alpha")).toEqual(["pin a", "pin b", "plain"]);

		view.rerender([project("alpha", "Alpha", [worker("p-a", "pin a", 1, 1), worker("p-b", "pin b", 2), plain])]);
		expect(titlesIn("session-list-alpha")).toEqual(["pin a", "pin b", "plain"]);
		view.rerender([project("alpha", "Alpha", [worker("p-a", "pin a", 1, 1), worker("p-b", "pin b", 2, 9), plain])]);
		expect(titlesIn("session-list-alpha")).toEqual(["pin b", "pin a", "plain"]);
	});

	it("opens a collapsed remote project to reveal a session opened on that host", async () => {
		const hosts: RemoteHost[] = [{ hostId: "box-a", label: "Host A", url: "http://box-a:3011", status: "connected" }];
		const remoteProject = (): WorkspaceSummary => {
			const base = project("rproj", "Remote Project", [worker("r-1", "remote plain", 9), worker("r-2", "remote pin", 1, 1)]);
			return { ...base, hostId: "box-a", sessions: base.sessions.map((item) => ({ ...item, hostId: "box-a" })) };
		};
		const view = mount([], [], { hosts, workspaces: [remoteProject()] });
		fireEvent.click(screen.getByLabelText("Toggle Remote Project · Host A sessions"));
		expect(screen.getByLabelText("Toggle Remote Project · Host A sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("treeitem", { name: /^Open remote pin/ })).not.toBeInTheDocument();

		mockParams.hostId = "box-a";
		mockParams.projectId = "rproj";
		mockParams.sessionId = "r-2";
		view.rerender([]);
		await settle();
		expect(screen.getByLabelText("Toggle Remote Project · Host A sessions")).toHaveAttribute("aria-expanded", "true");
		expect(titlesIn(`session-list-${sessionUiKey("rproj", "box-a")}`).map((title) => title?.split(" · ")[0])).toEqual(["remote pin", "remote plain"]);
	});

	it("keeps every pin listed past the session cutoff and counts only the rest behind Show more", () => {
		const pins = Array.from({ length: 8 }, (_, index) => worker(`p-${index}`, `pin ${index}`, index, index));
		const rest = Array.from({ length: 3 }, (_, index) => worker(`r-${index}`, `rest ${index}`, 30 + index));
		const loosePins = Array.from({ length: 6 }, (_, index) => worker(`sp-${index}`, `loose pin ${index}`, index, index));
		const groups = (added: WorkspaceSession[], loose: WorkspaceSession[]) => [
			scratchpad([...loosePins, worker("sr-0", "loose rest", 40), ...loose]),
			project("alpha", "Alpha", [...rest, ...pins, ...added]),
		];
		const view = mount(groups([], []), ["alpha"]);

		expect(titlesIn("session-list-alpha")).toEqual(["pin 7", "pin 6", "pin 5", "pin 4", "pin 3", "pin 2", "pin 1", "pin 0"]);
		expect(screen.getByRole("button", { name: "Show 3 more agents" })).toBeInTheDocument();
		expect(titlesIn(`session-list-${STANDALONE_WORKSPACE_ID}`)).toEqual(["loose pin 5", "loose pin 4", "loose pin 3", "loose pin 2", "loose pin 1", "loose pin 0"]);
		expect(screen.getByRole("button", { name: "Show 1 more agents" })).toBeInTheDocument();

		view.rerender(groups([worker("new", "new", 50)], [worker("note", "note", 51)]));
		expect(titlesIn("session-list-alpha").slice(7)).toEqual(["pin 0", "new"]);
		expect(titlesIn(`session-list-${STANDALONE_WORKSPACE_ID}`).slice(5)).toEqual(["loose pin 0", "note"]);
		expect(screen.getByRole("button", { name: "Show 3 more agents" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 1 more agents" })).toBeInTheDocument();
	});

	it("keeps a project that holds a pin listed past the project cutoff", () => {
		const projects = Array.from({ length: 12 }, (_, index) => project(`proj-${index}`, `Project ${index}`, [worker(`s-${index}`, `task ${index}`, index)]));
		projects[10] = project("proj-10", "Project 10", [worker("s-10", "task 10", 10, 1)]);
		mount(projects, projects.map(({ id }) => id));

		expect(screen.getByRole("treeitem", { name: "Open task 10" })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: "Open task 11" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Show 1 more projects" })).toBeInTheDocument();
	});

	it("shows nothing under a collapsed project, pins included, and expands it to reveal an opened pin", async () => {
		const projects = [project("proj-1", "Project One", [worker("proj-1-1", "plain task", 9), worker("proj-1-2", "pinned task", 1, 1)])];
		const view = mount(projects, []);
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByTestId("session-list-proj-1")).not.toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: "Open pinned task" })).not.toBeInTheDocument();

		// Reaching the pin another way (keyboard, Cmd+K) reveals it like any session.
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-2";
		view.rerender(projects);
		await settle();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "true");
		expect(titlesIn("session-list-proj-1")).toEqual(["pinned task", "plain task"]);
	});

	it("still expands a collapsed project to reveal an unpinned session it opens", async () => {
		const projects = [project("proj-1", "Project One", [worker("proj-1-1", "plain task", 9), worker("proj-1-2", "pinned task", 1, 1)])];
		const view = mount(projects, []);
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "proj-1-1";
		view.rerender(projects);
		await settle();
		expect(screen.getByLabelText("Toggle Project One sessions")).toHaveAttribute("aria-expanded", "true");
		expect(titlesIn("session-list-proj-1")).toEqual(["pinned task", "plain task"]);
	});

	it("moves a session out of the pinned top when it is unpinned, and back when pinned again", () => {
		const pinned = [worker("proj-1-1", "recent task", 9), worker("proj-1-2", "old task", 1, 1)];
		const view = mount([project("proj-1", "Project One", pinned)], ["proj-1"]);
		expect(titlesIn("session-list-proj-1")).toEqual(["old task", "recent task"]);

		view.rerender([project("proj-1", "Project One", [pinned[0], { ...pinned[1], isPinned: false, pinnedAt: undefined }])]);
		expect(titlesIn("session-list-proj-1")).toEqual(["recent task", "old task"]);

		view.rerender([project("proj-1", "Project One", pinned)]);
		expect(titlesIn("session-list-proj-1")).toEqual(["old task", "recent task"]);
	});

	it("marks a pinned row with a resting pin in place of its time, in the hover bar's unpin slot", () => {
		mount([project("proj-1", "Project One", [worker("proj-1-1", "plain task", 9), worker("proj-1-2", "pinned task", 1, 1)])], ["proj-1"]);
		const rowOf = (title: string) => screen.getByRole("treeitem", { name: `Open ${title}` }).closest<HTMLElement>("[data-session-row]")!;
		const pinnedRow = rowOf("pinned task");
		const plainRow = rowOf("plain task");

		expect(pinnedRow.querySelector("[data-session-pin-mark]")).toBeInTheDocument();
		expect(pinnedRow.querySelector("[data-session-message-age]")).not.toBeInTheDocument();
		expect(plainRow.querySelector("[data-session-pin-mark]")).not.toBeInTheDocument();
		expect(plainRow.querySelector("[data-session-message-age]")).toBeInTheDocument();

		// The pin keeps the last slot on a pinned row, so hover does not move it.
		const actionLabels = (row: HTMLElement) =>
			Array.from(row.querySelectorAll("[data-session-action-buttons] button"), (button) => button.getAttribute("aria-label"));
		expect(actionLabels(pinnedRow)).toEqual(["Archive session", "Unpin session"]);
		expect(actionLabels(plainRow)).toEqual(["Pin session", "Archive session"]);
	});

	it("shows nothing in a closed Sessions section, pins included", () => {
		window.localStorage.setItem("ao.sidebar.sections", JSON.stringify({ scratchpad: false }));
		mount([scratchpad([worker("adhoc-1", "loose note", 9), worker("adhoc-2", "pinned note", 1, 1)])], []);
		expect(screen.queryByTestId(`session-list-${STANDALONE_WORKSPACE_ID}`)).not.toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: "Open pinned note" })).not.toBeInTheDocument();
	});
});

describe("Sidebar folders in quiet rows", () => {
	const at = (id: string, minute: number, extra: Partial<WorkspaceSession> = {}): WorkspaceSession => ({
		...session,
		id,
		title: id,
		lastUserMessageAt: `2026-06-30T00:${String(minute).padStart(2, "0")}:00Z`,
		...extra,
	});
	const project = (sessions: WorkspaceSession[]): WorkspaceSummary => ({ ...workspace, sessions });
	const standalone = (sessions: WorkspaceSession[]): WorkspaceSummary => ({
		id: STANDALONE_WORKSPACE_ID,
		name: "Sessions",
		kind: STANDALONE_PROJECT_KIND,
		path: "",
		sessions: sessions.map((item) => ({ ...item, workspaceId: STANDALONE_WORKSPACE_ID, workspaceName: "Sessions" })),
	});
	type Folders = Record<string, { id: string; name: string; sessionKeys: string[] }[]>;
	const seedFolders = (folders: Folders, hostId?: string) => (client: QueryClient) => client.setQueryData(sessionFoldersQueryKey(hostId), folders);
	const order = (workspaces: WorkspaceSummary[], includeCollapsed = false) =>
		buildSidebarSessionOrder({ workspaces, includeCollapsed, sessionOrders: useSidebarOrderStore.getState().sessionOrders }).map((entry) => entry.sessionId);
	/** The list's rows from top to bottom: folders by name, sessions by title. */
	const rowsIn = (testId: string) =>
		Array.from(screen.getByTestId(testId).querySelectorAll<HTMLElement>("[data-sidebar-nav-row]"), (row) => (row.getAttribute("aria-label") ?? row.textContent ?? "").replace(/^Open /, ""));
	const folderRow = (name: string | RegExp) => screen.getByRole("treeitem", { name });

	it("shows a folder made with the CLI under its project, with its sessions inside", async () => {
		trustedApi.current = true;
		getMock.mockImplementation(async (path: string) =>
			path === "/api/v1/session-folders"
				? { data: { folders: [{ id: "bugs", projectId: "proj-1", name: "Bugs", sessionIds: ["fix"] }] }, error: undefined }
				: { data: { agents: [] }, error: undefined });
		renderSidebar({ workspaces: [project([at("form", 9), at("fix", 5), at("pin", 1, { isPinned: true, pinnedAt: "2026-06-30T01:00:00Z" })])] });

		await waitFor(() => expect(rowsIn("session-list-proj-1")).toEqual(["pin", "Bugs", "fix", "form"]));
		expect(folderRow("Bugs")).toHaveAttribute("aria-expanded", "true");
		expect(folderRow("Bugs")).toHaveAttribute("aria-level", "3");
		expect(folderRow("Open fix")).toHaveAttribute("aria-level", "4");
		expect(folderRow("Open form")).toHaveAttribute("aria-level", "3");
	});

	it("files sessions in a project's folders without losing any from the keyboard order or on delete", async () => {
		const user = userEvent.setup();
		const workspaces = [project([at("fix", 5, { status: "needs_input" }), at("form", 4), at("pin", 3, { isPinned: true })])];
		postMock.mockResolvedValue({});
		renderSidebar({ workspaces, seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: ["archived-long-ago", "fix"] }] }) });
		expect(order(workspaces)).toEqual(["pin", "fix", "form"]);

		await user.click(folderRow("Bugs"));
		expect(screen.queryByRole("treeitem", { name: "Open fix" })).toBeNull();
		expect(folderRow("Bugs, 1, Needs input")).toHaveAttribute("aria-expanded", "false");
		expect(order(workspaces)).toEqual(["pin", "form"]);
		expect(order(workspaces, true)).toEqual(["pin", "fix", "form"]);

		act(() => dragEnds.get("sidebar-folders:proj-1")?.({ active: { id: "form" }, over: { id: "bugs" } }));
		await waitFor(() => expect(order(workspaces)).toEqual(["pin"]));
		expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/assign", { params: { path: { id: "proj-1" } }, body: { folderId: "bugs", sessionIds: ["form"] } });
		act(() => dragEnds.get("sidebar-folders:proj-1")?.({ active: { id: "form" }, over: null }));
		expect(order(workspaces, true)).toEqual(["pin", "fix", "form"]);
		expect(postMock).toHaveBeenCalledOnce();

		await user.click(screen.getByRole("button", { name: "Actions for Bugs" }));
		await user.click(await screen.findByRole("menuitem", { name: "Delete folder" }));
		await waitFor(() => expect(order(workspaces)).toEqual(["pin", "fix", "form"]));
		expect(deleteMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/{folderId}", { params: { path: { id: "proj-1", folderId: "bugs" } } });
		expect(postMock).toHaveBeenCalledOnce();
	});

	it("takes a session out of its folder when it is dropped on the project", async () => {
		const workspaces = [project([at("fix", 5), at("form", 4)])];
		postMock.mockResolvedValue({});
		renderSidebar({ workspaces, seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: ["form"] }] }) });
		expect(rowsIn("session-list-proj-1")).toEqual(["Bugs", "form", "fix"]);

		act(() => dragEnds.get("sidebar-folders:proj-1")?.({ active: { id: "form" }, over: { id: PROJECT_ROOT_DROP_ID } }));
		await waitFor(() => expect(rowsIn("session-list-proj-1")).toEqual(["Bugs", "fix", "form"]));
		expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/assign", { params: { path: { id: "proj-1" } }, body: { sessionIds: ["form"] } });
	});

	it("files standalone sessions in this computer's standalone folders", async () => {
		const user = userEvent.setup();
		const workspaces = [standalone([at("solo-a", 9), at("solo-b", 8)])];
		postMock.mockResolvedValue({});
		renderSidebar({ workspaces, seed: seedFolders({ [STANDALONE_WORKSPACE_ID]: [{ id: "notes", name: "Notes", sessionKeys: ["solo-a"] }] }) });
		expect(rowsIn(`session-list-${STANDALONE_WORKSPACE_ID}`)).toEqual(["Notes", "solo-a", "solo-b"]);
		expect(order(workspaces)).toEqual(["solo-a", "solo-b"]);

		await user.click(folderRow("Notes"));
		expect(screen.queryByRole("treeitem", { name: "Open solo-a" })).toBeNull();
		expect(order(workspaces)).toEqual(["solo-b"]);
		expect(order(workspaces, true)).toEqual(["solo-a", "solo-b"]);

		const params = { path: { id: STANDALONE_WORKSPACE_ID } };
		act(() => dragEnds.get(`sidebar-folders:${STANDALONE_WORKSPACE_ID}`)?.({ active: { id: "solo-b" }, over: { id: "notes" } }));
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/assign", { params, body: { folderId: "notes", sessionIds: ["solo-b"] } }));
		act(() => dragEnds.get(`sidebar-folders:${STANDALONE_WORKSPACE_ID}`)?.({ active: { id: "solo-a" }, over: { id: FOLDER_HOME_DROP_ID } }));
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/assign", { params, body: { sessionIds: ["solo-a"] } }));
	});

	it("makes a project's first folder from its menu", async () => {
		const user = userEvent.setup();
		postMock.mockResolvedValue({ data: { folder: { id: "bugs", projectId: "proj-1", name: "Bugs", sessionIds: [] } } });
		renderSidebar({ workspaces: [project([at("fix", 5)])], seed: seedFolders({}) });

		await user.click(screen.getByLabelText("Project actions for Project One"));
		await openOrganize();
		await user.click(await screen.findByRole("menuitem", { name: "New folder" }));
		const name = await screen.findByRole("textbox");
		await waitFor(() => expect(name).toHaveFocus());
		await user.keyboard("Bugs{Enter}");
		expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders", { params: { path: { id: "proj-1" } }, body: { name: "Bugs", sessionIds: [] } });
		await waitFor(() => expect(rowsIn("session-list-proj-1")).toEqual(["Bugs", "fix"]));
	});

	it.each(["right-click", "actions"])("makes a standalone folder from the header's %s menu without folding the list", async (menu) => {
		const user = userEvent.setup();
		postMock.mockResolvedValue({ data: { folder: { id: "bills", projectId: STANDALONE_WORKSPACE_ID, name: "Bills", sessionIds: [] } } });
		renderSidebar({ workspaces: [project([]), standalone([at("solo", 5)])], seed: seedFolders({}) });
		const header = folderRow("Sessions");

		if (menu === "actions") await user.click(screen.getByRole("button", { name: /^Project actions for Sessions/ }));
		else fireEvent.contextMenu(header);
		await user.click(await screen.findByRole("menuitem", { name: "New folder" }));
		await waitFor(() => expect(screen.getByRole("textbox", { name: "Folder name" })).toHaveFocus());
		expect(header).toHaveAttribute("aria-expanded", "true");
		await user.keyboard("Bills{Enter}");
		await waitFor(() => expect(rowsIn(`session-list-${STANDALONE_WORKSPACE_ID}`)).toEqual(["Bills", "solo"]));
	});

	it("moves a session to a folder from its right-click menu", async () => {
		const user = userEvent.setup();
		postMock.mockResolvedValue({});
		renderSidebar({ workspaces: [project([at("fix", 5)])], seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: [] }] }) });

		fireEvent.contextMenu(folderRow("Open fix"));
		const move = await screen.findByRole("menuitem", { name: "Move to folder" });
		act(() => move.focus());
		await user.keyboard("{ArrowRight}");
		await waitFor(() => expect(screen.getByRole("menuitem", { name: "Bugs" })).toHaveFocus());
		await user.keyboard("{Enter}");
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/projects/{id}/session-folders/assign", { params: { path: { id: "proj-1" } }, body: { folderId: "bugs", sessionIds: ["fix"] } }));
	});

	it("offers no folder to a Cloud agent in the standalone list", async () => {
		const workspaces = [standalone([at("solo", 5), at("cloudy", 4, { cloud: { orgId: "org-1" } })])];
		renderSidebar({ workspaces, seed: seedFolders({ [STANDALONE_WORKSPACE_ID]: [{ id: "notes", name: "Notes", sessionKeys: [] }] }) });

		fireEvent.contextMenu(folderRow(/^Open cloudy/));
		await screen.findByRole("menuitem", { name: /^Archive/ });
		expect(screen.queryByRole("menuitem", { name: "Move to folder" })).toBeNull();
	});

	it("offers no folder to a worker that another project's orchestrator started", async () => {
		// The daemon files these only in the orchestrator's own project, and refuses them here.
		const lead: WorkspaceSummary = { ...workspace, id: "lead", name: "Lead", sessions: [at("lead-orch", 1, { workspaceId: "lead", kind: "orchestrator" })] };
		const own = at("own-orch", 1, { kind: "orchestrator" });
		const workspaces = [
			lead,
			project([own, at("mine", 6, { parentSessionId: "own-orch" }), at("lent", 5, { parentSessionId: "lead-orch" }), at("far", 4, { parentSessionId: "lead-orch", parentHostId: "box" })]),
			standalone([at("solo-lent", 5, { parentSessionId: "lead-orch" }), at("solo", 4)]),
		];
		renderSidebar({
			workspaces,
			seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: [] }], [STANDALONE_WORKSPACE_ID]: [{ id: "notes", name: "Notes", sessionKeys: [] }] }),
		});
		expect(Object.fromEntries(draggableRows)).toEqual({ mine: true, lent: false, far: true, "solo-lent": false, solo: true });

		for (const [name, offered] of [["mine", true], ["lent", false], ["solo-lent", false]] as const) {
			fireEvent.contextMenu(folderRow(`Open ${name}`));
			await screen.findByRole("menuitem", { name: /^Archive/ });
			expect(screen.queryAllByRole("menuitem", { name: "Move to folder" })).toHaveLength(offered ? 1 : 0);
			fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
			await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
		}
	});

	it("steps from the open session to its neighbours after its folder is closed", async () => {
		const user = userEvent.setup();
		const workspaces = [project([at("first", 9), at("fix", 5), at("form", 4), at("last", 3)])];
		mockParams.projectId = "proj-1";
		mockParams.sessionId = "form";
		renderSidebar({ workspaces, seed: seedFolders({ "proj-1": [{ id: "a", name: "Alpha", sessionKeys: ["first"] }, { id: "b", name: "Bugs", sessionKeys: ["fix", "form"] }] }) });
		await user.click(folderRow("Bugs"));
		expect(screen.queryByRole("treeitem", { name: "Open form" })).toBeNull();

		const step = (direction: -1 | 1) =>
			stepSessionNav(order(workspaces).map((sessionId) => ({ sessionId })), { sessionId: "form" }, direction)?.sessionId;
		expect(order(workspaces)).toEqual(["first", "form", "last"]);
		expect([step(-1), step(1)]).toEqual(["first", "last"]);

		act(() => {
			mockParams.sessionId = "last";
			notifyRouteChange();
		});
		await waitFor(() => expect(order(workspaces)).toEqual(["first", "last"]));
	});

	it("opens a closed folder when one of its sessions is opened elsewhere", async () => {
		useSidebarViewStore.setState({ collapsedFolders: new Set(["bugs"]) });
		renderSidebar({ workspaces: [project([at("fix", 5), at("form", 4)])], seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: ["fix"] }] }) });
		expect(rowsIn("session-list-proj-1")).toHaveLength(2);

		act(() => {
			mockParams.projectId = "proj-1";
			mockParams.sessionId = "fix";
			notifyRouteChange();
		});
		await waitFor(() => expect(rowsIn("session-list-proj-1")).toEqual(["Bugs", "fix", "form"]));
	});

	it("shows a failed start on its closed folder, with the words for it", () => {
		useSidebarViewStore.setState({ collapsedFolders: new Set(["bugs"]) });
		renderSidebar({
			workspaces: [project([at("fix", 5, { provisionState: "failed" }), at("form", 4)])],
			seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: ["fix"] }] }),
		});
		const folder = folderRow("Bugs, 1, Failed to start");
		expect(folder.querySelector("[data-session-status]")).toHaveAttribute("data-session-marker", "attention");
		expect(screen.queryByRole("treeitem", { name: /^Open fix/ })).not.toBeInTheDocument();
	});

	it("counts only sessions outside folders behind Show more, whatever the folders hold", async () => {
		const user = userEvent.setup();
		const filed = Array.from({ length: 8 }, (_, index) => at(`pin-${index}`, index, { isPinned: true, pinnedAt: `2026-06-30T01:0${index}:00Z` }));
		const rest = Array.from({ length: 9 }, (_, index) => at(`rest-${index}`, 30 - index));
		renderSidebar({
			workspaces: [project([...filed, ...rest])],
			seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: filed.map(({ id }) => id) }] }),
		});
		const listed = rowsIn("session-list-proj-1").filter((name) => name.startsWith("rest-"));
		expect(listed).toEqual(["rest-0", "rest-1", "rest-2", "rest-3", "rest-4", "rest-5"]);
		expect(rowsIn("session-list-proj-1").filter((name) => name.startsWith("pin-"))).toHaveLength(8);

		await user.click(screen.getByRole("button", { name: "Show 3 more agents" }));
		expect(rowsIn("session-list-proj-1").filter((name) => name.startsWith("rest-"))).toHaveLength(9);
	});

	it("walks folders with the arrow keys", async () => {
		const user = userEvent.setup();
		renderSidebar({ workspaces: [project([at("fix", 5), at("form", 4)])], seed: seedFolders({ "proj-1": [{ id: "bugs", name: "Bugs", sessionKeys: ["fix"] }] }) });
		const project1 = document.querySelector<HTMLElement>('[data-sidebar-nav-row="project"]')!;
		act(() => project1.focus());
		await user.keyboard("{ArrowRight}");
		expect(folderRow("Bugs")).toHaveFocus();
		await user.keyboard("{ArrowRight}");
		expect(folderRow("Open fix")).toHaveFocus();
		await user.keyboard("{ArrowLeft}");
		expect(folderRow("Bugs")).toHaveFocus();
		await user.keyboard("{ArrowLeft}");
		expect(folderRow(/^Bugs/)).toHaveAttribute("aria-expanded", "false");
		await user.keyboard("{ArrowLeft}");
		expect(project1).toHaveFocus();
	});

	it("files sessions of another computer's project on that computer", () => {
		const remote = { ...workspace, id: "web", name: "web", hostId: "box", sessions: [at("fix", 5, { workspaceId: "web", hostId: "box" }), at("form", 4, { workspaceId: "web", hostId: "box" })] };
		const key = sessionUiKey("web", "box");
		renderSidebar({
			workspaces: [project([])],
			remoteHosts: [{ hostId: "box", label: "Build box", url: "http://box:3001", status: "connected" }],
			remoteWorkspaces: [remote],
			expandedProjectIds: [key],
			seed: seedFolders({ [key]: [{ id: "bugs", name: "Bugs", sessionKeys: [sessionUiKey("form", "box")] }] }, "box"),
		});
		expect(rowsIn(`session-list-${key}`).map((name) => name.split(" · ")[0])).toEqual(["Bugs", "form", "fix"]);
	});
});
