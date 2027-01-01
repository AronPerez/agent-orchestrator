import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent } from "@testing-library/react";
import { apiErrorException } from "../lib/api-error-exception";
import { AUTOMATION_TEMPLATES } from "../lib/automation-templates";
import { AutomationChangedError } from "../lib/automation-host-error";
import { CloudCpError } from "../lib/cloud-cp";
import { useUiStore } from "../stores/ui-store";
import { AutomationsView } from "./AutomationsView";
import { TooltipProvider } from "./ui/tooltip";

vi.mock("./NotificationCenter", () => ({ NotificationCenter: () => <button type="button" aria-label="Notifications" /> }));

const mocks = vi.hoisted(() => ({
	automations: [] as Array<Record<string, unknown>>,
	preview: {} as { preview?: Record<string, unknown>; unsupported?: boolean },
	remoteAutomations: [] as Array<{ hostId: string; data?: Array<Record<string, unknown>>; error: Error | null; isLoading: boolean }>,
	remoteWorkspaces: [] as Array<Record<string, unknown>>,
	create: vi.fn(),
	update: vi.fn(),
	runLocal: vi.fn(),
	removeLocal: vi.fn(),
	// Other hosts' automations (unset: only this computer's `automations`), the shell's saved hosts and their projects.
	hosts: undefined as undefined | Array<Record<string, unknown>>,
	shell: null as null | Record<string, unknown>,
	// The host each write hook was built for, in render order (undefined: this computer).
	hookHosts: { create: [] as unknown[], update: [] as unknown[], remove: [] as unknown[], run: [] as unknown[], runs: [] as unknown[] },
	// The host each form lookup (agents, project defaults, model lists) was made for.
	readinessHosts: [] as unknown[],
	defaultsHosts: [] as unknown[],
	modelHosts: [] as unknown[],
	runUnsupported: [] as string[],
	// The host each edit/toggle was actually sent to, and whether a create is in flight.
	mutatedOn: [] as unknown[],
	createPending: false,
	runsError: null as Error | null,
	runs: [] as unknown[],
	capture: vi.fn(),
	defaultWorker: "codex",
	defaultsLoaded: true,
	fallbackAmp: false,
	workerTuning: {} as { model?: string; mode?: string; effort?: string },
	baseTuning: {} as { model?: string; mode?: string; effort?: string },
	workspaces: [] as Array<Record<string, unknown>>,
	catalogWarning: "",
	cachedWarning: "",
	lookupProjects: [] as string[],
	navigate: vi.fn(),
	// AO Cloud automations (the cloud hooks below).
	cloudAvailable: false,
	cloudChatHarnesses: ["claude-code", "codex", "cursor"] as string[],
	cloudCalls: false,
	// Why AO Cloud gave no model list (unset: it lists the catalog below).
	cloudCatalogGap: undefined as "failed" | "unavailable" | undefined,
	cloudAutomations: [] as Array<Record<string, unknown>>,
	cloudRuns: [] as Array<Record<string, unknown>>,
	cloudAccountId: "account-1",
	cloudOrgId: "org-1",
	cloudUserId: "u1",
	createCloud: vi.fn(),
	createCloudError: null as Error | null,
	createCloudVariables: undefined as Record<string, unknown> | undefined,
	updateCloud: vi.fn(),
	updateCloudError: null as Error | null,
	removeCloud: vi.fn(),
	runNow: vi.fn(),
	subscribe: vi.fn(),
	cloudProjectsLoaded: false,
	cloudProjects: undefined as Array<{ id: string }> | undefined,
	providerConnections: undefined as Array<{ provider: string; validationState: string }> | undefined,
}));

vi.mock("../lib/telemetry", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/telemetry")>(),
	captureRendererEvent: mocks.capture,
}));

vi.mock("../lib/platform", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/platform")>(),
}));

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => mocks.navigate }));
vi.mock("../lib/shell-context", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/shell-context")>(),
	useShellMaybe: () => mocks.shell,
}));
vi.mock("./settings/ConnectMobileContent", async (importOriginal) => ({
	...await importOriginal<typeof import("./settings/ConnectMobileContent")>(),
	fetchMobileStatus: async () => ({ endpoints: [{ kind: "tunnel", secure: true, host: "box.example.com", port: 443 }] }),
}));
const codexSnapshot = { id: "codex", label: "Codex", installation: { state: "installed", freshness: "fresh" }, authentication: { state: "authorized", freshness: "fresh" }, effectiveReadiness: "ready", usageCount: 3, lastUsedAt: null };
const ampSnapshot = { ...codexSnapshot, id: "amp", label: "Amp" };
const claudeSnapshot = { ...codexSnapshot, id: "claude-code", label: "Claude Code" };
const cursorSnapshot = { id: "cursor", label: "Cursor", installation: { state: "not_installed", freshness: "fresh" }, authentication: { state: "unknown", freshness: "stale" }, effectiveReadiness: "not_ready", usageCount: 0, lastUsedAt: null };
vi.mock("../hooks/useAgentReadinessQuery", () => ({ useEnsureAgentReadiness: () => true, useAgentReadinessQuery: (_enabled?: boolean, hostId?: string) => (mocks.readinessHosts.push(hostId), { data: { agents: hostId ? [claudeSnapshot] : [mocks.fallbackAmp ? { ...codexSnapshot, effectiveReadiness: "not_ready" } : codexSnapshot, cursorSnapshot, ampSnapshot] } }) }));
vi.mock("../hooks/useProjectDefaultWorker", () => ({ useProjectWorkerDefaults: (projectId: string, hostId?: string) => (mocks.lookupProjects.push(projectId), mocks.defaultsHosts.push(hostId), { loaded: mocks.defaultsLoaded, harness: mocks.defaultWorker, agentConfig: mocks.baseTuning, worker: { agent: mocks.defaultWorker, agentConfig: mocks.workerTuning } }) }));
vi.mock("../hooks/useWorkspaceQuery", () => ({ useWorkspaceQuery: () => ({ data: mocks.workspaces }), useRemoteWorkspaces: () => ({ data: mocks.remoteWorkspaces }), useCloudProjectsQuery: () => ({ data: mocks.cloudProjects ?? (mocks.cloudProjectsLoaded ? [] : undefined) }) }));
vi.mock("../hooks/useAgentModelsQuery", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useAgentModelsQuery")>(),
	agentModelsQueryKey: (agentId: string, projectId: string) => ["agent-models", agentId, projectId],
	agentModelsQueryOptions: (agentId: string, projectId: string, hostId?: string) => (mocks.lookupProjects.push(projectId), mocks.modelHosts.push(hostId), {
		queryKey: ["agent-models", agentId, projectId],
		queryFn: async () => agentId === "amp" ? ({ models: [{ id: "smart", label: "Smart", isDefault: true }, { id: "rush", label: "Rush" }], allowCustom: false, customModelEntry: "none", selectionMode: "mode" }) : mocks.catalogWarning ? ({ models: [], warning: mocks.catalogWarning, allowCustom: false, customModelEntry: "none", selectionMode: "catalog" }) : ({
			models: [{ id: "gpt-5", label: "GPT-5", isDefault: true, efforts: ["low", "high"], defaultEffort: "high" }, { id: "capable", label: "Capable", efforts: ["low", "high"], defaultEffort: "high" }, { id: "plain", label: "Plain", efforts: [] }, { id: "project-model", label: "Project model", efforts: ["minimal", "low"], defaultEffort: "low" }],
			warning: mocks.cachedWarning || undefined,
			allowCustom: false,
			customModelEntry: "none",
			selectionMode: "catalog",
		}),
		enabled: agentId !== "",
	}),
	refreshAgentModels: vi.fn(),
	revalidateAgentModels: vi.fn(),
}));
vi.mock("../hooks/useSettings", () => ({ useSettings: () => ({ settings: {} }) }));
vi.mock("../hooks/useAutomations", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useAutomations")>(),
	useAllAutomations: () => ({ hosts: mocks.hosts ?? [{ hostId: "local", automations: mocks.automations, status: "ready", stale: false, updatedAt: 0 }], isLoading: false }),
	useSchedulePreview: () => ({ preview: mocks.preview.preview, error: null, unsupported: Boolean(mocks.preview.unsupported) }),
	useAutomationRunSupported: (hostId?: string) => !mocks.runUnsupported.includes(hostId ?? "local"),
	useCreateAutomation: (hostId?: string) => (mocks.hookHosts.create.push(hostId), { mutateAsync: mocks.create, isPending: mocks.createPending, error: null }),
	useUpdateAutomation: (hostId?: string) => (mocks.hookHosts.update.push(hostId), { mutateAsync: (...args: unknown[]) => (mocks.mutatedOn.push(hostId), mocks.update(...args)), isPending: false, error: null }),
	useDeleteAutomation: (hostId?: string) => (mocks.hookHosts.remove.push(hostId), { mutate: mocks.removeLocal, isPending: false, error: null }),
	useRunAutomation: (hostId?: string) => (mocks.hookHosts.run.push(hostId), { mutateAsync: mocks.runLocal, isPending: false }),
	useAutomationRuns: (_id: string | null, hostId?: string) => (mocks.hookHosts.runs.push(hostId), { data: mocks.runs, isLoading: false, error: mocks.runsError }),
}));
vi.mock("../hooks/useProviderConnections", () => ({ useProviderConnections: () => ({ data: mocks.providerConnections }) }));
// AO Cloud's own model list for the account, as the control plane answers it: the same for each agent here.
vi.mock("../hooks/useCloudModelCatalog", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../hooks/useCloudModelCatalog")>();
	const catalog = { models: [
		{ id: "cloud-pro", displayName: "Cloud Pro", default: true, efforts: ["low", "medium", "high"], defaultEffort: "medium" },
		{ id: "cloud-lite", displayName: "Cloud Lite", default: false, efforts: ["low", "high"], defaultEffort: "low" },
	] };
	return {
		...actual,
		useCloudModelCatalog: ({ orgId, enabled }: { orgId?: string; agent: string; enabled: boolean }) => {
			const active = enabled && Boolean(orgId);
			const gap = active ? mocks.cloudCatalogGap : undefined;
			return { catalog: active && !gap ? catalog : undefined, gap, loading: false, isFetching: false, query: { refetch: vi.fn() } };
		},
		useCloudAgentCatalogOptions: (orgId?: string) => (agent: string) => orgId
			// An unreadable list is unreadable on the agent rail too.
			? { queryKey: ["cloud-models", orgId, agent], queryFn: async () => { if (mocks.cloudCatalogGap) throw new Error("model list unavailable"); return catalog; }, select: (listed: typeof catalog) => actual.cloudCatalogAsAgentCatalog(agent, listed) }
			: undefined,
	};
});
vi.mock("../hooks/useCloudOffering", () => ({ useCloudOffering: () => ({ chatHarnesses: mocks.cloudChatHarnesses }) }));
vi.mock("../hooks/useCloudAutomations", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useCloudAutomations")>(),
	useCloudAutomations: () => ({ data: mocks.cloudAvailable ? mocks.cloudAutomations : undefined, available: mocks.cloudAvailable, calls: mocks.cloudCalls, orgId: mocks.cloudOrgId, userId: mocks.cloudUserId, accountId: mocks.cloudAccountId, isLoading: false, error: null }),
	useCreateCloudAutomation: () => ({ mutateAsync: mocks.createCloud, reset: vi.fn(), isPending: false, error: mocks.createCloudError, variables: mocks.createCloudVariables }),
	useUpdateCloudAutomation: () => ({ mutateAsync: mocks.updateCloud, reset: vi.fn(), isPending: false, error: mocks.updateCloudError }),
	useDeleteCloudAutomation: () => ({ mutate: mocks.removeCloud, reset: vi.fn(), isPending: false, error: null }),
	useRunCloudAutomationNow: () => ({ mutateAsync: mocks.runNow, isPending: false }),
	useSubscribeCloudAutomation: () => ({ mutateAsync: mocks.subscribe, isPending: false }),
	useCloudAutomationRuns: () => ({ data: mocks.cloudRuns, isLoading: false, error: null }),
}));

// Every test starts with AO Cloud automations off, as on a desktop signed out of AO Cloud.
beforeEach(() => {
	mocks.cloudChatHarnesses = ["claude-code", "codex", "cursor"];
	mocks.cloudAvailable = false; mocks.cloudCalls = false; mocks.cloudCatalogGap = undefined; mocks.cloudAutomations = []; mocks.cloudRuns = []; mocks.cloudUserId = "u1"; mocks.cloudAccountId = "account-1"; mocks.cloudOrgId = "org-1"; mocks.providerConnections = undefined; mocks.cloudProjectsLoaded = false; mocks.cloudProjects = undefined;
	mocks.createCloudError = null; mocks.createCloudVariables = undefined; mocks.updateCloudError = null;
	for (const mock of [mocks.createCloud, mocks.updateCloud, mocks.removeCloud, mocks.runNow, mocks.runLocal, mocks.removeLocal, mocks.subscribe, mocks.navigate]) mock.mockReset();
	mocks.hosts = undefined; mocks.shell = null; mocks.runUnsupported = []; mocks.mutatedOn = []; mocks.createPending = false; mocks.readinessHosts = []; mocks.defaultsHosts = []; mocks.modelHosts = [];
	for (const key of Object.keys(mocks.hookHosts) as Array<keyof typeof mocks.hookHosts>) mocks.hookHosts[key] = [];
	mocks.remoteAutomations = []; mocks.remoteWorkspaces = [];
});

function renderView(ui: ReactNode = <AutomationsView />) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(ui, { wrapper: ({ children }) => <QueryClientProvider client={client}><TooltipProvider>{children}</TooltipProvider></QueryClientProvider> });
}

/** Opens a blank create form through the page's New automation menu. */
async function openBlankCreate(user: Pick<typeof userEvent, "click">) {
	// With automations the toolbar's menu holds the action; the empty state has a single plain button.
	const trigger = screen.getByRole("button", { name: "New automation" });
	await user.click(trigger);
	if (trigger.getAttribute("aria-haspopup") === "menu") await user.click(await screen.findByRole("menuitem", { name: "Start from scratch" }));
}

/** An automation's row in the list; its accessible name is its content: name, schedule, project, status. */
function automationRow(name: string) {
	return screen.getByRole("button", { name: (accessible) => accessible.startsWith(`${name} `) });
}

/** Opens an automation's details panel from its row in the list. */
async function openDetails(user: Pick<typeof userEvent, "click">, name: string) {
	await user.click(automationRow(name));
}

// The automation form's one agent, model and effort picker, as in the composer.
const PICKER = /Agent, model and reasoning effort/;
type Clicker = Pick<typeof userEvent, "click">;

/** Opens the picker's menu, unless it is open already. */
async function openPicker(user: Clicker, dialog: HTMLElement) {
	if (!screen.queryByRole("radiogroup", { name: "Agents" })) await user.click(await within(dialog).findByRole("button", { name: PICKER }));
}

/** The agent chosen on the picker's rail of agents. */
async function chosenAgent(user: Clicker, dialog: HTMLElement) {
	await openPicker(user, dialog);
	return within(screen.getByRole("radiogroup", { name: "Agents" })).getByRole("radio", { checked: true });
}

/** Picks an agent from the picker's rail, a model from its list, or a level from its Effort row. */
async function choose(user: Clicker, dialog: HTMLElement, row: "Agent" | "Model" | "Effort", choice: string | RegExp) {
	await openPicker(user, dialog);
	if (row === "Agent") {
		fireEvent.click(within(screen.getByRole("radiogroup", { name: "Agents" })).getByRole("radio", { name: choice }));
		return;
	}
	if (row === "Effort") await user.click(await screen.findByRole("menuitem", { name: /^Effort/ }));
	fireEvent.click(await screen.findByRole("menuitemradio", { name: choice }));
}

