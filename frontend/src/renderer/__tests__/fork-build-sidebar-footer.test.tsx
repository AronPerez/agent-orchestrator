import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CloudAccount } from "../../shared/cloud-account";

vi.mock("../../shared/fork-build", () => ({ FORK_BUILD: true }));
const daemon = vi.hoisted(() => ({ cloudEnabled: true }));
vi.mock("../lib/platform", () => ({
	isLinuxPlatform: () => false,
	isMacPlatform: () => true,
	isWindowsPlatform: () => false,
}));
vi.mock("../hooks/useSettings", () => ({
	useSettings: () => ({
		settings: {
			defaultSessionMode: "tui",
			harnessDefaults: {},
			chatHarnesses: [],
			client: "",
			localEnabled: true,
			cloudEnabled: daemon.cloudEnabled,
			cloudControlPlaneUrl: "https://cloud.example.test",
			trackerIntakeEnabled: false,
		},
		isLoading: false,
		error: null,
	}),
}));
vi.mock("../lib/api-client", () => ({
	apiClient: {
		GET: vi.fn().mockResolvedValue({ data: undefined, error: undefined }),
		POST: vi.fn().mockResolvedValue({ data: undefined, error: undefined }),
	},
	hasTrustedApiBaseUrl: () => false,
	apiErrorMessage: () => "Request failed",
}));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...(await importOriginal<typeof import("@tanstack/react-router")>()),
	useNavigate: () => vi.fn(),
	useParams: () => ({}),
	useRouterState: ({ select }: { select: (state: { location: { pathname: string } }) => unknown }) =>
		select({ location: { pathname: "/" } }),
}));

async function loadSidebar() {
	const [{ QueryClient, QueryClientProvider }, { Sidebar }, { SidebarProvider }, { TooltipProvider }, { aoBridge }, { isCloudSignInConfigured, useCloudSession }] = await Promise.all([
		import("@tanstack/react-query"),
		import("../components/Sidebar"),
		import("../components/ui/sidebar"),
		import("../components/ui/tooltip"),
		import("../lib/bridge"),
		import("../lib/cloud-session"),
	]);
	return { QueryClient, QueryClientProvider, Sidebar, SidebarProvider, TooltipProvider, aoBridge, isCloudSignInConfigured, useCloudSession };
}

let runtime: Awaited<ReturnType<typeof loadSidebar>>;

beforeEach(async () => {
	vi.resetModules();
	runtime = await loadSidebar();
	window.localStorage.clear();
	daemon.cloudEnabled = true;
	vi.spyOn(runtime.aoBridge.cloud, "signIn");
	vi.spyOn(runtime.aoBridge.cloud, "signOut");
});
afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
});

function renderSidebar(initialOpen = true) {
	const { QueryClient, QueryClientProvider, Sidebar, SidebarProvider, TooltipProvider } = runtime;
	const noop = vi.fn().mockResolvedValue(undefined);
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(
		<QueryClientProvider client={client}>
			<TooltipProvider>
				<SidebarProvider defaultOpen={initialOpen}>
					<Sidebar
						workspaces={[]}
						onCloneProject={noop}
						onCreateProject={noop}
						onInitializeProject={noop}
						onRemoveProject={noop}
						onCreateRemoteProject={noop}
						onInitializeRemoteProject={noop}
					/>
				</SidebarProvider>
			</TooltipProvider>
		</QueryClientProvider>,
	);
	return client;
}

function expectForkFooter() {
	const footer = document.querySelector('[data-sidebar="footer"]') as HTMLElement;
	expect(within(footer).queryByLabelText("Sign in")).toBeNull();
	expect(within(footer).queryByLabelText(/^Signed in as/)).toBeNull();
	expect(within(footer).queryByText("Ada Park")).toBeNull();
	expect(footer.querySelectorAll('button[aria-label="Settings"]')).toHaveLength(2);
	expect(within(footer).getByTestId("footer-mobile-menu")).toBeInTheDocument();
	expect(screen.queryByRole("button", { name: /sign in/i, hidden: true })).toBeNull();
	expect(footer.querySelector('[data-ao-target="cloud-sign-in"]')).toBeNull();
	expect(runtime.isCloudSignInConfigured()).toBe(false);
	expect(runtime.aoBridge.cloud.signIn).not.toHaveBeenCalled();
	expect(runtime.aoBridge.cloud.signOut).not.toHaveBeenCalled();
}

describe("a fork sidebar footer offers no Cloud sign-in", () => {
	it("keeps Settings and no sign-in while loading", async () => {
		let finishLoading!: (session: null) => void;
		const getSession = vi.spyOn(runtime.aoBridge.cloud, "getSession").mockReturnValue(new Promise((resolve) => {
			finishLoading = resolve;
		}));
		const client = renderSidebar();
		await waitFor(() => expect(getSession).toHaveBeenCalled());
		const cloudSession = renderHook(() => runtime.useCloudSession());
		expect(cloudSession.result.current.status).toBe("loading");
		expect(cloudSession.result.current.configured).toBe(false);
		expectForkFooter();
		await act(async () => finishLoading(null));
		await waitFor(() => expect(cloudSession.result.current.status).toBe("unauthenticated"));
		expectForkFooter();
		client.clear();
	});

	it.each([
		{ state: "signed out", status: "unauthenticated" as const, cloudEnabled: true, initialOpen: true },
		{ state: "signed out", status: "unauthenticated" as const, cloudEnabled: true, initialOpen: false },
		{ state: "signed out without Cloud execution", status: "unauthenticated" as const, cloudEnabled: false, initialOpen: true },
		{ state: "signed in", status: "authenticated" as const, cloudEnabled: true, initialOpen: true },
		{ state: "signed in", status: "authenticated" as const, cloudEnabled: true, initialOpen: false },
		{ state: "signed in without Cloud execution", status: "authenticated" as const, cloudEnabled: false, initialOpen: true },
	])("keeps sign-in and the account out of the footer while $state (open: $initialOpen)", async ({ status, cloudEnabled, initialOpen }) => {
		daemon.cloudEnabled = cloudEnabled;
		const account: CloudAccount | null = status === "authenticated" ? {
			authProvider: "workos",
			user: { id: "test-user", email: "ada@example.com", displayName: "Ada Park" },
			storedAt: "2026-12-16T00:00:00Z",
		} : null;
		let sessionChanged!: (session: CloudAccount | null) => void;
		vi.spyOn(runtime.aoBridge.cloud, "getSession").mockResolvedValue(account);
		vi.spyOn(runtime.aoBridge.cloud, "onSessionChanged").mockImplementation((listener) => {
			sessionChanged = listener;
			return () => undefined;
		});
		const client = renderSidebar(initialOpen);
		const cloudSession = renderHook(() => runtime.useCloudSession());
		await act(async () => sessionChanged(account));
		await waitFor(() => expect(cloudSession.result.current.status).toBe(status));
		expect(cloudSession.result.current.configured).toBe(false);
		expectForkFooter();
		client.clear();
	});
});
