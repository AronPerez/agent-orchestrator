import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { CloudSignInState } from "../../shared/cloud-sign-in";
import { CloudSignInLinkPrompt, LINK_PROMPT_DELAY_MS } from "../components/CloudSignInLinkPrompt";
import { FirstRunOnboarding } from "../components/onboarding/FirstRunOnboarding";
import { SchematicScene } from "../components/onboarding/OnboardingSchematic";
import { GeneralSettingsSection } from "../components/settings/GeneralSettingsSection";
import { useShareAvailable } from "../components/ShareArtifactPopover";
import { TooltipProvider } from "../components/ui/tooltip";
import { useCloudGate } from "../hooks/useCloudGate";
import { aoBridge } from "../lib/bridge";
import { isCloudSignInConfigured, useCloudSession } from "../lib/cloud-session";

vi.mock("../../shared/fork-build", () => ({ FORK_BUILD: true }));

// A daemon that offers Cloud: the fork hides it all the same.
const idle = { update: vi.fn(), saving: false, error: undefined };
vi.mock("../hooks/useSettings", () => ({
	useSettings: () => ({
		settings: {
			defaultSessionMode: "tui",
			harnessDefaults: {},
			chatHarnesses: [],
			client: "",
			localEnabled: true,
			cloudEnabled: true,
			cloudControlPlaneUrl: "https://cloud.example.test",
			trackerIntakeEnabled: false,
		},
		isLoading: false,
		error: null,
	}),
	useUpdateSessionInterface: () => idle,
	useUpdateVersionRefresh: () => idle,
	useUpdateSessionRetention: () => idle,
	useUpdateArchiveOnMerge: () => idle,
	useUpdateSkillSharing: () => idle,
	useUpdateCommitAttribution: () => idle,
	useUpdateA2UIChat: () => idle,
	useUpdateCanvas: () => idle,
}));
vi.mock("../hooks/useEditorHandoff", () => ({
	useEditorPreference: () => ({ data: { editors: [] }, isPending: false, isError: false }),
	useSetPreferredEditor: () => ({ mutate: vi.fn(), isPending: false, isError: false }),
}));
vi.mock("../components/settings/CliLinkSettingsRow", () => ({ CliLinkSettings: () => null }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...(await importOriginal<typeof import("@tanstack/react-router")>()),
	useNavigate: () => vi.fn(),
}));
vi.mock("../lib/shell-context", () => ({ useShell: () => ({ daemonStatus: { state: "ready" } }) }));
vi.mock("../hooks/useWorkspaceQuery", async (importOriginal) => ({
	...(await importOriginal<typeof import("../hooks/useWorkspaceQuery")>()),
	useWorkspaceQuery: () => ({ data: [], isSuccess: true }),
	useCloudProjectsQuery: () => ({ isLoading: false }),
	useSharedCloudWorkspacesQuery: () => ({ isLoading: false }),
}));
vi.mock("../hooks/useSystemRequirementsGate", async (importOriginal) => ({
	...(await importOriginal<typeof import("../hooks/useSystemRequirementsGate")>()),
	useSystemRequirementsGate: () => ({ checking: false, requirements: [{ id: "gh", satisfied: false }] }),
	useGitHubAuthRequirement: () => ({ isPending: false, data: { satisfied: false } }),
}));
vi.mock("../hooks/useAgentReadinessQuery", async (importOriginal) => ({
	...(await importOriginal<typeof import("../hooks/useAgentReadinessQuery")>()),
	useAgentReadinessQuery: () => ({ data: { agents: [] } }),
}));

function wrapper({ children }: { children: ReactNode }) {
	return (
		<QueryClientProvider client={new QueryClient()}>
			<TooltipProvider>{children}</TooltipProvider>
		</QueryClientProvider>
	);
}

beforeEach(() => {
	window.localStorage.clear();
});