describe("AutomationsView", () => {
	beforeEach(() => { mocks.workspaces = [{ id: "demo", name: "Demo" }]; mocks.defaultWorker = "codex"; mocks.defaultsLoaded = true; mocks.fallbackAmp = false; mocks.workerTuning = {}; mocks.baseTuning = {}; mocks.automations = []; mocks.runsError = null; mocks.runs = []; mocks.catalogWarning = ""; mocks.cachedWarning = ""; mocks.lookupProjects = []; mocks.create.mockReset(); mocks.update.mockReset(); mocks.capture.mockReset(); });

	it("shows a discoverable empty state and create action", () => {
		renderView();
		expect(screen.getByRole("heading", { name: "Automations" })).toBeInTheDocument();
		expect(screen.getByText("No automations yet")).toBeInTheDocument();
		// The empty state owns the only create action; the toolbar waits for a list.
		expect(screen.getAllByRole("button", { name: "New automation" })).toHaveLength(1);
		expect(screen.queryByRole("button", { name: "Search automations" })).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Filter automations" })).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Sort" })).not.toBeInTheDocument();
		// Starters lead the page; the empty message sits below them.
		const starters = screen.getByRole("heading", { name: "Start with a template" });
		expect(starters.compareDocumentPosition(screen.getByText("No automations yet")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("always shows the page title in the topbar", () => {
		renderView();
		const title = screen.getByRole("heading", { name: "Automations" });
		expect(title).not.toHaveClass("sr-only");
		expect(title.closest("header")).toHaveClass("workspace-topbar-container");
		expect(screen.queryByRole("tab")).not.toBeInTheDocument();
	});

	it("offers a blank form and every starter from the New automation menu once automations exist", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true }];
		renderView();
		await user.click(screen.getByRole("button", { name: "New automation" }));
		expect(await screen.findByRole("menuitem", { name: "Start from scratch" })).toBeInTheDocument();
		const starters = screen.getByRole("group", { name: "Templates" });
		for (const name of ["PR review inbox", "Daily issue triage", "Weekly release notes"]) {
			expect(within(starters).getByRole("menuitem", { name })).toBeInTheDocument();
		}
		await user.click(screen.getByRole("menuitem", { name: "Weekly release notes" }));
		expect(within(screen.getByRole("dialog")).getByRole("textbox", { name: "Name" })).toHaveValue("Weekly release notes");
	});

	it("opens a blank form from the empty state's New automation button", async () => {
		const user = userEvent.setup();
		renderView();
		await user.click(screen.getByRole("button", { name: "New automation" }));
		expect(screen.queryByRole("menu")).not.toBeInTheDocument();
		expect(within(screen.getByRole("dialog")).getByRole("textbox", { name: "Name" })).toHaveValue("");
	});

	it("shows the starters on an empty page and only the list once automations exist", () => {
		const { unmount } = renderView();
		expect(screen.getByRole("heading", { name: "Start with a template" })).toBeInTheDocument();
		expect(screen.getByText("Pick a starting point, make it yours, and let your agent take it from there.")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "PR review inbox" })).toHaveTextContent("Weekdays at 9:00 AM");
		expect(screen.getByRole("button", { name: "Daily issue triage" })).toHaveTextContent("Daily at 9:15 AM");
		expect(screen.getByRole("button", { name: "Weekly release notes" })).toHaveTextContent("Every Friday at 4:00 PM");
		unmount();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true }];
		renderView();
		expect(screen.getByRole("heading", { name: "Morning triage" })).toBeInTheDocument();
		// The list starts the page; starters stay in the New automation menu.
		expect(screen.queryByRole("heading", { name: "Start with a template" })).not.toBeInTheDocument();
		expect(screen.getByRole("group", { name: "Status" })).toBeInTheDocument();
		expect(screen.queryByText("No automations yet")).not.toBeInTheDocument();
	});

	it("lists a remote machine's automation under that machine and pauses it there", async () => {
		const user = userEvent.setup();
		mocks.hosts = [
			{ hostId: "local", automations: [], status: "ready", stale: false, updatedAt: 0 },
			{ hostId: "https://nuc.example", automations: [{ id: "nightly", projectId: "my-home", displayName: "Nightly on the NUC", prompt: "Run the nightly", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=3;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true }], status: "ready", stale: false, updatedAt: 0 },
		];
		mocks.shell = { remoteHosts: [{ hostId: "https://nuc.example", label: "NUC", url: "https://nuc.example", status: "connected" }], remoteWorkspaces: [{ id: "my-home", name: "My home", hostId: "https://nuc.example" }], retryRemoteHosts: vi.fn() };
		renderView();

		expect(screen.queryByText("No automations yet")).not.toBeInTheDocument();
		expect(automationRow("Nightly on the NUC")).toHaveTextContent("NUC");
		expect(automationRow("Nightly on the NUC")).toHaveTextContent("My home");
		await openDetails(user, "Nightly on the NUC");
		await user.click(screen.getByRole("switch", { name: "Disable Nightly on the NUC" }));

		expect(mocks.update).toHaveBeenCalledWith({ id: "nightly", body: { enabled: false } });
		expect(mocks.mutatedOn).toContain("https://nuc.example");
	});

	it("names the machine to restart when a remote machine's last run could not be closed, and not while it is offline", async () => {
		const user = userEvent.setup();
		const activeRun = { id: "run", status: "running", scheduledFor: "2026-12-24T09:00:00Z", closingSince: "2026-12-24T09:30:00Z" };
		const host = (stale: boolean) => [
			{ hostId: "local", automations: [], status: "ready", stale: false, updatedAt: 0 },
			{ hostId: "https://nuc.example", automations: [{ id: "nightly", projectId: "my-home", displayName: "Nightly on the NUC", prompt: "Run the nightly", kind: "worker", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true, activeRun }], status: stale ? "error" : "ready", stale, ...(stale ? { errorKind: "offline" } : {}), updatedAt: 0 },
		];
		const shell = (status: string) => ({ remoteHosts: [{ hostId: "https://nuc.example", label: "NUC", url: "https://nuc.example", status }], remoteWorkspaces: [{ id: "my-home", name: "My home", hostId: "https://nuc.example" }], retryRemoteHosts: vi.fn() });
		mocks.hosts = host(false);
		mocks.shell = shell("connected");
		const view = renderView();
		await openDetails(user, "Nightly on the NUC");
		expect(await screen.findByText("The last run could not be closed. If this stays, restart NUC, then run it again.")).toBeInTheDocument();
		view.unmount();

		mocks.hosts = host(true);
		mocks.shell = shell("offline");
		renderView();
		await openDetails(user, "Nightly on the NUC");
		expect(await screen.findByText("Changes wait until NUC is back.")).toBeInTheDocument();
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
		expect(screen.queryByText(/could not be closed/)).not.toBeInTheDocument();
	});

	it("names the machine to restart in its refusal of Run now, and keeps an older daemon's words", async () => {
		const user = userEvent.setup();
		const daemonWords = "The last run could not be closed, so a new one was not started. If it keeps failing, restart this computer, then run it again.";
		mocks.hosts = [
			{ hostId: "local", automations: [{ id: "nightly", projectId: "demo", displayName: "Local nightly", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true }], status: "ready", stale: false, updatedAt: 0 },
			{ hostId: "https://nuc.example", automations: [{ id: "nightly", projectId: "my-home", displayName: "Nightly on the NUC", prompt: "Run the nightly", kind: "worker", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true }], status: "ready", stale: false, updatedAt: 0 },
		];
		mocks.shell = { remoteHosts: [{ hostId: "https://nuc.example", label: "NUC", url: "https://nuc.example", status: "connected" }], remoteWorkspaces: [{ id: "my-home", name: "My home", hostId: "https://nuc.example" }], retryRemoteHosts: vi.fn() };
		const refusal = (details?: object) => apiErrorException({ error: "conflict", code: "AUTOMATION_RUN_IN_PROGRESS", message: daemonWords, details });
		mocks.runLocal.mockRejectedValueOnce(refusal({ lastRunNotClosed: true })).mockRejectedValueOnce(refusal());
		const { rerender } = renderView();
		await openDetails(user, "Nightly on the NUC");
		const details = () => screen.getByRole("complementary", { name: "Nightly on the NUC" });
		const runNow = () => screen.getByRole("button", { name: "Run Nightly on the NUC now" });
		await user.click(runNow());
		expect(within(details()).getByRole("alert").textContent).toBe("NUC: The last run could not be closed, so a new one was not started. Try again in a moment. If it keeps failing, restart NUC, then run it again.");
		expect(runNow()).toBeDisabled();
		await openDetails(user, "Local nightly");
		expect(screen.getByRole("button", { name: "Run Local nightly now" })).toBeEnabled();
		mocks.hosts[0]!.updatedAt = 1;
		await openDetails(user, "Nightly on the NUC");
		expect(runNow()).toBeDisabled();
		mocks.hosts[1]!.updatedAt = 1;
		rerender(<AutomationsView />);
		expect(runNow()).toBeEnabled();
		await user.click(runNow());
		expect(within(details()).getByRole("alert").textContent).toBe(`NUC: ${daemonWords}`);
	});

	it("keeps creating here while remote machines' lists fail or load", () => {
		mocks.hosts = [
			{ hostId: "local", automations: [], status: "ready", stale: false, updatedAt: 0 },
			{ hostId: "https://nuc.example", automations: [], status: "error", stale: true, errorKind: "offline", updatedAt: 0 },
			{ hostId: "https://slow.example", automations: [], status: "loading", stale: false, updatedAt: 0 },
		];
		mocks.shell = { remoteHosts: [{ hostId: "https://nuc.example", label: "NUC", url: "https://nuc.example", status: "offline" }], remoteWorkspaces: [], retryRemoteHosts: vi.fn() };
		renderView();

		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "New automation" })).toBeInTheDocument();
	});

	it("preselects the project's resolved default worker like New Task", async () => {
		renderView();
		await openBlankCreate(userEvent);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(await chosenAgent(userEvent, dialog)).toHaveAccessibleName("Codex");
		expect(await within(dialog).findByRole("button", { name: PICKER })).toHaveTextContent("GPT-5");
		expect(screen.queryByRole("option", { name: "Project default" })).not.toBeInTheDocument();
		expect(screen.queryByRole("combobox", { name: "Session kind" })).not.toBeInTheDocument();
	});

	it("offers no Cloud project or Cloud standalone agent as an automation's project", async () => {
		// The local daemon runs automations and answers "Unknown project" for a Cloud one.
		mocks.workspaces = [
			{ id: "demo", name: "Demo" },
			{ id: "cloud-1", name: "Cloud app", kind: "cloud", cloudOrgId: "org-1", sessions: [] },
			{ id: "agent-1", name: "Fix the flaky test", kind: "cloud", standaloneAgent: true, sessions: [] },
		];
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(await screen.findByRole("menuitem", { name: "Demo" })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Fix the flaky test" })).not.toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Cloud app" })).not.toBeInTheDocument();
	});

	it("offers Sessions first and creates an automation there", async () => {
		// The Scratchpad's own grouping in the workspace list is not offered twice.
		mocks.workspaces = [{ id: "demo", name: "Demo" }, { id: "__standalone__", name: "Sessions", kind: "standalone" }];
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Sessions", "Demo"]);
		await user.click(screen.getByRole("menuitem", { name: "Sessions" }));
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toHaveTextContent("Sessions");
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Notes digest");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Summarize my notes");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ projectId: "__standalone__", harness: "codex", kind: "worker" }));
		// Project defaults and the model list are read for no project, never for the Scratchpad's id.
		expect(mocks.lookupProjects).not.toContain("__standalone__");
	});

	it("names a Sessions automation and edits it there", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "automation-1", projectId: "__standalone__", displayName: "Notes digest", prompt: "Summarize", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		renderView();
		expect(screen.getByText("Sessions")).toBeInTheDocument();
		await openDetails(user, "Notes digest");
		await user.click(screen.getByRole("button", { name: "Edit Notes digest" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const project = within(dialog).getByRole("button", { name: /^Project:/ });
		expect(project).toHaveTextContent("Sessions");
		expect(project).toBeDisabled();
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " renamed");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: { displayName: "Notes digest renamed", prompt: "Summarize" } });
		expect(mocks.lookupProjects).not.toContain("__standalone__");
	});

	it("edits an automation from its card action", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", harness: "codex", model: "gpt-5", effort: "high", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		renderView();
		await openDetails(user, "Morning triage");
		await user.click(screen.getByRole("button", { name: "Edit Morning triage" }));

		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("Morning triage");
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveValue("Review");
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toBeDisabled();
		expect(await chosenAgent(userEvent, dialog)).toHaveAccessibleName("Codex");
		expect(within(dialog).getByLabelText("Time")).toHaveValue("09:30");

		const name = within(dialog).getByRole("textbox", { name: "Name" });
		await user.clear(name);
		await user.type(name, "Evening triage");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

		expect(mocks.update).toHaveBeenCalledWith({
			id: "automation-1",
			body: expect.objectContaining({
				displayName: "Evening triage",
				prompt: "Review",
			}),
		});
		expect(within(dialog).queryByRole("combobox", { name: "Start from" })).not.toBeInTheDocument();
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("templateId");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("projectId");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("timezone");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("harness");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("rrule");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("model");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("effort");
	});

	it("saves model and effort overrides for a new automation", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await choose(user, dialog, "Model", /^Capable/);
		await choose(user, dialog, "Effort", "Low");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ model: "capable", effort: "low" }));
	});

	it("clears saved effort when editing to a model without effort support", async () => {
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "codex", model: "capable", effort: "high", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const picker = await within(dialog).findByRole("button", { name: PICKER });
		expect(picker).toHaveTextContent("Capable");
		expect(picker).toHaveTextContent("High");
		await choose(user, dialog, "Model", /^Plain/);
		expect(picker).toHaveTextContent(/^Plain$/);
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ model: "plain", effort: "" }) });
	});

	it("enables saving after switching an invalid effort to a mode-based agent", async () => {
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "codex", model: "capable", effort: "unsupported", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await waitFor(() => expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeDisabled());
		await choose(user, dialog, "Agent", /Amp/);
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent(/^Smart$/));
		expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeEnabled();
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ harness: "amp", model: "", effort: "" }) });
	});

	it("pins the catalog harness when adding a model to an unpinned automation", async () => {
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await choose(user, dialog, "Model", /^Capable/);
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ harness: "codex", model: "capable" }) });
	});

	it.each(["effort", "mode"] as const)("pins the harness for an %s-only edit", async (field) => {
		mocks.defaultWorker = field === "mode" ? "amp" : "codex";
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "", model: field === "effort" ? "capable" : "", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		if (field === "effort") {
			await choose(user, dialog, "Effort", "Low");
		} else {
			await choose(user, dialog, "Model", /^Rush/);
		}
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ harness: mocks.defaultWorker, [field]: field === "effort" ? "low" : "rush" }) });
		expect(mocks.update.mock.calls[0][0].body).toMatchObject({ model: field === "effort" ? "capable" : "", mode: field === "mode" ? "rush" : "", effort: field === "effort" ? "low" : "" });
	});

	it("clears fallback tuning when the project default harness resolves later", async () => {
		mocks.defaultWorker = "";
		const user = userEvent.setup();
		const view = renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await choose(user, dialog, "Model", /^Capable/);
		await choose(user, dialog, "Effort", "Low");
		mocks.defaultWorker = "amp";
		view.rerender(<AutomationsView />);
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent(/^Smart$/));
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ harness: "amp", model: "", mode: "", effort: "" }));
	});

	it.each(["worker", "base"] as const)("shows inherited %s model and effort and pins them on an effort edit", async (source) => {
		if (source === "worker") mocks.workerTuning = { model: "capable", effort: "low" };
		else mocks.baseTuning = { model: "capable", effort: "low" };
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Capable"));
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Low");
		await choose(user, dialog, "Effort", "High");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ harness: "codex", model: "capable", effort: "high" }) });
	});

	it("offers effort levels from the inherited model rather than the catalog default", async () => {
		mocks.workerTuning = { model: "project-model", effort: "minimal" };
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Project model"));
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Minimal");
		await openPicker(user, dialog);
		await user.click(await screen.findByRole("menuitem", { name: /^Effort/ }));
		expect(screen.queryByRole("menuitemradio", { name: "High" })).not.toBeInTheDocument();
		fireEvent.click(screen.getByRole("menuitemradio", { name: "Low" }));
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: expect.objectContaining({ harness: "codex", model: "project-model", effort: "low" }) });
	});

	it("preserves inherited tuning on an unrelated edit", async () => {
		mocks.workerTuning = { model: "capable", effort: "low" };
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Capable"));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " renamed");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("model");
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("effort");
	});

	it("preserves hydrated unpinned tuning until project defaults finish loading", async () => {
		mocks.defaultWorker = "";
		mocks.defaultsLoaded = false;
		mocks.fallbackAmp = true;
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Review", prompt: "Review", kind: "worker", harness: "", model: "capable", effort: "low", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		const view = renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeDisabled();
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " renamed");
		mocks.defaultWorker = "codex";
		mocks.defaultsLoaded = true;
		view.rerender(<AutomationsView />);
		await waitFor(() => expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Capable"));
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Low");
		expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeEnabled();
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: { displayName: "Review renamed", prompt: "Review" } });
	});

	it("allows renaming an unpinned automation after missing-project defaults fail", async () => {
		mocks.defaultWorker = "";
		mocks.defaultsLoaded = false;
		mocks.automations = [{ id: "automation-1", projectId: "missing", displayName: "Review", prompt: "Review", kind: "worker", harness: "", model: "capable", effort: "low", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const user = userEvent.setup();
		const view = renderView();
		await openDetails(user, "Review");
		await user.click(screen.getByRole("button", { name: "Edit Review" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toHaveTextContent("missing");
		expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeDisabled();
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " renamed");
		// A settled error provides no defaults; the fallback and saved tuning remain.
		mocks.defaultsLoaded = true;
		view.rerender(<AutomationsView />);
		await waitFor(() => expect(within(dialog).getByRole("button", { name: "Save changes" })).toBeEnabled());
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Capable");
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Low");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: { displayName: "Review renamed", prompt: "Review" } });
	});

	it("starts each local run fresh unless it is set to continue the last run", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		let dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(within(dialog).getByRole("combobox", { name: "Each run" })).toHaveTextContent("Starts fresh");
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Triage");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Triage new issues");
		await user.click(within(dialog).getByRole("combobox", { name: "Each run" }));
		await user.click(screen.getByRole("option", { name: "Continues the last run" }));
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ continueSession: true }));

		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Triage", prompt: "Triage new issues", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, continueSession: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		cleanup();
		renderView();
		await openDetails(user, "Triage");
		expect(screen.getByRole("complementary", { name: "Triage" })).toHaveTextContent("Continues the last run");
		await user.click(screen.getByRole("button", { name: "Edit Triage" }));
		dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await user.click(within(dialog).getByRole("combobox", { name: "Each run" }));
		await user.click(screen.getByRole("option", { name: "Starts fresh" }));
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "automation-1", body: { displayName: "Triage", prompt: "Triage new issues", continueSession: false } });
	});

	it("creates a weekly automation on the chosen weekday", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Friday review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "Weekly" }));
		await user.click(within(dialog).getByRole("combobox", { name: "Day" }));
		await user.click(screen.getByRole("option", { name: "Friday" }));
		const time = within(dialog).getByLabelText("Time");
		await user.clear(time);
		await user.type(time, "0930");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		expect(mocks.create).toHaveBeenCalledWith(
			expect.objectContaining({
				projectId: "demo",
				displayName: "Friday review",
				prompt: "Review the board",
				rrule: "FREQ=WEEKLY;BYDAY=FR;BYHOUR=9;BYMINUTE=30;BYSECOND=0",
			}),
		);
	});

	it("creates a when-called automation without a schedule and shows its address", async () => {
		const user = userEvent.setup();
		const view = renderView();
		await openBlankCreate(user);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Issue triage");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Triage the issue");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "When called" }));
		expect(within(dialog).queryByLabelText("Time")).not.toBeInTheDocument();
		await user.type(within(dialog).getByLabelText("Signature header"), "X-Hub-Signature-256");
		await user.type(within(dialog).getByLabelText("Secret"), "s3cret");
		await user.type(within(dialog).getByLabelText("Filters"), "body.action=opened");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		const body = mocks.create.mock.calls[0]?.[0];
		expect(body).toMatchObject({ trigger: "call", hookSecret: "s3cret", hookSignatureHeader: "X-Hub-Signature-256", hookFilters: ["body.action=opened"] });
		expect(body).not.toHaveProperty("rrule");
		expect(body).not.toHaveProperty("timezone");

		view.unmount();
		mocks.automations = [{ id: "called", projectId: "demo", displayName: "Issue triage", prompt: "Triage", kind: "worker", harness: "codex", trigger: "call", hookKey: "hk_abc", rrule: "", timezone: "", enabled: true }];
		renderView();
		expect(automationRow("Issue triage")).toHaveTextContent("When called");
		await openDetails(user, "Issue triage");
		expect(await screen.findByText("https://box.example.com:443/hooks/hk_abc")).toBeInTheDocument();
	});

	it("reports the create funnel from dialog open through success", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		expect(mocks.capture).toHaveBeenCalledWith("ao.automations.create_opened");

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Friday review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		const funnel = { project_id: "demo", schedule_preset: "daily", prompt_length_bucket: "xs" };
		expect(mocks.capture).not.toHaveBeenCalledWith("ao.renderer.automation_create_requested", expect.anything());
		expect(mocks.capture).toHaveBeenCalledWith("ao.renderer.automation_create_succeeded", funnel);
		expect(mocks.capture).not.toHaveBeenCalledWith("ao.renderer.automation_create_failed", expect.anything());
	});

	it("reports a failed create and keeps the dialog open with its error", async () => {
		const user = userEvent.setup();
		mocks.create.mockRejectedValueOnce(new Error("daemon unreachable"));
		renderView();
		await openBlankCreate(user);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Friday review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		expect(mocks.capture).toHaveBeenCalledWith("ao.renderer.automation_create_failed", expect.objectContaining({ project_id: "demo" }));
		expect(mocks.capture).not.toHaveBeenCalledWith("ao.renderer.automation_create_succeeded", expect.anything());
		expect(screen.getByRole("dialog", { name: "New automation" })).toBeInTheDocument();
	});

	it("reports no create funnel while editing an existing automation", async () => {
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Nightly", prompt: "Check CI", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: new Date().toISOString(), createdAt: new Date().toISOString(), updatedAt: new Date().toISOString() }];
		const user = userEvent.setup();
		renderView();
		await openDetails(user, "Nightly");
		await user.click(screen.getByRole("button", { name: "Edit Nightly" }));

		expect(screen.getByRole("dialog", { name: "Edit automation" })).toBeInTheDocument();
		expect(mocks.capture).not.toHaveBeenCalled();
	});

	it("creates a custom weekly automation on the chosen weekday", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Wednesday review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "Custom" }));
		await user.click(within(dialog).getByRole("combobox", { name: "Frequency" }));
		await user.click(screen.getByRole("option", { name: "Weekly" }));
		await user.click(within(dialog).getByRole("combobox", { name: "Day" }));
		await user.click(screen.getByRole("option", { name: "Wednesday" }));
		const hour = within(dialog).getByLabelText("Hour");
		const minute = within(dialog).getByLabelText("Minute");
		await user.clear(hour);
		await user.type(hour, "16");
		await user.clear(minute);
		await user.type(minute, "45");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		expect(mocks.create).toHaveBeenCalledWith(
			expect.objectContaining({
				rrule: "FREQ=WEEKLY;BYDAY=WE;BYHOUR=16;BYMINUTE=45;BYSECOND=0",
			}),
		);
	});

	it("sends an updated weekly RRULE when the day changes", async () => {
		const user = userEvent.setup();
		const rrule = "FREQ=WEEKLY;BYDAY=MO;BYHOUR=9;BYMINUTE=0;BYSECOND=0";
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Weekly sync", prompt: "Review", kind: "worker", harness: "codex", rrule, timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		renderView();
		await openDetails(user, "Weekly sync");
		await user.click(screen.getByRole("button", { name: "Edit Weekly sync" }));

		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const day = within(dialog).getByRole("combobox", { name: "Day" });
		await user.click(day);
		await user.click(screen.getByRole("option", { name: "Friday" }));
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

		expect(mocks.update.mock.calls[0][0].body).toEqual(
			expect.objectContaining({
				rrule: "FREQ=WEEKLY;BYDAY=FR;BYHOUR=9;BYMINUTE=0;BYSECOND=0",
			}),
		);
	});

	it("omits a custom recurrence rule when only non-schedule fields change", async () => {
		const user = userEvent.setup();
		const rrule = "DTSTART:20260826T090000Z\nRRULE:FREQ=DAILY;INTERVAL=2;BYHOUR=9;BYMINUTE=0;BYSECOND=0";
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Every other day", prompt: "Review", kind: "worker", harness: "codex", rrule, timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		renderView();
		await openDetails(user, "Every other day");
		await user.click(screen.getByRole("button", { name: "Edit Every other day" }));

		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toHaveTextContent("Custom");
		expect(within(dialog).getByRole("combobox", { name: "Frequency" })).toBeInTheDocument();
		const name = within(dialog).getByRole("textbox", { name: "Name" });
		await user.clear(name);
		await user.type(name, "Renamed");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

		expect(mocks.update).toHaveBeenCalledWith({
			id: "automation-1",
			body: expect.objectContaining({
				displayName: "Renamed",
			}),
		});
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("rrule");
	});

	it.each([
		"FREQ=DAILY;BYHOUR=9,17;BYMINUTE=0;BYSECOND=0",
		"FREQ=DAILY;BYHOUR=9;BYMINUTE=0,30;BYSECOND=0",
		"FREQ=WEEKLY;BYDAY=FR;BYHOUR=9,17;BYMINUTE=0;BYSECOND=0",
		"FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9;BYMINUTE=0,30;BYSECOND=0",
		"FREQ=MONTHLY;BYMONTHDAY=1,15;BYHOUR=9;BYMINUTE=0;BYSECOND=0",
		"FREQ=MONTHLY;BYMONTHDAY=-1;BYHOUR=9;BYMINUTE=0;BYSECOND=0",
		"FREQ=MONTHLY;BYMONTHDAY=1;BYHOUR=9,17;BYMINUTE=0;BYSECOND=0",
	])("preserves unsupported anchored schedule %s on a prompt-only edit", async (rule) => {
		const user = userEvent.setup();
		const rrule = `DTSTART:20261015T080000Z\nRRULE:${rule}`;
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "API schedule", prompt: "Review", kind: "worker", harness: "codex", rrule, timezone: "UTC", enabled: true }];
		renderView();
		await openDetails(user, "API schedule");
		await user.click(screen.getByRole("button", { name: "Edit API schedule" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toHaveTextContent("Custom");
		const prompt = within(dialog).getByRole("textbox", { name: "Prompt" });
		await user.clear(prompt);
		await user.type(prompt, "Review open issues");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledExactlyOnceWith({
			id: "automation-1", body: { displayName: "API schedule", prompt: "Review open issues" },
		});
	});

	it("preserves an inherited harness when only unrelated fields change", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Inherited worker", prompt: "Review", kind: "worker", harness: "", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		renderView();
		await openDetails(user, "Inherited worker");
		await user.click(screen.getByRole("button", { name: "Edit Inherited worker" }));

		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(await chosenAgent(userEvent, dialog)).toHaveAccessibleName("Codex");
		const name = within(dialog).getByRole("textbox", { name: "Name" });
		await user.clear(name);
		await user.type(name, "Renamed inherited worker");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

		expect(mocks.update).toHaveBeenCalledWith({
			id: "automation-1",
			body: expect.objectContaining({
				displayName: "Renamed inherited worker",
			}),
		});
		expect(mocks.update.mock.calls[0][0].body).not.toHaveProperty("harness");
	});

	it("uses AO popup controls instead of native browser selects", async () => {
		const view = renderView();
		await openBlankCreate(userEvent);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(dialog.querySelector('select:not([aria-hidden="true"])')).toBeNull();
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toBeInTheDocument();
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toBeInTheDocument();
		expect(await within(dialog).findByRole("button", { name: PICKER })).toHaveTextContent("GPT-5");
		expect(view.container.querySelector('[data-slot="select-content"]')).toBeNull();
	});

	it("uses a 24-hour text time field that only accepts clock digits", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		const time = within(dialog).getByLabelText("Time");
		expect(time).toHaveAttribute("type", "text");
		expect(time).toHaveAttribute("inputMode", "numeric");
		await user.clear(time);
		await user.type(time, "0705");
		expect(time).toHaveValue("07:05");
	});

	it("rejects out-of-range time digits while typing", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);

		const time = within(screen.getByRole("dialog", { name: "New automation" })).getByLabelText("Time");
		await user.clear(time);
		await user.type(time, "9999");
		expect(time).toHaveValue("09");
		await user.clear(time);
		await user.type(time, "2560");
		expect(time).toHaveValue("20");
		await user.clear(time);
		await user.type(time, "2360");
		expect(time).toHaveValue("23:0");
		await user.clear(time);
		await user.type(time, "2359");
		expect(time).toHaveValue("23:59");
	});

	it("rejects an empty time before create", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);

		const time = screen.getByLabelText("Time");
		await user.clear(time);
		await user.click(screen.getByRole("button", { name: "Create automation" }));

		expect(time).toBeInvalid();
		expect(time).toHaveAccessibleDescription("Choose a valid time.");
		expect(mocks.create).not.toHaveBeenCalled();
	});

	it("uses AO's shared centered dialog without a purpose selector", async () => {
		renderView();
		await openBlankCreate(userEvent);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(dialog).toHaveAttribute("data-dialog-surface", "frame");
		expect(dialog).toHaveClass("bg-popover", "rounded-(--radius-settings-dialog-lg)");
		expect(within(dialog).getByRole("heading", { name: "New automation" })).toHaveClass("text-heading-sm");
		expect(dialog).toHaveClass("left-[50%]", "top-[50%]");
		expect(dialog).not.toHaveClass("right-0", "h-dvh");
		expect(within(dialog).queryByText(/purpose|more options/i)).not.toBeInTheDocument();
	});

	it("shows an agent's model error as an icon and holds Create until it clears", async () => {
		mocks.catalogWarning = "Codex is not signed in; sign in to load its models";
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		// The message is the icon's, read on hover or focus, not a line of its own.
		expect(await within(dialog).findByRole("button", { name: "Model warning" })).toHaveAccessibleDescription("Codex is not signed in; sign in to load its models");
		expect(within(dialog).getByText("Codex is not signed in; sign in to load its models")).toHaveClass("sr-only");
		expect(within(dialog).getByRole("button", { name: "Create automation" })).toBeDisabled();
		await choose(user, dialog, "Agent", /Amp/);
		await waitFor(() => expect(within(dialog).queryByRole("button", { name: "Model warning" })).not.toBeInTheDocument());
		expect(within(dialog).getByRole("button", { name: "Create automation" })).toBeEnabled();
	});

	it("shows a warning beside a usable model list without holding Create", async () => {
		mocks.cachedWarning = "Model discovery failed; showing cached models";
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Review");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Review the board");
		expect(await within(dialog).findByRole("button", { name: "Model warning" })).toHaveAccessibleDescription("Model discovery failed; showing cached models");
		expect(within(dialog).getByRole("button", { name: "Create automation" })).toBeEnabled();
	});

	it("offers Weekdays as a schedule with one time field", async () => {
		const user = userEvent.setup();
		renderView();
		await user.click(screen.getByRole("button", { name: "PR review inbox" }));
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toHaveTextContent("Weekdays");
		expect(within(dialog).getByLabelText("Time")).toHaveValue("09:00");
		expect(within(dialog).queryByRole("combobox", { name: "Frequency" })).not.toBeInTheDocument();

		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		const time = within(dialog).getByLabelText("Time");
		await user.clear(time);
		await user.type(time, "0815");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ rrule: "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=8;BYMINUTE=15;BYSECOND=0" }));
		expect(mocks.capture).toHaveBeenCalledWith("ao.renderer.automation_create_succeeded", expect.objectContaining({ schedule_preset: "custom" }));
	});

	it("puts the caret in the name from its pencil", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: "Rename" }));
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveFocus();
	});

	it("names the dialog in one quiet title, without a breadcrumb", async () => {
		renderView();
		await openBlankCreate(userEvent);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(within(dialog).getByRole("heading", { name: "New automation" })).toHaveClass("text-muted-foreground");
		expect(within(dialog).queryByText("Automations")).not.toBeInTheDocument();
	});

	it("keeps Next run current while the dialog stays open", async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		vi.setSystemTime(new Date(2026, 10, 14, 23, 0));
		try {
			const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
			renderView();
			await openBlankCreate(user);
			const dialog = screen.getByRole("dialog", { name: "New automation" });
			const time = within(dialog).getByLabelText("Time");
			await user.clear(time);
			await user.type(time, "2330");
			expect(within(dialog).getByText(/^Today, /)).toBeInTheDocument();
			await act(async () => { vi.advanceTimersByTime(31 * 60 * 1000); });
			expect(within(dialog).getByText(/^Tomorrow, /)).toBeInTheDocument();
		} finally {
			vi.useRealTimers();
		}
	});

	it("shows AO-styled inline feedback when required fields are missing", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		await user.click(screen.getByRole("button", { name: "Create automation" }));

		const dialog = screen.getByRole("dialog", { name: "New automation" });
		const project = within(dialog).getByRole("button", { name: /^Project:/ });
		expect(within(dialog).getByRole("alert")).toHaveTextContent("Complete the highlighted fields.");
		expect(project).toHaveAttribute("aria-invalid", "true");
		expect(project).toHaveAccessibleDescription("Select a project.");
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveAccessibleDescription("Enter a name.");
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveAccessibleDescription("Enter a prompt.");
		expect(mocks.create).not.toHaveBeenCalled();
	});

	it("clears a field error as soon as the field is corrected", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		await user.click(screen.getByRole("button", { name: "Create automation" }));

		const project = screen.getByRole("button", { name: /^Project:/ });
		expect(project).toHaveAttribute("aria-invalid", "true");
		await user.click(project);
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));

		expect(project).not.toHaveAttribute("aria-invalid");
		expect(screen.queryByText("Select a project.")).not.toBeInTheDocument();
	});

	it("keeps inline feedback until a text field has meaningful content", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		await user.click(screen.getByRole("button", { name: "Create automation" }));

		const name = screen.getByRole("textbox", { name: "Name" });
		expect(name).toHaveAccessibleDescription("Enter a name.");
		await user.type(name, " ");
		expect(name).toHaveAccessibleDescription("Enter a name.");
		await user.type(name, "Morning");
		expect(screen.queryByText("Enter a name.")).not.toBeInTheDocument();
	});

	it("defaults create time to the current local clock", async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		vi.setSystemTime(new Date(2026, 8, 22, 14, 7, 0));
		renderView();
		await openBlankCreate(userEvent);
		expect(screen.getByLabelText("Time")).toHaveValue("14:07");
		vi.useRealTimers();
	});

	it("filters paused automations and keeps schedule and project names readable", async () => {
		const base = { projectId: "demo", prompt: "Review the board", kind: "worker", harness: "codex", rrule: "FREQ=WEEKLY;BYDAY=FR;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC" };
		mocks.automations = [{ ...base, id: "active", displayName: "Friday review", enabled: true }, { ...base, id: "paused", displayName: "Paused review", enabled: false }];
		renderView();
		expect(screen.getAllByText("Demo")).toHaveLength(2);
		expect(screen.getAllByText("Every Friday at 9:30 AM")).toHaveLength(2);
		const status = screen.getByRole("group", { name: "Status" });
		expect(within(status).getByRole("button", { name: "All 2" })).toHaveAttribute("aria-pressed", "true");
		await userEvent.click(within(status).getByRole("button", { name: "Paused 1" }));
		expect(within(status).getByRole("button", { name: "Paused 1" })).toHaveAttribute("aria-pressed", "true");
		expect(screen.queryByRole("heading", { name: "Friday review" })).not.toBeInTheDocument();
		expect(screen.getByRole("heading", { name: "Paused review" })).toBeInTheDocument();
		// The pressed pill is the status cue, so no status chip repeats it.
		expect(screen.queryByRole("button", { name: /Remove filter Status/ })).not.toBeInTheDocument();
		await userEvent.click(within(status).getByRole("button", { name: "Enabled 1" }));
		expect(screen.getByRole("heading", { name: "Friday review" })).toBeInTheDocument();
		expect(screen.queryByRole("heading", { name: "Paused review" })).not.toBeInTheDocument();
	});

	it("offers a project filter only when automations span more than one project", async () => {
		const user = userEvent.setup();
		const base = { prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true };
		mocks.automations = [{ ...base, id: "a", projectId: "demo", displayName: "Demo triage" }];
		const { unmount } = renderView();
		expect(screen.queryByRole("button", { name: "Filter automations" })).not.toBeInTheDocument();
		unmount();
		mocks.automations = [{ ...base, id: "a", projectId: "demo", displayName: "Demo triage" }, { ...base, id: "b", projectId: "other", displayName: "Other triage" }];
		renderView();
		await user.click(screen.getByRole("button", { name: "Filter automations" }));
		expect(screen.queryByRole("menuitemradio", { name: /Paused/ })).not.toBeInTheDocument();
		await user.click(await screen.findByRole("menuitemradio", { name: "Demo" }));
		expect(screen.getByRole("heading", { name: "Demo triage" })).toBeInTheDocument();
		expect(screen.queryByRole("heading", { name: "Other triage" })).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Remove filter Project: Demo" }));
		expect(screen.getByRole("heading", { name: "Other triage" })).toBeInTheDocument();
	});

	it("sorts by next run with paused automations last, or by name", async () => {
		const base = { projectId: "demo", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC" };
		mocks.automations = [
			{ ...base, id: "a", displayName: "Alpha", enabled: false, nextRunAt: "2026-11-11T08:00:00Z" },
			{ ...base, id: "b", displayName: "Bravo", enabled: true, nextRunAt: "2026-11-12T09:00:00Z" },
			{ ...base, id: "c", displayName: "Charlie", enabled: true, nextRunAt: "2026-11-11T09:00:00Z" },
		];
		renderView();
		const names = () => screen.getAllByRole("article").map((row) => within(row).getByRole("heading", { level: 2 }).textContent);
		expect(names()).toEqual(["Charlie", "Bravo", "Alpha"]);
		await userEvent.click(screen.getByRole("button", { name: "Sort" }));
		await userEvent.click(await screen.findByRole("menuitemradio", { name: "Name" }));
		expect(names()).toEqual(["Alpha", "Bravo", "Charlie"]);
	});

	it.each([
		["FREQ=DAILY;BYHOUR=8;BYMINUTE=30;BYSECOND=0", "Daily at 8:30 AM"],
		["FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9;BYMINUTE=0;BYSECOND=0", "Weekdays at 9:00 AM"],
		["FREQ=WEEKLY;BYDAY=MO,WE,FR;BYHOUR=10;BYMINUTE=0;BYSECOND=0", "Every Mon, Wed, Fri at 10:00 AM"],
		["FREQ=MONTHLY;BYMONTHDAY=1;BYHOUR=10;BYMINUTE=0;BYSECOND=0", "Monthly on day 1 at 10:00 AM"],
		["FREQ=HOURLY", "Repeats hourly"],
	])("shows the complete schedule from a canonical daemon rule %s", (rule, label) => {
		mocks.automations = [{ id: "canonical", projectId: "demo", displayName: "Scheduled review", prompt: "Review", kind: "worker", rrule: `DTSTART;TZID=Asia/Kolkata:20261001T183600\nRRULE:${rule}`, timezone: "Asia/Kolkata", enabled: true }];
		renderView();
		expect(within(screen.getByRole("article")).getByText(label)).toBeInTheDocument();
	});

	it("reads each row's status as part of its name", () => {
		const base = { projectId: "demo", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC" };
		mocks.automations = [{ ...base, id: "paused", displayName: "Paused review", enabled: false }];
		renderView();
		expect(automationRow("Paused review")).toHaveAccessibleName(/^Paused review .*Demo.*Paused$/);
	});

	it("opens details in a side panel and surfaces failed toggles", async () => {
		mocks.automations = [{ id: "active", projectId: "demo", displayName: "Morning triage", prompt: "Review the board", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		mocks.update.mockRejectedValue(new Error("Could not pause"));
		renderView();
		const row = automationRow("Morning triage");
		expect(row).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
		await userEvent.click(row);
		expect(row).toHaveAttribute("aria-expanded", "true");
		const details = screen.getByRole("complementary", { name: "Morning triage" });
		expect(within(details).getByText("Review the board")).toBeInTheDocument();
		expect(within(details).getByText("UTC")).toBeInTheDocument();
		expect(within(details).getByText("Demo · Codex")).toBeInTheDocument();
		await userEvent.click(within(details).getByRole("switch", { name: "Disable Morning triage" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "active", body: { enabled: false } });
		expect(within(details).getByRole("alert")).toHaveTextContent("Could not pause");
		await userEvent.click(within(details).getByRole("button", { name: "Close" }));
		expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
		expect(screen.getByRole("alert")).toHaveTextContent("Could not pause");
		expect(row).toHaveFocus();
	});

	it("moves focus into the details when a narrow window hides the list", async () => {
		mocks.automations = [{ id: "active", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true }];
		const realStyle = window.getComputedStyle;
		const style = vi.spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) => {
			const computed = realStyle(element, pseudo);
			if (element.classList.contains("@max-3xl/automations:hidden")) Object.defineProperty(computed, "display", { value: "none" });
			return computed;
		});
		try {
			renderView();
			await userEvent.click(automationRow("Morning triage"));
			expect(within(screen.getByRole("complementary", { name: "Morning triage" })).getByRole("button", { name: "Close" })).toHaveFocus();
		} finally {
			style.mockRestore();
		}
	});

	it("does not reopen details for an automation a filter hid", async () => {
		const base = { projectId: "demo", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC" };
		mocks.automations = [{ ...base, id: "active", displayName: "Friday review", enabled: true }, { ...base, id: "paused", displayName: "Paused review", enabled: false }];
		renderView();
		await userEvent.click(automationRow("Friday review"));
		const status = screen.getByRole("group", { name: "Status" });
		await userEvent.click(within(status).getByRole("button", { name: "Paused 1" }));
		expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
		await userEvent.click(within(status).getByRole("button", { name: "All 2" }));
		expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
	});

	it("marks a failed latest run in the list and lists runs with durations in the details", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Daily triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=15;BYSECOND=0", timezone: "UTC", enabled: true, latestRun: { id: "r2", status: "failed", scheduledFor: "2026-11-13T09:15:00Z", finishedAt: "2026-11-13T09:16:00Z", errorMessage: "agent crashed" } }];
		const run = { automationId: "a1", attemptCount: 1, createdAt: "2026-11-13T09:15:00Z", updatedAt: "2026-11-14T09:20:00Z" };
		mocks.runs = [
			{ ...run, id: "r3", status: "completed", scheduledFor: "2026-11-14T09:15:00Z", startedAt: "2026-11-14T09:15:00Z", finishedAt: "2026-11-14T09:19:05Z", sessionId: "s3" },
			{ ...run, id: "r2", status: "failed", scheduledFor: "2026-11-13T09:15:00Z", finishedAt: "2026-11-13T09:16:00Z", errorMessage: "agent crashed" },
		];
		renderView();
		expect(within(screen.getByRole("article")).getByText(/^Failed /)).toBeInTheDocument();
		await openDetails(user, "Daily triage");
		const details = screen.getByRole("complementary", { name: "Daily triage" });
		expect(within(details).getByText("4m 5s")).toBeInTheDocument();
		// The row says only Failed; the error waits behind it for a hover or focus.
		const failure = within(details).getByRole("button", { name: "Failed: agent crashed" });
		await user.hover(failure);
		expect(await screen.findByRole("tooltip")).toHaveTextContent("agent crashed");
		expect(within(details).getAllByRole("button", { name: "Open session" })).toHaveLength(1);
	});

	it("shows five runs at first and five more on each Show more", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Minutely check", prompt: "Check", kind: "worker", harness: "codex", rrule: "FREQ=MINUTELY", timezone: "UTC", enabled: true }];
		mocks.runs = Array.from({ length: 7 }, (_, index) => ({
			automationId: "a1", attemptCount: 1, createdAt: "2026-11-13T09:00:00Z", updatedAt: "2026-11-13T09:00:00Z",
			id: `r${index}`, status: "completed", scheduledFor: `2026-11-13T09:0${index}:00Z`, startedAt: `2026-11-13T09:0${index}:00Z`, finishedAt: `2026-11-13T09:0${index}:30Z`,
		}));
		renderView();
		await openDetails(user, "Minutely check");
		const details = screen.getByRole("complementary", { name: "Minutely check" });
		expect(within(details).getAllByRole("listitem")).toHaveLength(5);
		await user.click(within(details).getByRole("button", { name: "Show more" }));
		expect(within(details).getAllByRole("listitem")).toHaveLength(7);
		expect(within(details).queryByRole("button", { name: "Show more" })).not.toBeInTheDocument();
	});

	it("says under the buttons that the last run could not be closed, once an ordinary close would be over", async () => {
		const now = new Date("2026-12-24T09:30:00Z");
		vi.useFakeTimers({ shouldAdvanceTime: true });
		vi.setSystemTime(now);
		try {
			const running = { id: "run", status: "running", scheduledFor: "2026-12-24T09:00:00Z", sessionId: "worker-7" };
			const endedAgo = (seconds: number) => ({ ...running, closingSince: new Date(now.getTime() - seconds * 1000).toISOString() });
			const base = { projectId: "demo", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true };
			mocks.automations = [
				{ ...base, id: "closing", displayName: "Closing triage", activeRun: endedAgo(10) },
				{ ...base, id: "working", displayName: "Working triage", activeRun: running },
				{ ...base, id: "called", displayName: "Called triage", trigger: "call", activeRun: endedAgo(600) },
			];
			const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
			renderView();
			const open = async (name: string) => { await openDetails(user, name); return screen.getByRole("complementary", { name }); };
			for (const name of ["Working triage", "Called triage"]) {
				const details = await open(name);
				await act(async () => { vi.advanceTimersByTime(1000); });
				expect(within(details).queryByText(/could not be closed/)).not.toBeInTheDocument();
			}
			vi.setSystemTime(now);
			const details = await open("Closing triage");
			await act(async () => { vi.advanceTimersByTime(15_000); });
			expect(within(details).queryByText(/could not be closed/)).not.toBeInTheDocument();
			await act(async () => { vi.advanceTimersByTime(6_000); });
			expect(within(details).getByText("The last run could not be closed. If this stays, restart this computer, then run it again.")).toBeInTheDocument();
			const runNow = within(details).getByRole("button", { name: "Run Closing triage now" });
			expect(runNow).toBeDisabled();
			const wrapper = runNow.closest<HTMLElement>("[data-slot=tooltip-trigger]")!;
			await user.hover(wrapper);
			await act(async () => { vi.advanceTimersByTime(1000); });
			// The line says it already, so no tooltip covers it.
			expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
			expect(wrapper).toHaveAccessibleDescription("The last run could not be closed. If this stays, restart this computer, then run it again.");
		} finally {
			vi.useRealTimers();
		}
	});

	it("swaps Run now's open tooltip for the line under the buttons and keeps the focus there", async () => {
		const now = new Date("2026-12-24T09:30:00Z");
		vi.useFakeTimers({ shouldAdvanceTime: true });
		vi.setSystemTime(now);
		try {
			const activeRun = { id: "run", status: "running", scheduledFor: "2026-12-24T09:00:00Z", closingSince: new Date(now.getTime() - 10_000).toISOString() };
			mocks.automations = [{ id: "closing", projectId: "demo", displayName: "Closing triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true, activeRun }];
			const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
			renderView();
			await openDetails(user, "Closing triage");
			const details = screen.getByRole("complementary", { name: "Closing triage" });
			within(details).getByRole("button", { name: "Close" }).focus();
			await user.tab();
			const wrapper = within(details).getByRole("button", { name: "Run Closing triage now" }).closest<HTMLElement>("[data-slot=tooltip-trigger]")!;
			expect(wrapper).toHaveFocus();
			expect(screen.getByRole("tooltip")).toHaveTextContent("Already running");
			expect(wrapper).toHaveAccessibleDescription("Already running");

			await act(async () => { vi.advanceTimersByTime(21_000); });
			expect(within(details).getByText(/^The last run could not be closed\./)).toBeInTheDocument();
			expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
			expect(wrapper).toHaveFocus();
			expect(wrapper).toHaveAccessibleDescription("The last run could not be closed. If this stays, restart this computer, then run it again.");
		} finally {
			vi.useRealTimers();
		}
	});

	it("names the run a due occurrence waits behind and opens its session", async () => {
		const base = { projectId: "demo", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY", timezone: "UTC", latestRun: { id: "today", status: "pending", scheduledFor: "2026-11-08T09:00:00Z" } };
		const activeRun = { id: "yesterday", status: "running", scheduledFor: "2026-11-07T09:00:00Z", sessionId: "worker-7" };
		mocks.automations = [
			{ ...base, id: "blocked", displayName: "Blocked triage", enabled: true, activeRun },
			{ ...base, id: "paused", displayName: "Paused triage", enabled: false, activeRun },
			{ ...base, id: "running", displayName: "Running triage", enabled: true, latestRun: activeRun, activeRun },
			// The latest run was read as pending just before it started, so it is also the active one.
			{ ...base, id: "started", displayName: "Started triage", enabled: true, activeRun: { ...base.latestRun, status: "running", sessionId: "worker-8" } },
		];
		const user = userEvent.setup();
		renderView();
		const scheduledFor = new Intl.DateTimeFormat("en", { dateStyle: "medium", timeStyle: "short" }).format(new Date(activeRun.scheduledFor));
		await openDetails(user, "Paused triage");
		expect(within(screen.getByRole("complementary", { name: "Paused triage" })).queryByText(/Waiting for/)).not.toBeInTheDocument();
		await openDetails(user, "Running triage");
		expect(within(screen.getByRole("complementary", { name: "Running triage" })).queryByText(/Waiting for/)).not.toBeInTheDocument();
		await openDetails(user, "Started triage");
		expect(within(screen.getByRole("complementary", { name: "Started triage" })).queryByText(/Waiting for/)).not.toBeInTheDocument();
		await openDetails(user, "Blocked triage");
		const details = screen.getByRole("complementary", { name: "Blocked triage" });
		expect(within(details).getByText(`Waiting for the ${scheduledFor} run to finish`)).toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Open session" }));
		expect(mocks.navigate).toHaveBeenCalledWith({ to: "/sessions/$sessionId", params: { sessionId: "worker-7" } });
	});

	it("runs a paused automation now from its details and marks Run now runs", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: false, trigger: "schedule" }];
		const run = { automationId: "a1", attemptCount: 1, createdAt: "2026-11-13T09:15:00Z", updatedAt: "2026-11-14T09:20:00Z" };
		mocks.runs = [
			{ ...run, id: "r2", status: "completed", scheduledFor: "2026-11-14T10:02:00Z", startedAt: "2026-11-14T10:02:00Z", finishedAt: "2026-11-14T10:03:00Z", manual: true },
			{ ...run, id: "r1", status: "completed", scheduledFor: "2026-11-13T09:30:00Z", startedAt: "2026-11-13T09:30:00Z", finishedAt: "2026-11-13T09:31:00Z" },
		];
		mocks.runLocal.mockRejectedValueOnce(new TypeError("Failed to fetch"));
		renderView();
		await openDetails(user, "Morning triage");
		const details = screen.getByRole("complementary", { name: "Morning triage" });
		expect(within(details).getAllByText("Run now")).toHaveLength(2);
		const runNow = within(details).getByRole("button", { name: "Run Morning triage now" });
		await user.click(runNow);
		expect(mocks.runLocal).toHaveBeenCalledWith("a1");
		expect(within(details).getByRole("alert")).toHaveTextContent("Failed to fetch");
		expect(runNow).toBeEnabled();
		await user.click(runNow);
		expect(mocks.runLocal).toHaveBeenCalledTimes(2);
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	// The press that finds the close refused, and one made while the run is still closing.
	it.each(["AGENT_STOP_UNCONFIRMED", "AUTOMATION_RUN_IN_PROGRESS"])("shows the daemon's own words when Run now cannot close the last run (%s)", async (code) => {
		const user = userEvent.setup();
		const sentence = "The last run could not be closed, so a new one was not started. Try again in a moment. If it keeps failing, restart this computer, then run it again.";
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "orchestrator", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, trigger: "schedule" }];
		mocks.runs = [];
		// What useRunAutomation throws for the daemon's 409.
		mocks.runLocal.mockRejectedValueOnce(apiErrorException({ error: "conflict", code, message: sentence, details: { lastRunNotClosed: true } }));
		renderView();
		await openDetails(user, "Morning triage");
		await user.click(screen.getByRole("button", { name: "Run Morning triage now" }));
		expect(within(screen.getByRole("complementary", { name: "Morning triage" })).getByRole("alert").textContent).toBe(sentence);
		expect(screen.getByRole("button", { name: "Run Morning triage now" })).toBeDisabled();
	});

	it("keeps one automation's failure out of another's details", async () => {
		const user = userEvent.setup();
		const base = { projectId: "demo", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true, trigger: "schedule" };
		mocks.automations = [{ ...base, id: "a1", displayName: "Morning triage" }, { ...base, id: "a2", displayName: "Night triage" }];
		mocks.runs = [];
		let fail!: (error: Error) => void;
		mocks.runLocal.mockReturnValueOnce(new Promise((_, reject) => { fail = reject; }));
		renderView();
		await openDetails(user, "Morning triage");
		await user.click(screen.getByRole("button", { name: "Run Morning triage now" }));
		// The answer arrives after another automation's details have taken the pane.
		await openDetails(user, "Night triage");
		await act(async () => fail(new Error("Refused")));
		const other = screen.getByRole("complementary", { name: "Night triage" });
		expect(within(other).queryByRole("alert")).not.toBeInTheDocument();
		expect(screen.getByRole("alert")).toHaveTextContent("Refused");
		// Back on the one that failed, its details say so again.
		await openDetails(user, "Morning triage");
		expect(within(screen.getByRole("complementary", { name: "Morning triage" })).getByRole("alert")).toHaveTextContent("Refused");
	});

	it("holds Run now while a run is open and offers none for a when-called automation", async () => {
		const user = userEvent.setup();
		const base = { projectId: "demo", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=30;BYSECOND=0", timezone: "UTC", enabled: true };
		const waiting = { id: "r1", status: "pending", scheduledFor: "2026-11-14T09:30:00Z" };
		mocks.automations = [
			{ ...base, id: "a1", displayName: "Morning triage", trigger: "schedule", latestRun: waiting },
			{ ...base, id: "a2", displayName: "Issue triage", trigger: "call", hookKey: "hook-1" },
			{ ...base, id: "a3", displayName: "Night triage", trigger: "schedule", enabled: false, latestRun: waiting },
		];
		renderView();
		await openDetails(user, "Morning triage");
		expect(within(screen.getByRole("complementary", { name: "Morning triage" })).getByRole("button", { name: "Run Morning triage now" })).toBeDisabled();
		await openDetails(user, "Night triage");
		expect(within(screen.getByRole("complementary", { name: "Night triage" })).getByRole("button", { name: "Run Night triage now" })).toBeEnabled();
		await openDetails(user, "Issue triage");
		expect(within(screen.getByRole("complementary", { name: "Issue triage" })).queryByRole("button", { name: "Run Issue triage now" })).not.toBeInTheDocument();
	});

	it("surfaces run-history fetch failures instead of an empty list", async () => {
		mocks.automations = [{ id: "automation-1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY", timezone: "UTC", enabled: true, nextRunAt: "2026-08-27T09:00:00Z", createdAt: "2026-08-26T09:00:00Z", updatedAt: "2026-08-26T09:00:00Z" }];
		mocks.runsError = new Error("daemon unavailable");
		renderView();
		await openDetails(userEvent, "Morning triage");
		expect(screen.getByRole("alert")).toHaveTextContent("daemon unavailable");
	});
});

describe("automation starters", () => {
	beforeEach(() => { mocks.automations = []; mocks.create.mockReset(); mocks.update.mockReset(); mocks.capture.mockReset(); });
	it.each([
		["PR review inbox", 0], ["Daily issue triage", 1], ["Weekly release notes", 2],
	] as const)("prefills %s and saves only the edited form", async (label, index) => {
		const user = userEvent.setup();
		renderView();
		await user.click(screen.getByRole("button", { name: label }));
		const dialog = screen.getByRole("dialog");
		expect(mocks.create).not.toHaveBeenCalled();
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue(label);
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveValue(AUTOMATION_TEMPLATES[index].prompt);
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await choose(user, dialog, "Model", /^Capable/);
		await choose(user, dialog, "Effort", "Low");
		fireEvent.change(within(dialog).getByRole("textbox", { name: "Prompt" }), { target: { value: "My revised instructions" } });
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({
			templateId: AUTOMATION_TEMPLATES[index].id, useCase: AUTOMATION_TEMPLATES[index].useCase,
			prompt: "My revised instructions", rrule: AUTOMATION_TEMPLATES[index].rrule,
			model: "capable", effort: "low",
		}));
	});

	it("creates a custom automation without asking for a purpose", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog");
		expect(within(dialog).queryByRole("combobox", { name: "Start from" })).not.toBeInTheDocument();
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveValue("");
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		fireEvent.change(within(dialog).getByRole("textbox", { name: "Name" }), { target: { value: "Custom" } });
		fireEvent.change(within(dialog).getByRole("textbox", { name: "Prompt" }), { target: { value: "My task" } });
		expect(within(dialog).queryByText(/purpose|more options/i)).not.toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ templateId: "custom", useCase: "unknown" }));
	});

	it("edits a starter without changing its stored classification or anchored schedule", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "starter", projectId: "demo", displayName: "Review inbox", prompt: "My edited review prompt", kind: "worker", harness: "codex", templateId: "daily_pr_review_v1", useCase: "pr_review", rrule: "DTSTART;TZID=UTC:20261015T080000\nRRULE:FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: "2026-10-16T09:00:00Z", createdAt: "2026-10-15T08:00:00Z", updatedAt: "2026-10-15T08:00:00Z" }];
		renderView();
		await openDetails(user, "Review inbox");
		await user.click(screen.getByRole("button", { name: "Edit Review inbox" }));
		const dialog = screen.getByRole("dialog");
		expect(within(dialog).queryByRole("combobox", { name: "Start from" })).not.toBeInTheDocument();
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toHaveTextContent("Weekdays (Mon–Fri)");
		expect(within(dialog).queryByText(/purpose|more options/i)).not.toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		expect(mocks.update).toHaveBeenCalledExactlyOnceWith({ id: "starter", body: { displayName: "Review inbox", prompt: "My edited review prompt" } });
	});

	it("can cancel a starter, choose another, then reopen a blank custom form", async () => {
		const user = userEvent.setup();
		renderView();
		await user.click(screen.getByRole("button", { name: "PR review inbox" }));
		let dialog = screen.getByRole("dialog");
		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await user.click(screen.getByRole("button", { name: "Daily issue triage" }));
		dialog = screen.getByRole("dialog");
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("Daily issue triage");
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveValue(AUTOMATION_TEMPLATES[1].prompt);
		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await openBlankCreate(user);
		dialog = screen.getByRole("dialog");
		expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("");
		expect(within(dialog).getByRole("textbox", { name: "Prompt" })).toHaveValue("");
		expect(mocks.create).not.toHaveBeenCalled();
	});

	it("searches saved automations by name and project", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ id: "a1", projectId: "demo", displayName: "Morning triage", prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0", timezone: "UTC", enabled: true, createdAt: "2026-10-15T08:00:00Z", updatedAt: "2026-10-15T08:00:00Z" }];
		renderView();
		await user.click(screen.getByRole("button", { name: "Search automations" }));
		const search = screen.getByRole("searchbox", { name: "Search automations" });
		await user.type(search, "missing");
		expect(screen.queryByText("Morning triage")).not.toBeInTheDocument();
		expect(screen.getByText("No automations match")).toBeInTheDocument();
		await user.clear(search);
		await user.type(search, "DEMO");
		expect(screen.getByText("Morning triage")).toBeInTheDocument();
	});

	it("sends a long prompt as written", async () => {
		const user = userEvent.setup();
		renderView();
		await user.click(screen.getByRole("button", { name: "PR review inbox" }));
		const dialog = screen.getByRole("dialog");
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		const prompt = "界".repeat(20000);
		fireEvent.change(within(dialog).getByRole("textbox", { name: "Prompt" }), { target: { value: prompt } });
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ prompt }));
	});
});

describe("AO Cloud automations", () => {
	const cloudAutomation = {
		id: "c1", projectId: "cloud-1", displayName: "Nightly debt", prompt: "List the top 10 debt items.", harness: "codex", mode: "trusted",
		rrule: "FREQ=DAILY;BYHOUR=7;BYMINUTE=0;BYSECOND=0", timezone: "UTC", enabled: true, nextRunAt: "2026-11-15T07:00:00Z", maxRuntimeMinutes: 60,
		deleteSessionOnComplete: false, branch: "ao/automation-c1", runAs: { userId: "u2", displayName: "Priya" }, consecutiveFailures: 0, subscribed: false, canEdit: false,
		createdAt: "2026-11-14T00:00:00Z", updatedAt: "2026-11-14T00:00:00Z",
		latestRun: { id: "r1", automationId: "c1", scheduledFor: "2026-11-14T07:00:00Z", trigger: "schedule", status: "skipped", attemptCount: 1, errorCode: "SANDBOX_QUOTA_EXCEEDED", errorMessage: "full", createdAt: "2026-11-14T07:00:00Z" },
	};
	const settled = { ...cloudAutomation.latestRun, status: "completed", errorCode: undefined, errorMessage: undefined };
	type User = ReturnType<typeof userEvent.setup>;
	beforeEach(() => {
		mocks.workspaces = [{ id: "demo", name: "Demo" }, { id: "cloud-1", name: "Cloud app", kind: "cloud", cloudOrgId: "org-1" }];
		mocks.automations = []; mocks.runs = []; mocks.runsError = null; mocks.defaultWorker = "codex"; mocks.defaultsLoaded = true; mocks.fallbackAmp = false;
		mocks.create.mockReset(); mocks.update.mockReset(); mocks.capture.mockReset();
	});

	/** Picks Runs on: AO Cloud in an open create form. */
	async function runOnCloud(user: User, dialog: HTMLElement) {
		await user.click(within(dialog).getByRole("combobox", { name: "Runs on" }));
		await user.click(await screen.findByRole("option", { name: "Cloud" }));
	}

	/** Picks a project from the form's project picker. */
	async function chooseProject(user: User, dialog: HTMLElement, name: string) {
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(await screen.findByRole("menuitem", { name }));
	}

	/** Types a daily or weekly time, as digits, into the form's Time field. */
	async function setTime(user: User, dialog: HTMLElement, digits: string) {
		const time = within(dialog).getByLabelText("Time");
		await user.clear(time);
		await user.type(time, digits);
	}

	/** Opens a cloud automation's details beside the list. */
	async function openCloudDetails(user: User, name: string) {
		await openDetails(user, name);
		return screen.getByRole("complementary", { name });
	}

	/** Fills and creates a cloud automation in an open create form, Runs on: AO Cloud already picked. */
	async function fillCloudForm(user: User, dialog: HTMLElement, project: string, name: string, prompt: string) {
		await chooseProject(user, dialog, project);
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), name);
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), prompt);
		await setTime(user, dialog, "0700");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
	}

	it("offers no Runs on choice without the automations feature", async () => {
		const user = userEvent.setup();
		renderView();
		await openBlankCreate(user);
		expect(within(screen.getByRole("dialog")).queryByRole("combobox", { name: "Runs on" })).not.toBeInTheDocument();
	});

	it("names the local choice for any desktop platform, not only a Mac", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		renderView();
		await openBlankCreate(user);
		const runsOn = within(screen.getByRole("dialog")).getByRole("combobox", { name: "Runs on" });
		expect(runsOn).toHaveTextContent("This computer");
		await user.click(runsOn);
		expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["This computer", "Cloud"]);
	});

	it("creates a cloud automation in a cloud project with its rule and timezone", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		expect(within(dialog).getByText("Runs in the cloud with your agent account, whether or not this computer is on. Everyone in your workspace can see it.")).toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		// Only the organization's cloud projects run in AO Cloud: no local project, and no Sessions (the Scratchpad is this computer's).
		expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Cloud app"]);
		await user.click(screen.getByRole("menuitem", { name: "Cloud app" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Nightly debt");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "List the top 10 debt items.");
		await setTime(user, dialog, "0700");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		expect(mocks.create).not.toHaveBeenCalled();
		expect(mocks.createCloud.mock.calls[0][0]).toMatchObject({
			projectId: "cloud-1", displayName: "Nightly debt", prompt: "List the top 10 debt items.", harness: "claude-code",
			rrule: "FREQ=DAILY;BYHOUR=7;BYMINUTE=0;BYSECOND=0", timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
			deleteSessionOnComplete: true,
		});
	});

	it("offers When called for a Cloud project only when the offering lists automations.call", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const view = renderView();
		await openBlankCreate(user);
		await runOnCloud(user, screen.getByRole("dialog", { name: "New automation" }));
		await user.click(within(screen.getByRole("dialog")).getByRole("combobox", { name: "Schedule" }));
		expect(screen.queryByRole("option", { name: "When called" })).not.toBeInTheDocument();

		view.unmount();
		mocks.cloudCalls = true;
		renderView();
		await openBlankCreate(user);
		await runOnCloud(user, screen.getByRole("dialog", { name: "New automation" }));
		await user.click(within(screen.getByRole("dialog")).getByRole("combobox", { name: "Schedule" }));
		expect(screen.getByRole("option", { name: "When called" })).toBeInTheDocument();
	});

	it.each(["account", "organization"])("discards a signed Cloud creation draft on %s change", async (change) => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCalls = true;
		const view = renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog");
		await runOnCloud(user, dialog);
		await chooseProject(user, dialog, "Cloud app");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "When called" }));
		await user.type(within(dialog).getByLabelText("Secret"), "draft-value");
		if (change === "account") mocks.cloudAccountId = "account-2";
		else mocks.cloudOrgId = "org-2";
		view.rerender(<AutomationsView />);
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await openBlankCreate(user);
		const fresh = screen.getByRole("dialog");
		await runOnCloud(user, fresh);
		expect(within(fresh).getByRole("button", { name: /^Project:/ })).toHaveTextContent("Select a project");
		await user.click(within(fresh).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "When called" }));
		expect(within(fresh).getByLabelText("Secret")).toHaveValue("");
	});

	it("keeps a newer draft open when an earlier Cloud create finishes", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		let finish!: () => void;
		const pending = new Promise<void>((resolve) => { finish = resolve; });
		mocks.createCloud.mockReturnValueOnce(pending);
		const view = renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog");
		await runOnCloud(user, dialog);
		await fillCloudForm(user, dialog, "Cloud app", "First", "Check issues");
		expect(mocks.createCloud).toHaveBeenCalledOnce();

		mocks.cloudAccountId = "account-2";
		view.rerender(<AutomationsView />);
		await openBlankCreate(user);
		await user.type(screen.getByRole("textbox", { name: "Name" }), "Second");
		await act(async () => { finish(); await pending; });
		expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Second");
	});

	it("preserves a local draft when the Cloud account changes", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const view = renderView();
		await openBlankCreate(user);
		await user.type(screen.getByRole("textbox", { name: "Name" }), "Local");
		mocks.cloudAccountId = "account-2";
		view.rerender(<AutomationsView />);
		expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Local");
	});

	it("creates a called Cloud automation with hook fields and no schedule", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCalls = true;
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await chooseProject(user, dialog, "Cloud app");
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Sentry fix");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Fix the new issue");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "When called" }));
		expect(within(dialog).queryByLabelText("Time")).not.toBeInTheDocument();
		expect(within(dialog).queryByRole("combobox", { name: "Each run" })).not.toBeInTheDocument();
		expect(within(dialog).getByText("Shown after you create it.")).toBeInTheDocument();
		await user.type(within(dialog).getByLabelText("Signature header"), "Sentry-Hook-Signature");
		await user.type(within(dialog).getByLabelText("Secret"), "s3cret");
		await user.click(within(dialog).getByLabelText("Filters"));
		await user.paste("headers.Sentry-Hook-Resource=event_alert");
		await user.click(within(dialog).getByLabelText("Dedupe key"));
		await user.paste("{{body.data.event.issue_id}}");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));

		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		const body = mocks.createCloud.mock.calls[0][0];
		expect(body).toMatchObject({
			projectId: "cloud-1", trigger: "call", hookSecret: "s3cret", hookSignatureHeader: "Sentry-Hook-Signature",
			hookFilters: ["headers.Sentry-Hook-Resource=event_alert"], hookDedupeKey: "{{body.data.event.issue_id}}",
			timezone: Intl.DateTimeFormat().resolvedOptions().timeZone, deleteSessionOnComplete: false,
		});
		expect(body).not.toHaveProperty("rrule");
	});

	it("shows a called Cloud automation's address and no Run now", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCalls = true;
		const hookUrl = "https://cloud.example.com/api/cloud/v1/hooks/hk_c1";
		mocks.cloudAutomations = [{ ...cloudAutomation, trigger: "call", rrule: "", nextRunAt: undefined, hookUrl, canEdit: true, runAs: { userId: "u1", displayName: "Me" }, latestRun: settled }];
		renderView();
		expect(automationRow("Nightly debt")).toHaveTextContent("When called");
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("When called")).toBeInTheDocument();
		expect(within(details).getByText(hookUrl)).toBeInTheDocument();
		expect(within(details).getByRole("button", { name: "Copy address" })).toBeInTheDocument();
		expect(within(details).queryByRole("button", { name: "Run Nightly debt now" })).not.toBeInTheDocument();
		expect(within(details).queryByText("Each run")).not.toBeInTheDocument();
		expect(within(details).queryByText(/^Branch/)).not.toBeInTheDocument();
	});

	it("closes the Cloud hook editor when the signed-in account changes", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCalls = true;
		const hookUrl = "https://cloud.example.com/api/cloud/v1/hooks/example";
		const called = { ...cloudAutomation, trigger: "call", rrule: "", nextRunAt: undefined, latestRun: settled };
		mocks.cloudAutomations = [{ ...called, canEdit: true, hookUrl }];
		const view = renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		expect(within(screen.getByRole("dialog")).getByText(hookUrl)).toBeInTheDocument();
		mocks.cloudAccountId = "account-2";
		mocks.cloudAutomations = [called];
		view.rerender(<AutomationsView />);
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(screen.queryByText(hookUrl)).not.toBeInTheDocument();
	});

	it.each([
		["overlapping calls", ["completed", "pending", "running"], "Running"],
		["a waiting call", ["pending"], "Pending"],
	] as const)("summarizes %s from the Cloud run history", async (_, statuses, label) => {
		mocks.cloudAvailable = true;
		mocks.cloudRuns = statuses.map((status, id) => ({ ...settled, id: String(id), trigger: "call", status }));
		mocks.cloudAutomations = [{ ...cloudAutomation, trigger: "call", rrule: "", nextRunAt: undefined, latestRun: mocks.cloudRuns[0] }];
		renderView();
		const details = await openCloudDetails(userEvent.setup(), "Nightly debt");
		expect(within(details).getAllByText(label)).toHaveLength(2);
		if (label === "Pending") expect(within(details).queryByText("Running")).not.toBeInTheDocument();
	});

	it("shows a new active call missing from cached history until history records its completion", async () => {
		mocks.cloudAvailable = true;
		const latestRun = { ...settled, id: "new", trigger: "call", status: "running" };
		mocks.cloudRuns = [{ ...settled, trigger: "call" }];
		mocks.cloudAutomations = [{ ...cloudAutomation, trigger: "call", rrule: "", nextRunAt: undefined, latestRun }];
		const view = renderView();
		const details = await openCloudDetails(userEvent.setup(), "Nightly debt");
		expect(within(details).getByText("Running")).toBeInTheDocument();

		mocks.cloudRuns = [{ ...latestRun, status: "completed" }, ...mocks.cloudRuns];
		view.rerender(<AutomationsView />);
		expect(within(details).queryByText("Running")).not.toBeInTheDocument();
	});

	it("keeps a newer edit open when a previous account's save finishes", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, latestRun: settled }];
		let finish!: () => void;
		const pending = new Promise<void>((resolve) => { finish = resolve; });
		mocks.updateCloud.mockReturnValueOnce(pending);
		const view = renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		await user.type(screen.getByRole("textbox", { name: "Name" }), " first");
		await user.click(screen.getByRole("button", { name: "Save changes" }));
		expect(mocks.updateCloud).toHaveBeenCalledOnce();

		mocks.cloudAccountId = "account-2";
		view.rerender(<AutomationsView />);
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		await user.type(screen.getByRole("textbox", { name: "Name" }), " second");
		await act(async () => { finish(); await pending; });
		expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Nightly debt second");
	});

	it("edits a called Cloud automation's hook fields, sending only what changed", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCalls = true;
		mocks.updateCloud.mockResolvedValue({});
		mocks.cloudAutomations = [{
			...cloudAutomation, trigger: "call", rrule: "", nextRunAt: undefined, hookUrl: "https://cloud.example.com/api/cloud/v1/hooks/hk_c1",
			hookSecretSet: true, hookSignatureHeader: "Sentry-Hook-Signature", hookFilters: ["headers.Sentry-Hook-Resource=event_alert"], hookDedupeKey: "{{body.data.event.issue_id}}",
			canEdit: true, runAs: { userId: "u1", displayName: "Me" }, latestRun: settled,
		}];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("combobox", { name: "Schedule" })).toHaveTextContent("When called");
		expect(within(dialog).getByText("https://cloud.example.com/api/cloud/v1/hooks/hk_c1")).toBeInTheDocument();
		expect(within(dialog).getByLabelText("Secret")).toHaveAttribute("placeholder", "Saved secret kept");
		await user.click(within(dialog).getByLabelText("Filters"));
		await user.paste("\nbody.level=error");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalled());
		expect(mocks.updateCloud.mock.calls[0][0]).toEqual({ id: "c1", body: { hookFilters: ["headers.Sentry-Hook-Resource=event_alert", "body.level=error"] } });
	});

	it("offers Sessions and local projects on This computer only, and forgets the project when Runs on changes", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.workspaces = [{ id: "demo", name: "Demo" }, { id: "__standalone__", name: "Sessions", kind: "standalone" }, { id: "cloud-1", name: "Cloud app", kind: "cloud", cloudOrgId: "org-1" }];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Sessions", "Demo"]);
		await user.click(screen.getByRole("menuitem", { name: "Sessions" }));
		await runOnCloud(user, dialog);
		// A Sessions automation runs on this computer: AO Cloud needs one of its projects.
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toHaveTextContent("Select a project");
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Cloud app"]);
		await user.click(screen.getByRole("menuitem", { name: "Cloud app" }));
		await user.click(within(dialog).getByRole("combobox", { name: "Runs on" }));
		await user.click(await screen.findByRole("option", { name: "This computer" }));
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toHaveTextContent("Select a project");
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Sessions", "Demo"]);
	});

	it("runs a standalone project (no repository) in AO Cloud, but not a standalone agent", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.createCloud.mockResolvedValue({});
		// A standalone project has no repositories; a standalone agent's project is the Scratchpad's.
		mocks.workspaces = [
			{ id: "demo", name: "Demo" },
			{ id: "cloud-blank", name: "Blank project", kind: "cloud", cloudOrgId: "org-1", workspaceRepos: [] },
			{ id: "cloud-agent", name: "My agent", kind: "cloud", cloudOrgId: "org-1", standaloneAgent: true },
		];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		expect(screen.queryByRole("menuitem", { name: "My agent" })).not.toBeInTheDocument();
		await user.click(screen.getByRole("menuitem", { name: "Blank project" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Scratch notes");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Summarize yesterday.");
		await setTime(user, dialog, "0700");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		expect(mocks.createCloud.mock.calls[0][0]).toMatchObject({ projectId: "cloud-blank" });
		// Nothing about a repository or a GitHub token: it has none.
		expect(screen.queryByText(/GitHub/)).toBeNull();
	});

	it("shows an automation whose project was deleted as turned off and deletable, and says why a change or Run now is refused", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudProjectsLoaded = true;
		const deletedReason = "Turned off: its project was deleted. Delete the automation, or move its prompt to another project.";
		const refusal = () => new CloudCpError("This automation's project was deleted.", { status: 409, code: "AUTOMATION_PROJECT_DELETED" });
		mocks.cloudAutomations = [{
			...cloudAutomation, projectId: "cloud-gone", enabled: false, nextRunAt: undefined, disabledReason: deletedReason,
			canEdit: true, runAs: { userId: "u1", displayName: "Me" }, latestRun: settled,
		}];
		renderView();
		// The project is gone from the list: it reads as not found, not as an id.
		const row = automationRow("Nightly debt");
		expect(within(row).getByText("Project not found")).toBeInTheDocument();
		expect(within(row).queryByText("cloud-gone")).toBeNull();
		expect(within(row).getByText("Paused")).toBeInTheDocument();
		let details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText(deletedReason)).toBeInTheDocument();
		expect(within(details).getByRole("switch", { name: "Enable Nightly debt" })).not.toBeChecked();

		// Run now and turning it on are refused, with what to do.
		const message = "This automation's project was deleted, so it can't run or change. Delete the automation.";
		mocks.runNow.mockRejectedValue(refusal());
		await user.click(within(details).getByRole("button", { name: "Run Nightly debt now" }));
		expect(await within(details).findByText(message)).toHaveAttribute("role", "alert");
		mocks.updateCloud.mockRejectedValue(refusal());
		await user.click(within(details).getByRole("switch", { name: "Enable Nightly debt" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { enabled: true } }));
		expect(await within(details).findByText(message)).toHaveAttribute("role", "alert");

		// An edit's save shows it on the form.
		mocks.updateCloudError = refusal();
		cleanup();
		renderView();
		details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toHaveTextContent("Project not found");
		expect(within(dialog).getByRole("alert")).toHaveTextContent(message);
		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

		// Delete still works.
		await user.click(within(details).getByRole("button", { name: "Delete Nightly debt" }));
		await user.click(await screen.findByRole("button", { name: "Delete automation" }));
		expect(mocks.removeCloud).toHaveBeenCalledWith("c1", expect.anything());
	});

	it("starts each Cloud run fresh by default, shows the stored choice, and saves it as deleting the session", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		let dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		expect(within(dialog).getByRole("combobox", { name: "Each run" })).toHaveTextContent("Starts fresh");
		expect(within(dialog).getByText("A new session with only the prompt.")).toBeInTheDocument();
		await fillCloudForm(user, dialog, "Cloud app", "Nightly debt", "List the top 10 debt items.");
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		expect(mocks.createCloud.mock.calls[0][0]).toMatchObject({ deleteSessionOnComplete: true });
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockResolvedValue({});
		cleanup();
		renderView();
		let details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("Continues the last run")).toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("combobox", { name: "Each run" })).toHaveTextContent("Continues the last run");
		await user.click(within(dialog).getByRole("combobox", { name: "Each run" }));
		await user.click(screen.getByRole("option", { name: "Starts fresh" }));
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { deleteSessionOnComplete: true } });

		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, deleteSessionOnComplete: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockClear();
		cleanup();
		renderView();
		details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("Starts fresh")).toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await user.click(within(dialog).getByRole("combobox", { name: "Each run" }));
		await user.click(screen.getByRole("option", { name: "Continues the last run" }));
		expect(within(dialog).getByText("The prompt goes into the previous run's chat, so it remembers what it found and what you told it.")).toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { deleteSessionOnComplete: false } });
	});

	it("names the agent to log in to when saving is refused for its missing login", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		// The save's preflight refused the credential of the harness it sent.
		mocks.createCloudError = new CloudCpError("Connect and validate your Claude Code credential first: the automation runs with it.", { status: 422, code: "agent_provider_required" });
		mocks.createCloudVariables = { harness: "claude-code" };
		renderView();
		await openBlankCreate(user);
		expect(within(screen.getByRole("dialog")).getByText("Log in to Claude Code in Orchestrator Cloud first: the automation runs with that login.")).toHaveAttribute("role", "alert");
	});

	it("says a full plan means a zero limit when saving, and full right now on Run now", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		// A save is refused for a plan limit only when the limit is zero.
		mocks.createCloudError = new CloudCpError("Your plan has 0 worker slots.", { status: 409, code: "WORKER_SLOTS_FULL" });
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: settled }];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(within(dialog).getByRole("alert")).toHaveTextContent("Your plan allows none of these cloud sessions (its limit is 0), so this automation could never run. Choose a plan that includes them in Settings > Plans, then save again.");
		await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

		// Run now is refused for being full right now: free a session or wait.
		mocks.runNow.mockRejectedValue(new CloudCpError("Your plan's worker slots are full.", { status: 409, code: "WORKER_SLOTS_FULL" }));
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Run Nightly debt now" }));
		expect(await within(details).findByText("Your plan has no room for another session right now, so the run couldn't start. Free a session or wait for your limit to reset, then try again.")).toHaveAttribute("role", "alert");
		expect(screen.queryByText(/its limit is 0/)).toBeNull();
	});

	it("offers only the agents logged in to AO Cloud", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.providerConnections = [{ provider: "codex", validationState: "valid" }, { provider: "cursor", validationState: "invalid" }, { provider: "github", validationState: "valid" }];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		// The same agent, model and effort picker as on This computer, its rail only the agents logged in to AO Cloud.
		expect(within(dialog).queryByRole("button", { name: /^Agent:/ })).not.toBeInTheDocument();
		// Its chip names AO Cloud's default model for the agent, as the local one names this computer's.
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Cloud Pro");
		await openPicker(user, dialog);
		const rail = screen.getByRole("radiogroup", { name: "Agents" });
		expect(within(rail).getByRole("radio", { name: /Codex/ })).toBeChecked();
		expect(within(rail).queryByRole("radio", { name: /Claude Code|Cursor/ })).not.toBeInTheDocument();
	});

	it("offers Antigravity with Chat capability and a connected account, and creates with the existing account binding", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudChatHarnesses = ["codex", "agy"];
		mocks.providerConnections = [{ provider: "codex", validationState: "valid" }, { provider: "agy", validationState: "valid" }];
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await choose(user, dialog, "Agent", /AGY/);
		expect(await chosenAgent(user, dialog)).toHaveAccessibleName(/AGY/);
		// Close the picker before filling the form.
		await user.keyboard("{Escape}");
		await fillCloudForm(user, dialog, "Cloud app", "Antigravity triage", "Review open issues.");
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalledTimes(1));
		// The control plane binds the caller's connected credential for this
		// harness; the desktop uses the same request as every other Cloud agent.
		expect(mocks.createCloud).toHaveBeenCalledWith({
			projectId: "cloud-1", displayName: "Antigravity triage", prompt: "Review open issues.", harness: "agy",
			rrule: "FREQ=DAILY;BYHOUR=7;BYMINUTE=0;BYSECOND=0", timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
			mode: "trusted", maxRuntimeMinutes: 60, deleteSessionOnComplete: true, enabled: true,
		});
		expect(mocks.create).not.toHaveBeenCalled();
	});

	it.each([
		{ missing: "Chat capability", chatHarnesses: ["codex"], validationState: "valid" },
		{ missing: "reported Chat capabilities", chatHarnesses: [], validationState: "valid" },
		{ missing: "loaded accounts", chatHarnesses: ["codex", "agy"], validationState: "loading" },
		{ missing: "connected account", chatHarnesses: ["codex", "agy"], validationState: undefined },
		{ missing: "valid account", chatHarnesses: ["codex", "agy"], validationState: "invalid" },
	])("hides Antigravity without $missing", async ({ chatHarnesses, validationState }) => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudChatHarnesses = chatHarnesses;
		mocks.providerConnections = validationState === "loading" ? undefined : [
			{ provider: "codex", validationState: "valid" },
			...(validationState ? [{ provider: "agy", validationState }] : []),
		];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await openPicker(user, dialog);
		const rail = screen.getByRole("radiogroup", { name: "Agents" });
		expect(within(rail).getByRole("radio", { name: /Codex/ })).toBeChecked();
		expect(within(rail).queryByRole("radio", { name: /AGY/ })).not.toBeInTheDocument();
	});

	it("picks a cloud automation's model and effort from AO Cloud's list, in the local picker", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.createCloud.mockReset();
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await chooseProject(user, dialog, "Cloud app");
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Nightly debt");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "List the top 10 debt items.");
		await setTime(user, dialog, "0700");
		// AO Cloud's models for the account, not this computer's.
		await openPicker(user, dialog);
		expect(await screen.findByRole("menuitemradio", { name: /^Cloud Lite/ })).toBeInTheDocument();
		expect(screen.queryByRole("menuitemradio", { name: /^GPT-5/ })).not.toBeInTheDocument();
		await choose(user, dialog, "Model", /^Cloud Lite/);
		await choose(user, dialog, "Effort", "High");
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		expect(mocks.createCloud.mock.calls[0][0]).toMatchObject({ projectId: "cloud-1", harness: "claude-code", model: "cloud-lite", reasoningEffort: "high", mode: "trusted" });
	});

	it("creates a cloud automation on the agent's default model and effort when none is picked", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.createCloud.mockReset();
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		await fillCloudForm(user, dialog, "Cloud app", "Nightly debt", "List the top 10 debt items.");
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		const body = mocks.createCloud.mock.calls[0][0];
		expect(body).not.toHaveProperty("model");
		expect(body).not.toHaveProperty("reasoningEffort");
	});

	it("creates a cloud automation on the agent's defaults when AO Cloud's model list cannot be read", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCatalogGap = "failed";
		mocks.createCloud.mockReset();
		mocks.createCloud.mockResolvedValue({});
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		expect(within(dialog).getByRole("button", { name: "Create automation" })).toBeEnabled();
		await fillCloudForm(user, dialog, "Cloud app", "Nightly debt", "List the top 10 debt items.");
		await waitFor(() => expect(mocks.createCloud).toHaveBeenCalled());
		expect(mocks.createCloud.mock.calls[0][0]).not.toHaveProperty("model");
	});

	it("lets an agent-only switch save when AO Cloud's model list for that agent cannot be read", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudCatalogGap = "failed";
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockReset();
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await choose(user, dialog, "Agent", /Claude Code/);
		const save = within(dialog).getByRole("button", { name: "Save changes" });
		await waitFor(() => expect(save).toBeEnabled());
		await user.click(save);
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud.mock.calls[0][0]).toMatchObject({ id: "c1", body: { harness: "claude-code" } });
	});

	it("saves a rename of a cloud automation whose saved model AO Cloud no longer lists", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, model: "retired-model", reasoningEffort: "high", canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockReset();
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const name = within(dialog).getByRole("textbox", { name: "Name" });
		await user.type(name, " v2");
		const save = within(dialog).getByRole("button", { name: "Save changes" });
		expect(save).toBeEnabled();
		await user.click(save);
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { displayName: "Nightly debt v2" } });
	});

	it.each([
		{ when: "before Cloud reports Chat capabilities", chatHarnesses: [] as string[] },
		{ when: "when Cloud's Chat capabilities omit it", chatHarnesses: ["codex"] },
	])("keeps a saved Antigravity automation on Agy when a rename is saved $when", async ({ chatHarnesses }) => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudChatHarnesses = chatHarnesses;
		mocks.providerConnections = [{ provider: "codex", validationState: "valid" }, { provider: "agy", validationState: "valid" }];
		mocks.cloudAutomations = [{ ...cloudAutomation, harness: "agy", canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockReset();
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " v2");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		// No harness in the body: the save does not rebind it to the first other agent offered.
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { displayName: "Nightly debt v2" } });
	});

	it("keeps a saved effort the default model does not list when an edit changes only the name", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		// No model pin: the default (Cloud Pro: low, medium, high) does not offer "minimal", so the picker clears it on its own.
		mocks.cloudAutomations = [{ ...cloudAutomation, reasoningEffort: "minimal", canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockReset();
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), " v2");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		// That clear is no change of the person's: the save sends no tuning, so it rebinds nothing it did not change.
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { displayName: "Nightly debt v2" } });
	});

	it("opens a cloud automation's edit on its saved model and effort, and saves only a changed effort", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, model: "cloud-lite", reasoningEffort: "low", canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockReset();
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("button", { name: PICKER })).toHaveTextContent("Cloud Lite");
		await choose(user, dialog, "Effort", "High");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { reasoningEffort: "high" } });
	});

	it("asks for an agent login when none is connected to AO Cloud", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.providerConnections = [];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		expect(within(dialog).getByRole("button", { name: /^Agent:/ })).toHaveTextContent("Log in to an agent first");
		expect(within(dialog).getByText("An automation runs with your agent login in Orchestrator Cloud. Log in to an agent first.")).toBeInTheDocument();
	});

	it("does not send a cloud automation without an agent, and opens the cloud agent logins", async () => {
		const user = userEvent.setup();
		const openGlobalSettings = vi.fn();
		useUiStore.setState({ openGlobalSettings });
		mocks.cloudAvailable = true;
		mocks.providerConnections = [];
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await runOnCloud(user, dialog);
		expect(within(dialog).getByRole("button", { name: /^Agent:/ })).toBeDisabled();
		expect(within(dialog).getByRole("button", { name: "Create automation" })).toBeDisabled();
		await user.click(within(dialog).getByRole("button", { name: "Go to Agents settings" }));
		expect(openGlobalSettings).toHaveBeenCalledWith("harness", expect.objectContaining({ harnessView: "cloud" }));
		expect(mocks.createCloud).not.toHaveBeenCalled();
	});

	it("lists cloud automations with who they run as, and runs one now", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [cloudAutomation];
		mocks.runNow.mockResolvedValue({});
		renderView();
		expect(within(automationRow("Nightly debt")).getByText("Cloud")).toBeInTheDocument();
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("Runs as Priya")).toBeInTheDocument();
		expect(within(details).getByRole("alert")).toHaveTextContent("Skipped: your workspace is at its session limit.");
		// Only its owner, creator or an admin may change it.
		expect(within(details).queryByRole("button", { name: "Edit Nightly debt" })).not.toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Run Nightly debt now" }));
		expect(mocks.runNow).toHaveBeenCalledWith("c1");
		await user.click(within(details).getByRole("button", { name: "Get notified about Nightly debt" }));
		expect(mocks.subscribe).toHaveBeenCalledWith({ id: "c1", subscribed: true });
	});

	it("gives a member who may not change it Run now and notify, but no Edit, Delete or switch", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [cloudAutomation, { ...cloudAutomation, id: "c2", displayName: "Docs drift", canEdit: true }];
		renderView();
		let details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).queryByRole("button", { name: "Edit Nightly debt" })).not.toBeInTheDocument();
		expect(within(details).queryByRole("button", { name: "Delete Nightly debt" })).not.toBeInTheDocument();
		expect(within(details).getByRole("switch", { name: "Disable Nightly debt" })).toBeDisabled();
		expect(within(details).getByRole("button", { name: "Run Nightly debt now" })).toBeEnabled();
		expect(within(details).getByRole("button", { name: "Get notified about Nightly debt" })).toBeEnabled();
		details = await openCloudDetails(user, "Docs drift");
		expect(within(details).getByRole("button", { name: "Edit Docs drift" })).toBeInTheDocument();
		expect(within(details).getByRole("button", { name: "Delete Docs drift" })).toBeInTheDocument();
		expect(within(details).getByRole("switch", { name: "Disable Docs drift" })).toBeEnabled();
	});

	it("keeps the notify toggle's name and reports its state with aria-pressed", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, subscribed: true }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByRole("button", { name: "Get notified about Nightly debt" })).toHaveAttribute("aria-pressed", "true");
	});

	it("shows a schedule in the automation's own timezone when it differs from this computer's", () => {
		mocks.cloudAvailable = true;
		const here = Intl.DateTimeFormat().resolvedOptions().timeZone;
		const elsewhere = here === "Pacific/Chatham" ? "Asia/Kolkata" : "Pacific/Chatham";
		mocks.cloudAutomations = [{ ...cloudAutomation, timezone: elsewhere }, { ...cloudAutomation, id: "c2", displayName: "Local zone", timezone: here }];
		renderView();
		expect(within(automationRow("Nightly debt")).getByText(`Daily at 7:00 AM (${elsewhere})`)).toBeInTheDocument();
		expect(within(automationRow("Local zone")).getByText("Daily at 7:00 AM")).toBeInTheDocument();
	});

	it("explains, in the person's language, why a run was skipped or did not finish", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [
			{ ...cloudAutomation, latestRun: { ...cloudAutomation.latestRun, errorCode: "WORKER_SLOTS_FULL", errorMessage: "Your plan is full." } },
			{ ...cloudAutomation, id: "c2", displayName: "Docs drift", latestRun: { ...cloudAutomation.latestRun, automationId: "c2", errorCode: "AUTOMATION_DISABLED", errorMessage: "off" } },
			{ ...cloudAutomation, id: "c3", displayName: "Security scan", latestRun: { ...cloudAutomation.latestRun, automationId: "c3", status: "failed", errorCode: "agent_provider_required", errorMessage: "Connect your Codex credential" } },
		];
		renderView();
		expect(within(await openCloudDetails(user, "Nightly debt")).getByRole("alert")).toHaveTextContent("Skipped: your plan's limit was reached.");
		expect(within(await openCloudDetails(user, "Docs drift")).getByRole("alert")).toHaveTextContent("Skipped: the automation was turned off before this run started.");
		expect(within(await openCloudDetails(user, "Security scan")).getByRole("alert")).toHaveTextContent("Failed: the person it runs as has no valid agent login in Orchestrator Cloud.");
		// A failed run marks its row, as a local one's does.
		expect(automationRow("Security scan")).toHaveAccessibleName(/Failed/);
	});

	it("shows why it was turned off, and the agent's name, in its details", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, enabled: false, nextRunAt: undefined, consecutiveFailures: 5, disabledReason: "Turned off after 5 failed runs in a row." }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("Turned off after 5 failed runs in a row.")).toBeInTheDocument();
		expect(within(details).getByText("Cloud app · Codex")).toBeInTheDocument();
		expect(within(details).getByText("ao/automation-c1")).toBeInTheDocument();
	});

	it("shows a settled run's session as ended and viewable, never as running", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const run = (id: string, status: string, sessionId: string) => ({ id, automationId: "c1", scheduledFor: "2026-11-15T07:00:00Z", trigger: "schedule", status, attemptCount: 1, sessionId, createdAt: "2026-11-15T07:00:00Z" });
		mocks.cloudRuns = [run("r3", "running", "s-live"), run("r2", "running", "s-deleted"), run("r1", "completed", "s-done")];
		// The session list says which sessions ended: one deleted mid-run reads terminated before the run settles.
		mocks.workspaces = [{ id: "demo", name: "Demo" }, { id: "cloud-1", name: "Cloud app", kind: "cloud", cloudOrgId: "org-1", sessions: [
			{ id: "s-live", isTerminated: false }, { id: "s-deleted", isTerminated: true }, { id: "s-done", isTerminated: true },
		] }];
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: mocks.cloudRuns[0] }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		const entry = (sessionId: string) => within(details).getAllByTestId("automation-run").find((element) => element.dataset.session === sessionId)!;
		expect(within(entry("s-live")).getByRole("button", { name: "Open session" })).toBeInTheDocument();
		expect(within(entry("s-live")).queryByText("Session ended")).toBeNull();
		for (const ended of ["s-deleted", "s-done"]) {
			expect(within(entry(ended)).getByText("Session ended")).toBeInTheDocument();
			expect(within(entry(ended)).queryByRole("button", { name: "Open session" })).toBeNull();
		}
		await user.click(within(entry("s-done")).getByRole("button", { name: "View session" }));
		expect(mocks.navigate).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "cloud-1", sessionId: "s-done" } });
	});

	it("shows a kept session as open after its run settles, and an unlisted one as ended only when the automation deletes its sessions", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const run = (id: string, status: string, sessionId: string) => ({ id, automationId: "c1", scheduledFor: "2026-11-15T07:00:00Z", trigger: "schedule", status, attemptCount: 1, sessionId, createdAt: "2026-11-15T07:00:00Z" });
		// deleteSessionOnComplete off (the default): settled runs share one session, which stays, paused, for the next run.
		mocks.cloudRuns = [run("r3", "completed", "s-kept"), run("r2", "completed", "s-kept"), run("r1", "failed", "s-unlisted")];
		mocks.workspaces = [{ id: "demo", name: "Demo" }, { id: "cloud-1", name: "Cloud app", kind: "cloud", cloudOrgId: "org-1", sessions: [{ id: "s-kept", isTerminated: false }] }];
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: mocks.cloudRuns[0] }];
		renderView();
		let details = await openCloudDetails(user, "Nightly debt");
		let entries = within(details).getAllByTestId("automation-run");
		expect(entries).toHaveLength(3);
		for (const entry of entries) {
			expect(within(entry).queryByText("Session ended")).toBeNull();
			expect(within(entry).getByRole("button", { name: "Open session" })).toBeInTheDocument();
		}

		// deleteSessionOnComplete on: a settled run's session the list does not carry has ended.
		mocks.cloudAutomations = [{ ...cloudAutomation, deleteSessionOnComplete: true, latestRun: mocks.cloudRuns[0] }];
		cleanup();
		renderView();
		details = await openCloudDetails(user, "Nightly debt");
		entries = within(details).getAllByTestId("automation-run");
		const unlisted = entries.find((element) => element.dataset.session === "s-unlisted")!;
		expect(within(unlisted).getByText("Session ended")).toBeInTheDocument();
		// The list's own word wins: the kept session is still live.
		const kept = entries.filter((element) => element.dataset.session === "s-kept");
		for (const entry of kept) expect(within(entry).getByRole("button", { name: "Open session" })).toBeInTheDocument();
	});

	it("saves only what an edit changed, and nothing when it changed nothing", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockResolvedValue({});
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		let dialog = screen.getByRole("dialog", { name: "Edit automation" });
		// A cloud automation stays in AO Cloud and its project: neither is a choice when editing.
		expect(within(dialog).queryByRole("combobox", { name: "Runs on" })).not.toBeInTheDocument();
		expect(within(dialog).getByRole("button", { name: /^Project:/ })).toBeDisabled();
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit automation" })).not.toBeInTheDocument());
		expect(mocks.updateCloud).not.toHaveBeenCalled();

		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const name = within(dialog).getByRole("textbox", { name: "Name" });
		await user.clear(name);
		await user.type(name, "Weekly debt");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(mocks.updateCloud).toHaveBeenCalledTimes(1));
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { displayName: "Weekly debt" } });
	});

	it("does not rebind an unchanged automation from a control plane that leaves out deleteSessionOnComplete", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const { deleteSessionOnComplete: _omitted, ...withoutField } = cloudAutomation;
		mocks.cloudAutomations = [{ ...withoutField, canEdit: true, runAs: { userId: "u1", displayName: "Me" } }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByRole("combobox", { name: "Each run" })).toHaveTextContent("Continues the last run");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit automation" })).not.toBeInTheDocument());
		expect(mocks.updateCloud).not.toHaveBeenCalled();
	});

	it("says turning a teammate's automation on makes it run as you, and why it could not", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, enabled: false, nextRunAt: undefined }];
		mocks.updateCloud.mockRejectedValue(new CloudCpError("Connect and validate your Codex credential first.", { status: 422, code: "agent_provider_required" }));
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		const toggle = within(details).getByRole("switch", { name: "Enable Nightly debt" });
		await user.hover(toggle);
		expect(await screen.findByRole("tooltip")).toHaveTextContent("Turning it on makes it run as you, with your Codex login in Orchestrator Cloud.");
		await user.click(toggle);
		expect(mocks.updateCloud).toHaveBeenCalledWith({ id: "c1", body: { enabled: true } });
		expect(await within(details).findByText("Turning it on makes it run as you. Log in to Codex in Orchestrator Cloud first.")).toBeInTheDocument();
	});

	it("tells an editor who is not its run-as person that saving makes it run as them", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).getByText("Saving makes it run as you, with your Codex login in Orchestrator Cloud.")).toBeInTheDocument();
	});

	it("tells the person it runs as nothing about it running as them", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, canEdit: true, enabled: false, nextRunAt: undefined, runAs: { userId: "u1", displayName: "Me" } }];
		mocks.updateCloud.mockRejectedValue(new CloudCpError("Connect and validate your Codex credential first.", { status: 422, code: "agent_provider_required" }));
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		const toggle = within(details).getByRole("switch", { name: "Enable Nightly debt" });
		await user.hover(toggle);
		await new Promise((resolve) => setTimeout(resolve, 500));
		expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
		await user.click(toggle);
		// The refusal names the agent whose login is missing.
		expect(await within(details).findByText("Log in to Codex in Orchestrator Cloud first: the automation runs with that login.")).toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Edit Nightly debt" }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		expect(within(dialog).queryByText(/Saving makes it run as you/)).not.toBeInTheDocument();
	});

	it("says why Run now is off while a run is in flight, on hover and to the keyboard", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: { ...cloudAutomation.latestRun, status: "running", errorCode: undefined, errorMessage: undefined } }];
		// A disabled button takes no pointer events (the Button's disabled:pointer-events-none).
		const style = document.head.appendChild(document.createElement("style"));
		style.textContent = "button:disabled { pointer-events: none; }";
		try {
			renderView();
			const details = await openCloudDetails(user, "Nightly debt");
			const runNow = within(details).getByRole("button", { name: "Run Nightly debt now" });
			expect(runNow).toBeDisabled();
			const trigger = runNow.closest<HTMLElement>("[data-slot=tooltip-trigger]")!;
			await user.hover(trigger);
			expect(await screen.findByRole("tooltip")).toHaveTextContent("Already running");
			await user.unhover(trigger);
			await waitFor(() => expect(screen.queryByRole("tooltip")).not.toBeInTheDocument());
			// Tab from the details' Close reaches the explanation, not the next button.
			within(details).getByRole("button", { name: "Close" }).focus();
			await user.tab();
			expect(await screen.findByRole("tooltip")).toHaveTextContent("Already running");
		} finally {
			style.remove();
		}
	});

	it("names Run now by its own text, with a tooltip only to say why it is off", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: settled }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		const runNow = within(details).getByRole("button", { name: "Run Nightly debt now" });
		expect(runNow).toHaveTextContent("Run now");
		expect(runNow.closest("[data-slot=tooltip-trigger]")).toBeNull();
		await user.hover(runNow);
		await new Promise((resolve) => setTimeout(resolve, 500));
		expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
	});

	it("says when a session of its runs moving to another computer refused Run now, skipped a run or stopped one", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const skippedWhileMoving = { ...cloudAutomation.latestRun, errorCode: "SESSION_MOVING", errorMessage: "A session is moving." };
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: skippedWhileMoving }];
		mocks.cloudRuns = [
			skippedWhileMoving,
			{ id: "r0", automationId: "c1", scheduledFor: "2026-11-13T07:00:00Z", trigger: "schedule", status: "failed", attemptCount: 1, sessionId: "s-moved", errorCode: "SESSION_MOVED", errorMessage: "moved", createdAt: "2026-11-13T07:00:00Z" },
		];
		mocks.runNow.mockRejectedValue(new CloudCpError("A session is moving.", { status: 409, code: "SESSION_MOVING" }));
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByRole("alert")).toHaveTextContent("Skipped: a session of this automation was moving to another computer.");
		// Each run's reason is one hover or focus away, named with its status.
		expect(within(details).getByRole("button", { name: "Failed: Stopped: the run's session moved to another computer before it finished." })).toBeInTheDocument();
		// A reason that already leads with the status says it once.
		expect(within(details).getByRole("button", { name: "Skipped: a session of this automation was moving to another computer." })).toBeInTheDocument();
		await user.click(within(details).getByRole("button", { name: "Run Nightly debt now" }));
		expect(await within(details).findByText("A session of this automation is moving to another computer. Run it again once the move finishes.")).toHaveAttribute("role", "alert");
	});

	it("names a skipped run's status pill with its reason, saying Skipped once", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const skipped = { ...cloudAutomation.latestRun, errorCode: "PREVIOUS_RUN_ACTIVE", errorMessage: "The previous run was still going." };
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: skipped }];
		mocks.cloudRuns = [skipped];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		const pill = within(details).getByRole("button", { name: /previous run was still going/ });
		expect(pill).toHaveAccessibleName("Skipped: the previous run was still going.");
		expect(pill).toHaveTextContent("Skipped");
	});

	it("reads the cloud automations again when the organization's project list changes, not on its first load", async () => {
		mocks.cloudAvailable = true;
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: settled }];
		const invalidate = vi.spyOn(QueryClient.prototype, "invalidateQueries");
		try {
			mocks.cloudProjects = [{ id: "cloud-1" }, { id: "cloud-doomed" }];
			const view = renderView();
			const automationsInvalidated = () => invalidate.mock.calls.filter(([filters]) => JSON.stringify(filters?.queryKey) === JSON.stringify(["cloud-automations"])).length;
			expect(automationsInvalidated()).toBe(0);
			// The same projects in a new list (a refetch) change nothing.
			mocks.cloudProjects = [{ id: "cloud-doomed" }, { id: "cloud-1" }];
			view.rerender(<AutomationsView />);
			expect(automationsInvalidated()).toBe(0);
			// A project deleted (here, in its settings, or on another device) leaves the list.
			mocks.cloudProjects = [{ id: "cloud-1" }];
			view.rerender(<AutomationsView />);
			await waitFor(() => expect(automationsInvalidated()).toBe(1));
		} finally {
			invalidate.mockRestore();
		}
	});

	it("keeps showing a run in flight that a newer skipped occurrence hides, with Run now off", async () => {
		const user = userEvent.setup();
		mocks.cloudAvailable = true;
		const skipped = { ...cloudAutomation.latestRun, id: "r2", scheduledFor: "2026-11-16T14:19:00Z", errorCode: "PREVIOUS_RUN_ACTIVE", errorMessage: "The previous run was still going, so this one was skipped." };
		const manual = { id: "r1", automationId: "c1", scheduledFor: "2026-11-16T14:11:00Z", trigger: "manual", status: "running", attemptCount: 1, sessionId: "s-live", createdAt: "2026-11-16T14:11:00Z" };
		mocks.cloudAutomations = [{ ...cloudAutomation, latestRun: skipped, hiddenInFlightRun: manual }];
		renderView();
		const details = await openCloudDetails(user, "Nightly debt");
		expect(within(details).getByText("Running")).toBeInTheDocument();
		// The skip still says why that occurrence did not run.
		expect(within(details).getByRole("alert")).toHaveTextContent("Skipped: the previous run was still going.");
		expect(within(details).getByRole("button", { name: "Run Nightly debt now" })).toBeDisabled();
	});
});