describe("a fork build offers no Cloud sign-in", () => {
	it("has no Account section or Sign in in Settings › General", async () => {
		const getSession = vi.spyOn(aoBridge.cloud, "getSession").mockResolvedValue(null);
		const onSessionChanged = vi.spyOn(aoBridge.cloud, "onSessionChanged");
		render(<GeneralSettingsSection />, { wrapper });
		await waitFor(() => expect(screen.getByRole("heading", { name: "Appearance" })).toBeInTheDocument());
		await Promise.resolve();

		const { result } = renderHook(() => useCloudSession());
		await waitFor(() => expect(result.current.status).toBe("unauthenticated"));
		expect(result.current.session).toBeNull();
		expect(onSessionChanged).not.toHaveBeenCalled();
		expect(getSession).not.toHaveBeenCalled();
		expect(screen.queryByRole("heading", { name: "Account" })).toBeNull();
		expect(screen.queryByRole("button", { name: "Sign in" })).toBeNull();
		expect(isCloudSignInConfigured()).toBe(false);
	});

	it("keeps the Cloud offering off when the daemon turns it on", () => {
		const { result } = renderHook(() => useCloudGate(), { wrapper });

		expect(result.current.cloudEnabled).toBe(false);
		expect(result.current.localEnabled).toBe(true);
	});

	it("never offers to publish an artifact, and does not ask the control plane", async () => {
		const available = vi.spyOn(aoBridge.cloudShare, "available").mockResolvedValue(true);
		const { result } = renderHook(() => useShareAvailable(), { wrapper });
		await Promise.resolve();

		expect(result.current).toBe(false);
		expect(available).not.toHaveBeenCalled();
	});

	it("draws no sign-in row in the onboarding artwork", () => {
		render(
			<SchematicScene
				page="board"
				project="acme"
				cards={[]}
				sidebarCards={[]}
				boardKey="board"
				runId={0}
				pileCards={[]}
				pickerAgents={[]}
				selectedAgentId=""
				phone={null}
				phoneShown={false}
				githubShown={false}
				focus="overview"
			/>,
			{ wrapper },
		);

		expect(screen.getByText("Connect mobile")).toBeInTheDocument();
		expect(screen.queryByText("Sign in to Orchestrator Cloud")).toBeNull();
	});

	it("starts at Your tools with no welcome or account page", async () => {
		vi.spyOn(aoBridge.appState, "getFirstRunProjectPrompt").mockResolvedValue("pending");
		render(<FirstRunOnboarding />, { wrapper });

		expect(await screen.findByText("Step 1 of 1")).toBeInTheDocument();
		expect(await screen.findByRole("heading", { name: "Your tools" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Get started" })).toBeNull();
		expect(screen.queryByText("Continue with an account")).toBeNull();
		expect(screen.queryByRole("button", { name: "Create account" })).toBeNull();
	});

	it("never asks for a pasted sign-in link, and does not listen for a sign-in", async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		let emit: ((state: CloudSignInState) => void) | undefined;
		const listen = vi.spyOn(aoBridge.cloud, "onSignInState").mockImplementation((listener) => {
			emit = listener;
			return () => undefined;
		});
		const promptOpen = vi.spyOn(aoBridge.cloud, "setSignInLinkPromptOpen").mockImplementation(() => undefined);
		render(<CloudSignInLinkPrompt />, { wrapper });

		// Upstream shows the prompt once a sign-in has waited on the browser this long.
		act(() => emit?.({ phase: "waiting", startedAt: Date.now(), linkPrompt: true }));
		await act(async () => {
			vi.advanceTimersByTime(LINK_PROMPT_DELAY_MS + 1_000);
		});

		expect(screen.queryByRole("dialog")).toBeNull();
		expect(listen).not.toHaveBeenCalled();
		expect(promptOpen).not.toHaveBeenCalled();
		vi.useRealTimers();
		listen.mockRestore();
		promptOpen.mockRestore();
	});
});