describe("AutomationsView on other hosts", () => {
	const base = { prompt: "Review", kind: "worker", harness: "codex", rrule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0", timezone: "America/Chicago", enabled: true, createdAt: "2026-12-01T00:00:00Z", trigger: "schedule" };
	const entry = (hostId: string, automations: Array<Record<string, unknown>>, extra: Record<string, unknown> = {}) => ({ hostId, automations, status: "ready", stale: false, updatedAt: 0, ...extra });
	const savedHost = { hostId: "box-a", label: "M4 Mini", url: "http://m4:3011", status: "connected" };

	/** This computer and one connected host, each with a "demo" project and an automation. */
	function twoHosts(extra: Record<string, unknown> = {}, remote: Array<Record<string, unknown>> = [{ ...base, id: "b1", projectId: "demo", displayName: "Box review" }]) {
		mocks.workspaces = [{ id: "demo", name: "Demo" }];
		mocks.hosts = [entry("local", [{ ...base, id: "a1", projectId: "demo", displayName: "Local review" }]), entry("box-a", remote, extra)];
		mocks.shell = { remoteHosts: [savedHost], remoteWorkspaces: [{ hostId: "box-a", id: "demo", name: "Box demo" }], retryRemoteHosts: vi.fn() };
	}

	beforeEach(() => { mocks.automations = []; mocks.runs = []; mocks.runsError = null; mocks.update.mockReset(); });

	it("badges a host's automations and names their project from that host, not this computer", () => {
		twoHosts();
		renderView();
		const remoteRow = automationRow("Box review");
		expect(remoteRow).toHaveTextContent("M4 Mini");
		expect(remoteRow).toHaveTextContent("Box demo");
		expect(remoteRow).not.toHaveTextContent("Demo ");
		const localRow = automationRow("Local review");
		expect(localRow).not.toHaveTextContent("M4 Mini");
		expect(localRow).toHaveTextContent("Demo");
	});

	it("keeps same-named projects on different hosts apart in the project filter", async () => {
		const user = userEvent.setup();
		twoHosts();
		mocks.shell = { ...mocks.shell, remoteWorkspaces: [{ hostId: "box-a", id: "demo", name: "Demo" }] };
		renderView();
		await user.click(screen.getByRole("button", { name: "Filter automations" }));
		const options = within(await screen.findByRole("menu")).getAllByRole("menuitemradio").map((option) => option.textContent);
		expect(options).toEqual(["All projects", "Demo · This computer", "Demo · M4 Mini"]);
		await user.click(screen.getByRole("menuitemradio", { name: "Demo · M4 Mini" }));
		expect(screen.getByRole("heading", { name: "Box review" })).toBeInTheDocument();
		expect(screen.queryByRole("heading", { name: "Local review" })).not.toBeInTheDocument();
	});

	it("filters the list to one host", async () => {
		const user = userEvent.setup();
		twoHosts();
		renderView();
		await user.click(screen.getByRole("button", { name: "Filter by host" }));
		await user.click(await screen.findByRole("menuitemradio", { name: "M4 Mini" }));
		expect(screen.getByRole("heading", { name: "Box review" })).toBeInTheDocument();
		expect(screen.queryByRole("heading", { name: "Local review" })).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: /Remove filter Host: M4 Mini/ }));
		expect(screen.getByRole("heading", { name: "Local review" })).toBeInTheDocument();
	});

	it("names the filtered host on the filter button and keeps focus there once the filter is removed", async () => {
		const user = userEvent.setup();
		twoHosts();
		renderView();
		await user.click(screen.getByRole("button", { name: "Filter by host" }));
		await user.click(await screen.findByRole("menuitemradio", { name: "M4 Mini" }));
		const filter = screen.getByRole("button", { name: "Filter by host: M4 Mini" });
		screen.getByRole("button", { name: /Remove filter Host: M4 Mini/ }).focus();
		await user.keyboard("{Enter}");
		// The chip is gone with the filter; focus must not fall back to the page.
		expect(filter).toHaveFocus();
		expect(filter).toHaveAccessibleName("Filter by host");
	});

	it("offers no host filter when there is only this computer", () => {
		mocks.automations = [{ ...base, id: "a1", projectId: "demo", displayName: "Local review" }];
		renderView();
		expect(screen.queryByRole("button", { name: "Filter by host" })).not.toBeInTheDocument();
	});

	it("sends a toggle, Run now and the run history to the host that owns the row, and names the host when one fails", async () => {
		const user = userEvent.setup();
		twoHosts();
		// An empty run history is hidden, so the host's title needs one run.
		mocks.runs = [{ id: "r1", automationId: "b1", status: "completed", scheduledFor: "2026-12-04T15:00:00Z", attemptCount: 1 }];
		mocks.update.mockRejectedValueOnce(new Error("Failed to update automation"));
		renderView();
		await openDetails(user, "Box review");
		const details = screen.getByRole("complementary", { name: "Box review" });
		expect(within(details).getByText("Run history on M4 Mini")).toBeInTheDocument();
		await user.click(within(details).getByRole("switch", { name: "Disable Box review" }));
		expect(mocks.update).toHaveBeenCalledWith({ id: "b1", body: { enabled: false } });
		expect(mocks.mutatedOn.at(-1)).toBe("box-a");
		expect(await within(details).findByRole("alert")).toHaveTextContent("M4 Mini: Failed to update automation");
		await user.click(within(details).getByRole("button", { name: "Run Box review now" }));
		expect(mocks.runLocal).toHaveBeenCalledWith("b1");
		expect(mocks.hookHosts.run.at(-1)).toBe("box-a");
		expect(mocks.hookHosts.runs.at(-1)).toBe("box-a");
		// Only this computer's rows are written to this computer.
		mocks.hookHosts.update.length = 0;
		await user.click(automationRow("Local review"));
		expect(mocks.hookHosts.update).toContain("local");
	});

	it("names the host when asking to delete a host's automation, and deletes on that host", async () => {
		const user = userEvent.setup();
		twoHosts();
		renderView();
		await openDetails(user, "Box review");
		await user.click(within(screen.getByRole("complementary", { name: "Box review" })).getByRole("button", { name: "Delete Box review" }));
		const dialog = await screen.findByRole("dialog");
		expect(within(dialog).getByText("Delete automation on M4 Mini?")).toBeInTheDocument();
		expect(dialog).toHaveTextContent("permanently deletes Box review and its run history from M4 Mini");
		await user.click(within(dialog).getByRole("button", { name: "Delete automation" }));
		expect(mocks.removeLocal).toHaveBeenCalledWith("b1", expect.anything());
		expect(mocks.hookHosts.remove.at(-1)).toBe("box-a");
	});

	it("opens a run's session on the host that ran it", async () => {
		const user = userEvent.setup();
		twoHosts();
		mocks.runs = [{ id: "r1", automationId: "b1", status: "completed", scheduledFor: "2026-12-04T15:00:00Z", startedAt: "2026-12-04T15:00:00Z", finishedAt: "2026-12-04T15:05:00Z", sessionId: "s9", attemptCount: 1 }];
		renderView();
		await openDetails(user, "Box review");
		await user.click(within(screen.getByRole("complementary", { name: "Box review" })).getByRole("button", { name: "Open session on M4 Mini" }));
		expect(mocks.navigate).toHaveBeenCalledWith({ to: "/host/$hostId/project/$projectId/session/$sessionId", params: { hostId: "box-a", projectId: "demo", sessionId: "s9" } });
	});

	it("opens a this-computer run's session here, as before", async () => {
		const user = userEvent.setup();
		twoHosts();
		mocks.runs = [{ id: "r1", automationId: "a1", status: "completed", scheduledFor: "2026-12-04T15:00:00Z", sessionId: "s1", attemptCount: 1 }];
		renderView();
		await openDetails(user, "Local review");
		await user.click(within(screen.getByRole("complementary", { name: "Local review" })).getByRole("button", { name: "Open session" }));
		expect(mocks.navigate).toHaveBeenCalledWith({ to: "/sessions/$sessionId", params: { sessionId: "s1" } });
	});

	it("keeps a host's rows read-only while it is away, and says so", async () => {
		const user = userEvent.setup();
		twoHosts({ status: "error", stale: true, errorKind: "offline", updatedAt: Date.now() - 4 * 60_000 });
		mocks.shell = { ...mocks.shell, remoteHosts: [{ ...savedHost, status: "offline" }] };
		renderView();
		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(automationRow("Box review")).toHaveTextContent("Offline");
		expect(automationRow("Local review")).not.toHaveTextContent("Offline");
		await openDetails(user, "Box review");
		const details = screen.getByRole("complementary", { name: "Box review" });
		expect(within(details).getByRole("switch")).toBeDisabled();
		expect(within(details).getByRole("button", { name: "Delete Box review" })).toBeDisabled();
		expect(within(details).getByRole("button", { name: "Run Box review now" })).toBeDisabled();
		expect(within(details).getByText("Changes wait until M4 Mini is back.")).toBeInTheDocument();
		// This computer's own rows stay writable.
		await user.click(automationRow("Local review"));
		expect(within(screen.getByRole("complementary", { name: "Local review" })).getByRole("switch")).toBeEnabled();
	});

	it("says a host runs a build without Automations instead of showing it empty", () => {
		twoHosts({ status: "error", stale: true, errorKind: "unsupported" }, []);
		renderView();
		expect(screen.getByRole("status")).toHaveTextContent("M4 Mini runs an older Orchestrator without Automations. Update it to manage automations here.");
		expect(screen.getByRole("heading", { name: "Local review" })).toBeInTheDocument();
	});

	it("shows a host that has since gone away as away, not as the older build it once answered as", () => {
		twoHosts({ status: "error", stale: true, errorKind: "unsupported", updatedAt: 0 }, []);
		mocks.shell = { ...mocks.shell, remoteHosts: [{ ...savedHost, status: "offline" }] };
		renderView();
		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(screen.queryByText(/older Orchestrator/)).not.toBeInTheDocument();
	});

	it("names a host's schedule zone when it is not this computer's, and leaves it off when it is", () => {
		const here = Intl.DateTimeFormat().resolvedOptions().timeZone;
		const elsewhere = here === "Asia/Tokyo" ? "America/Chicago" : "Asia/Tokyo";
		twoHosts({}, [
			{ ...base, id: "b1", projectId: "demo", displayName: "Far away", timezone: elsewhere },
			{ ...base, id: "b2", projectId: "demo", displayName: "Same zone", timezone: here },
		]);
		renderView();
		expect(automationRow("Far away")).toHaveTextContent(`Daily at 9:00 AM (${elsewhere})`);
		expect(automationRow("Same zone")).not.toHaveTextContent(`(${here})`);
	});

	it("says a connected host's list could not be read", () => {
		twoHosts({ status: "error", stale: true, errorKind: "other" }, []);
		renderView();
		expect(screen.getByRole("alert")).toHaveTextContent("Couldn't load automations from M4 Mini.");
	});

	it("leaves out Run now on a host that has no such route, and keeps Edit", async () => {
		const user = userEvent.setup();
		twoHosts();
		mocks.runUnsupported = ["box-a"];
		renderView();
		await openDetails(user, "Box review");
		const details = screen.getByRole("complementary", { name: "Box review" });
		expect(within(details).queryByRole("button", { name: "Run Box review now" })).not.toBeInTheDocument();
		expect(within(details).getByRole("button", { name: "Edit Box review" })).toBeInTheDocument();
		await user.click(automationRow("Local review"));
		const local = screen.getByRole("complementary", { name: "Local review" });
		expect(within(local).getByRole("button", { name: "Run Local review now" })).toBeInTheDocument();
		expect(within(local).getByRole("button", { name: "Edit Local review" })).toBeInTheDocument();
	});

	it("does not show this computer's address for a host's when-called automation", async () => {
		const user = userEvent.setup();
		twoHosts({}, [{ ...base, id: "b2", projectId: "demo", displayName: "On call", trigger: "call", hookKey: "hook-1" }]);
		renderView();
		await openDetails(user, "On call");
		const details = screen.getByRole("complementary", { name: "On call" });
		expect(within(details).getByText("This automation's address is shown on M4 Mini.")).toBeInTheDocument();
		expect(details).not.toHaveTextContent("hook-1");
	});

	describe("creating and editing on a host", () => {
		const remoteItem = { ...base, id: "b1", projectId: "demo", displayName: "Box review", updatedAt: "2026-12-04T10:00:00Z", harness: "codex" };
		const runsOnMenu = (dialog: HTMLElement) => within(dialog).getByRole("combobox", { name: "Runs on" });

		async function createOnHost(user: Pick<typeof userEvent, "click">, host = "M4 Mini") {
			await openBlankCreate(user);
			const dialog = screen.getByRole("dialog", { name: "New automation" });
			await user.click(runsOnMenu(dialog));
			await user.click(await screen.findByRole("option", { name: host }));
			return dialog;
		}

		beforeEach(() => twoHosts({}, [remoteItem]));

		it("creates an automation on the host, from that host's projects, agents and defaults", async () => {
			const user = userEvent.setup();
			renderView();
			const dialog = await createOnHost(user);
			expect(runsOnMenu(dialog)).toHaveTextContent("M4 Mini");
			expect(within(dialog).getByText("Runs on M4 Mini, with its agents and sign-ins.")).toBeInTheDocument();
			expect(runsOnMenu(dialog)).toHaveAccessibleDescription("Runs on M4 Mini, with its agents and sign-ins.");
			// The host's project list, not this computer's.
			await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
			expect(screen.getByRole("menuitem", { name: "Box demo" })).toBeInTheDocument();
			expect(screen.queryByRole("menuitem", { name: "Demo" })).not.toBeInTheDocument();
			await user.click(screen.getByRole("menuitem", { name: "Box demo" }));
			await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "On the box");
			await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Do the thing");
			expect(within(dialog).getByText("The schedule keeps America/Chicago, your time zone, whatever M4 Mini's own clock says.".replace("America/Chicago", Intl.DateTimeFormat().resolvedOptions().timeZone))).toBeInTheDocument();
			await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
			expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ projectId: "demo", displayName: "On the box", prompt: "Do the thing" }));
			// The host is not part of the daemon's body: it chose where the request goes.
			expect(mocks.create.mock.calls[0]![0]).not.toHaveProperty("hostId");
			expect(mocks.create.mock.calls[0]![0]).not.toHaveProperty("runsOn");
			expect(mocks.hookHosts.create.at(-1)).toBe("box-a");
			expect(mocks.readinessHosts).toContain("box-a");
			expect(mocks.defaultsHosts).toContain("box-a");
			expect(mocks.modelHosts).toContain("box-a");
		});

		it("still creates on this computer when nothing else is picked", async () => {
			const user = userEvent.setup();
			renderView();
			await openBlankCreate(user);
			const dialog = screen.getByRole("dialog", { name: "New automation" });
			expect(runsOnMenu(dialog)).toHaveTextContent("This computer");
			await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
			await user.click(screen.getByRole("menuitem", { name: "Demo" }));
			await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Here");
			await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Do it");
			await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
			expect(mocks.create.mock.calls[0]![0]).not.toHaveProperty("hostId");
			expect(mocks.hookHosts.create.at(-1)).toBe("local");
			expect(mocks.readinessHosts.filter(Boolean)).toEqual([]);
		});

		it("lists a host that is away but does not let it be picked", async () => {
			const user = userEvent.setup();
			twoHosts({ status: "error", stale: true, errorKind: "offline", updatedAt: 1 }, [remoteItem]);
			renderView();
			await openBlankCreate(user);
			await user.click(runsOnMenu(screen.getByRole("dialog", { name: "New automation" })));
			expect(await screen.findByRole("option", { name: "M4 Mini · Offline" })).toHaveAttribute("aria-disabled", "true");
		});

		it("offers no when-called choice for a host, but does for this computer", async () => {
			const user = userEvent.setup();
			renderView();
			const dialog = await createOnHost(user);
			await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
			expect(screen.queryByRole("option", { name: "When called" })).not.toBeInTheDocument();
			await user.keyboard("{Escape}");
			await user.click(runsOnMenu(dialog));
			await user.click(await screen.findByRole("option", { name: "This computer" }));
			await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
			expect(await screen.findByRole("option", { name: "When called" })).toBeInTheDocument();
		});

		it("starts on the host the list is filtered to", async () => {
			const user = userEvent.setup();
			renderView();
			await user.click(screen.getByRole("button", { name: "Filter by host" }));
			await user.click(await screen.findByRole("menuitemradio", { name: "M4 Mini" }));
			await openBlankCreate(user);
			expect(runsOnMenu(screen.getByRole("dialog", { name: "New automation" }))).toHaveTextContent("M4 Mini");
			expect(mocks.hookHosts.create.at(-1)).toBe("box-a");
		});

		it("edits a host's automation on that host, guarded by the copy the form opened with", async () => {
			const user = userEvent.setup();
			renderView();
			await openDetails(user, "Box review");
			await user.click(screen.getByRole("button", { name: "Edit Box review" }));
			const dialog = screen.getByRole("dialog", { name: "Edit automation" });
			expect(mocks.defaultsHosts).toContain("box-a");
			const name = within(dialog).getByRole("textbox", { name: "Name" });
			await user.clear(name);
			await user.type(name, "Renamed");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			expect(mocks.update).toHaveBeenCalledWith({ id: "b1", body: expect.objectContaining({ displayName: "Renamed" }), expectedUpdatedAt: "2026-12-04T10:00:00Z" });
			expect(mocks.update.mock.calls[0]![0].body).not.toHaveProperty("hostId");
			expect(mocks.update.mock.calls[0]![0].body).not.toHaveProperty("runsOn");
			expect(mocks.mutatedOn.at(-1)).toBe("box-a");
		});

		it("sends an edit to the form's own host even after its row has left the list", async () => {
			const user = userEvent.setup();
			const view = renderView();
			await openDetails(user, "Box review");
			await user.click(screen.getByRole("button", { name: "Edit Box review" }));
			const dialog = screen.getByRole("dialog", { name: "Edit automation" });
			// Another desktop renames it, so the next refresh no longer lists it (as after a search): no row is selected.
			mocks.hosts = [entry("local", [{ ...base, id: "a1", projectId: "demo", displayName: "Local review" }]), entry("box-a", [])];
			view.rerender(<AutomationsView />);
			expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
			const name = within(dialog).getByRole("textbox", { name: "Name" });
			await user.clear(name);
			await user.type(name, "Renamed");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			expect(mocks.update).toHaveBeenCalledWith(expect.objectContaining({ id: "b1", expectedUpdatedAt: "2026-12-04T10:00:00Z" }));
			expect(mocks.mutatedOn.at(-1)).toBe("box-a");
		});

		it("keeps the destination fixed while a create is in flight", async () => {
			const user = userEvent.setup();
			renderView();
			const dialog = await createOnHost(user);
			expect(runsOnMenu(dialog)).toBeEnabled();
			mocks.createPending = true;
			cleanup();
			renderView();
			await openBlankCreate(user);
			expect(runsOnMenu(screen.getByRole("dialog", { name: "New automation" }))).toBeDisabled();
		});

		it("does not guard an edit of this computer's own automation", async () => {
			const user = userEvent.setup();
			renderView();
			await openDetails(user, "Local review");
			await user.click(screen.getByRole("button", { name: "Edit Local review" }));
			const dialog = screen.getByRole("dialog", { name: "Edit automation" });
			const name = within(dialog).getByRole("textbox", { name: "Name" });
			await user.clear(name);
			await user.type(name, "Renamed here");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			expect(mocks.update.mock.calls[0]![0]).not.toHaveProperty("expectedUpdatedAt");
		});

		it("holds a save back when the host's copy changed, keeps the edits, and replaces the change on the next save", async () => {
			const user = userEvent.setup();
			mocks.update.mockRejectedValueOnce(new AutomationChangedError("box-a", { ...remoteItem, displayName: "Edited elsewhere", updatedAt: "2026-12-05T09:00:00Z" }));
			renderView();
			await openDetails(user, "Box review");
			await user.click(screen.getByRole("button", { name: "Edit Box review" }));
			const dialog = screen.getByRole("dialog", { name: "Edit automation" });
			const name = within(dialog).getByRole("textbox", { name: "Name" });
			await user.clear(name);
			await user.type(name, "My edit");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			expect(await within(dialog).findByRole("alert")).toHaveTextContent("This automation changed on M4 Mini since you opened it. Save again to replace those changes.");
			// Still open, with what the person typed.
			expect(screen.getByRole("dialog", { name: "Edit automation" })).toBeInTheDocument();
			expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("My edit");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			expect(mocks.update).toHaveBeenCalledTimes(2);
			expect(mocks.update.mock.calls[1]![0]).toMatchObject({ id: "b1", body: expect.objectContaining({ displayName: "My edit" }), expectedUpdatedAt: "2026-12-05T09:00:00Z" });
			expect(screen.queryByRole("dialog", { name: "Edit automation" })).not.toBeInTheDocument();
		});

		it("leaves a host's when-called settings on the host and sends none of them", async () => {
			const user = userEvent.setup();
			twoHosts({}, [{ ...remoteItem, id: "b2", displayName: "On call", trigger: "call", hookKey: "hook-1", hookSecretSet: true, hookSignatureHeader: "X-Sig" }]);
			renderView();
			await openDetails(user, "On call");
			await user.click(screen.getByRole("button", { name: "Edit On call" }));
			const dialog = screen.getByRole("dialog", { name: "Edit automation" });
			expect(within(dialog).getByText("This automation runs when called. Its hook settings are managed on M4 Mini.")).toBeInTheDocument();
			expect(within(dialog).queryByLabelText(/signature header/i)).not.toBeInTheDocument();
			const name = within(dialog).getByRole("textbox", { name: "Name" });
			await user.clear(name);
			await user.type(name, "Still on call");
			await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
			const body = mocks.update.mock.calls[0]![0].body;
			expect(body).toMatchObject({ displayName: "Still on call" });
			for (const key of ["hookSecret", "hookSignatureHeader", "hookFilters", "hookDedupeKey", "rrule"]) expect(body).not.toHaveProperty(key);
		});
	});
});

describe("AutomationsView repeating schedules", () => {
	const item = {
		id: "watch", projectId: "demo", displayName: "Watch CI", prompt: "Check CI", kind: "worker", trigger: "schedule",
		enabled: true, timezone: "UTC", rrule: "FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,30;BYSECOND=0",
		nextRunAt: "2027-01-04T09:00:00Z", createdAt: "2026-12-07T00:00:00Z", updatedAt: "2026-12-07T00:00:00Z", templateId: "custom", useCase: "unknown", continueSession: false,
	};
	beforeEach(() => { mocks.preview = {}; mocks.automations = []; mocks.hosts = undefined; mocks.workspaces = [{ id: "demo", name: "Demo" }]; mocks.defaultWorker = "codex"; mocks.defaultsLoaded = true; mocks.create.mockReset(); mocks.update.mockReset(); });

	it("creates an every-30-minutes schedule that ends on a date, and shows the host's preview", async () => {
		const user = userEvent.setup();
		mocks.preview = { preview: { nextRuns: ["2027-01-04T09:00:00Z", "2027-01-04T09:30:00Z"], runsPerDay: 16, rrule: "", timezone: "UTC" } };
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		await user.click(within(dialog).getByRole("button", { name: /^Project:/ }));
		await user.click(screen.getByRole("menuitem", { name: "Demo" }));
		await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Watch CI");
		await user.type(within(dialog).getByRole("textbox", { name: "Prompt" }), "Check CI");
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		await user.click(screen.getByRole("option", { name: "Repeats during the day" }));
		await user.click(within(dialog).getByRole("combobox", { name: "Ends" }));
		await user.click(screen.getByRole("option", { name: "On a date" }));
		fireEvent.change(within(dialog).getByLabelText("End date"), { target: { value: "2027-01-15" } });
		expect(within(dialog).getByText("Up to 16 runs a day.")).toBeInTheDocument();
		await user.click(within(dialog).getByRole("button", { name: "Create automation" }));
		expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({
			rrule: "FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,30;BYSECOND=0;UNTIL=20270115T235959",
		}));
		expect(mocks.create.mock.calls[0]![0]).not.toHaveProperty("runsLeft");
	});

	it("changes only the run limit without resending the rule", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ ...item, runsLeft: 3 }];
		renderView();
		await user.click(automationRow("Watch CI"));
		await user.click(screen.getByRole("button", { name: /^Edit/ }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		const runs = within(dialog).getByLabelText("Number of runs");
		await user.clear(runs);
		await user.type(runs, "8");
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		const sent = mocks.update.mock.calls[0]![0] as { body: Record<string, unknown> };
		expect(sent.body).toMatchObject({ runsLeft: 8 });
		expect(sent.body).not.toHaveProperty("rrule");
	});

	it("adds a run limit to a rule the form cannot show without touching the rule", async () => {
		const user = userEvent.setup();
		mocks.automations = [{ ...item, rrule: "DTSTART;TZID=UTC:20260115T143000\nRRULE:FREQ=MONTHLY;INTERVAL=2;BYMONTHDAY=15" }];
		renderView();
		await user.click(automationRow("Watch CI"));
		await user.click(screen.getByRole("button", { name: /^Edit/ }));
		const dialog = screen.getByRole("dialog", { name: "Edit automation" });
		await user.click(within(dialog).getByRole("combobox", { name: "Ends" }));
		await user.click(screen.getByRole("option", { name: "After runs" }));
		await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
		const sent = mocks.update.mock.calls[0]![0] as { body: Record<string, unknown> };
		expect(sent.body).toMatchObject({ runsLeft: 10 });
		expect(sent.body).not.toHaveProperty("rrule");
	});

	it("offers only today's schedules on a host too old to preview them", async () => {
		const user = userEvent.setup();
		mocks.preview = { unsupported: true };
		renderView();
		await openBlankCreate(user);
		const dialog = screen.getByRole("dialog", { name: "New automation" });
		expect(within(dialog).getByText(/to use repeating schedules and end dates/)).toBeInTheDocument();
		expect(within(dialog).queryByRole("combobox", { name: "Ends" })).not.toBeInTheDocument();
		await user.click(within(dialog).getByRole("combobox", { name: "Schedule" }));
		expect(screen.getByRole("option", { name: "Repeats during the day" })).toHaveAttribute("aria-disabled", "true");
	});

	it("describes a repeating schedule and says when one has ended", () => {
		mocks.automations = [item, { ...item, id: "done", displayName: "Finished", runsLeft: 0, endedAt: "2026-12-07T10:00:00Z" }];
		renderView();
		expect(automationRow("Watch CI")).toHaveTextContent("Weekdays, every 30 minutes, 9:00 AM to 5:00 PM");
		expect(automationRow("Finished")).toHaveTextContent("Ended");
	});
});
