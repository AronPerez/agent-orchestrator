import { fleetSessionKey } from "@aoagents/product-ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRouter, RouterContextProvider } from "@tanstack/react-router";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import type { FleetReturn } from "../hooks/useOpenFleetSession";
import { workspaceQueryKey, workspaceQueryOptions } from "../hooks/useWorkspaceQuery";
import { LOCAL_HOST } from "../lib/hosts";
import { FleetPage } from "./FleetPage";

const { fleetProps, getMock, navigateMock, realFleet, realQuery } = vi.hoisted(() => ({
	realFleet: { shown: false },
	realQuery: { used: false },
	getMock: vi.fn(),
	fleetProps: { current: undefined as undefined | {
		localHostId?: string;
		localWorkspaces: readonly WorkspaceSummary[];
		remoteWorkspaces?: readonly WorkspaceSummary[];
		remoteHosts?: readonly { hostId: string }[];
		remoteFailedHostIds?: readonly string[];
		remoteLoadedProjectHostIds?: readonly string[];
		remoteLoadedSessionHostIds?: readonly string[];
		onOpen: (session: WorkspaceSession, hostId?: string) => void;
	} },
	navigateMock: vi.fn(),
}));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...(await importOriginal<typeof import("@tanstack/react-router")>()),
	useNavigate: () => navigateMock,
}));

const localWorkspaces = [{ id: "local-project", name: "Local", path: "/local", sessions: [] }] as WorkspaceSummary[];
const remoteWorkspaces = [{ id: "remote-project", name: "Remote", path: "/remote", hostId: "build-box", sessions: [] }] as WorkspaceSummary[];
const store = (hostId?: string) => ({
	id: "store", name: "Store", path: "/store", hostId,
	sessions: [{ id: "store-214", workspaceId: "store", workspaceName: "Store", title: "Confirm tax rounding", provider: "codex", kind: "worker", status: "needs_input", updatedAt: "2026-12-24T12:00:00Z", prs: [], hostId }],
}) as WorkspaceSummary;

vi.mock("../hooks/useWorkspaceQuery", async (importOriginal) => {
	const original = await importOriginal<typeof import("../hooks/useWorkspaceQuery")>();
	return { ...original, useWorkspaceQuery: () => realQuery.used ? original.useWorkspaceQuery() : { data: localWorkspaces, isError: false } };
});
vi.mock("../lib/api-client", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/api-client")>()),
	apiClient: { GET: getMock },
	hasTrustedApiBaseUrl: () => true,
}));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false, loading: false, baseUrl: "" }) }));
vi.mock("../hooks/useCloudOrg", () => ({ useCloudOrg: () => ({ ready: false, isLoading: false }) }));

vi.mock("../hooks/useLocalHostId", () => ({ useLocalHostId: () => "h_local" }));

vi.mock("../lib/shell-context", () => ({
	useShellMaybe: () => ({
		remoteHosts: [{ hostId: "build-box", label: "Build box", status: "connected", url: "https://build-box.test" }],
		remoteWorkspaces,
		remoteFailedHostIds: ["failed-box"],
		remoteLoadedProjectHostIds: ["build-box"],
		remoteLoadedSessionHostIds: ["build-box"],
	}),
}));

vi.mock("./FleetOverview", async (importOriginal) => {
	const { FleetOverview: RealOverview } = await importOriginal<typeof import("./FleetOverview")>();
	return { FleetOverview: (props: typeof fleetProps.current) => {
		if (!props) return null;
		if (realFleet.shown) return <RealOverview {...props as Parameters<typeof RealOverview>[0]} />;
		fleetProps.current = props;
		return <button type="button" onClick={() => props.onOpen({ id: "worker", workspaceId: "remote-project", kind: "worker" } as WorkspaceSession, "build-box")}>Open remote worker</button>;
	} };
});

describe("FleetPage", () => {
	beforeEach(() => {
		realFleet.shown = false;
		realQuery.used = false;
		getMock.mockReset();
		window.localStorage.clear();
		localWorkspaces.splice(1);
		remoteWorkspaces.splice(1);
		fleetProps.current = undefined;
		navigateMock.mockReset();
	});

	it("passes the whole cached fleet to the overview and opens a session on its machine", () => {
		render(<FleetPage />);

		expect(screen.getByText("Fleet")).toBeInTheDocument();
		expect(fleetProps.current?.localWorkspaces).toEqual(localWorkspaces);
		expect(fleetProps.current?.localHostId).toBe("h_local");
		expect(fleetProps.current?.remoteWorkspaces).toEqual(remoteWorkspaces);
		expect(fleetProps.current?.remoteHosts).toEqual([expect.objectContaining({ hostId: "build-box" })]);
		expect(fleetProps.current).toMatchObject({
			remoteFailedHostIds: ["failed-box"],
			remoteLoadedProjectHostIds: ["build-box"],
			remoteLoadedSessionHostIds: ["build-box"],
		});

		fireEvent.click(screen.getByRole("button", { name: "Open remote worker" }));
		expect(navigateMock).toHaveBeenCalledWith({
			to: "/host/$hostId/project/$projectId/session/$sessionId",
			params: { hostId: "build-box", projectId: "remote-project", sessionId: "worker" },
		});
	});

	it.each<[string, Partial<FleetReturn>, boolean]>([
		["a chat opened from Fleet, with its filter", { filter: "action" }, true],
		["a chat opened directly", {}, false],
	])("returns once from %s to the exact machine", async (_name, view, filtered) => {
		realFleet.shown = true;
		localWorkspaces.push(store());
		remoteWorkspaces.push(store("build-box"));
		const fleetReturn: FleetReturn = { targetKey: fleetSessionKey("store", "build-box", "store-214"), query: "", groupBy: "manager", layout: "down", showArchived: false, ...view };
		const history = createMemoryHistory({ initialEntries: ["/"] });
		const router = createRouter({ history, routeTree: createRootRoute() });
		history.push("/fleet", { fleetReturn });
		const page = render(<RouterContextProvider router={router as never}><FleetPage /></RouterContextProvider>);

		const cards = screen.getAllByRole("treeitem", { name: /^Confirm tax rounding/ });
		await waitFor(() => expect(cards[1]).toHaveFocus());
		expect(cards[1]).toHaveAttribute("aria-selected", "true");
		expect(cards[0]).toHaveAttribute("aria-selected", "false");
		expect(screen.queryAllByRole("button", { name: "Clear Needs you filter" })).toHaveLength(filtered ? 1 : 0);
		expect(history.location.pathname).toBe("/fleet");
		expect(history.location.state.fleetReturn).toBeUndefined();

		page.unmount();
		render(<RouterContextProvider router={router as never}><FleetPage /></RouterContextProvider>);
		for (const card of screen.getAllByRole("treeitem", { name: /^Confirm tax rounding/ })) expect(card).toHaveAttribute("aria-selected", "false");
	});

	describe("with this computer's own list read for real", () => {
		const leadKey = fleetSessionKey("store", LOCAL_HOST, "lead");
		const folds = JSON.stringify({ [leadKey]: true });
		const answer = (data: { projects: object[]; sessions: object[] } | undefined) => getMock.mockImplementation(async (path: string) =>
			data ? { data: path === "/api/v1/projects" ? { projects: data.projects } : { sessions: data.sessions } } : { error: { message: "not yet" } });
		const lead = (displayName = "Checkout release") => ({
			projects: [{ id: "store", name: "Store", path: "/store", kind: "single_repo" }],
			sessions: [{ id: "lead", projectId: "store", displayName, kind: "orchestrator", harness: "codex", status: "working", activity: { state: "active" }, isTerminated: false, createdAt: "2026-12-24T12:00:00Z", updatedAt: "2026-12-24T12:00:00Z", prs: [] }],
		});
		const worker = () => screen.getByRole("treeitem", { name: /^Confirm tax rounding/ });
		const comeBack = (client: QueryClient) => {
			realFleet.shown = true;
			realQuery.used = true;
			window.localStorage.setItem("ao.fleet.branch-state.v1", folds);
			const onBuildBox = store("build-box");
			remoteWorkspaces.push({ ...onBuildBox, sessions: onBuildBox.sessions.map((session) => ({ ...session, parentHostId: "h_local", parentSessionId: "lead" })) });
			const history = createMemoryHistory({ initialEntries: ["/"] });
			const router = createRouter({ history, routeTree: createRootRoute() });
			history.push("/fleet", { fleetReturn: { targetKey: fleetSessionKey("store", "build-box", "store-214"), query: "", groupBy: "manager", layout: "down", showArchived: false } });
			render(<QueryClientProvider client={client}><RouterContextProvider router={router as never}><FleetPage /></RouterContextProvider></QueryClientProvider>);
		};
		const newClient = () => new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
		const readAgain = (client: QueryClient) => act(() => client.refetchQueries({ queryKey: workspaceQueryKey }));

		it("waits out a failed first read, then opens the local manager's saved fold once", async () => {
			const client = newClient();
			answer(undefined);
			comeBack(client);
			expect(await screen.findByRole("alert")).toBeInTheDocument();
			expect(worker()).toHaveAttribute("aria-selected", "false");

			answer(lead());
			await readAgain(client);
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(worker()).toHaveAttribute("aria-selected", "true");
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();
			expect(window.localStorage.getItem("ao.fleet.branch-state.v1")).toBe(folds);

			act(() => screen.getByRole("treeitem", { name: /^Checkout release/ }).focus());
			answer(lead("Checkout release, renamed"));
			await readAgain(client);
			expect(await screen.findByRole("treeitem", { name: /^Checkout release, renamed/ })).toHaveFocus();
			expect(worker()).toHaveAttribute("aria-selected", "true");
		});

		it("leaves the person where they went when the list recovers after they moved on", async () => {
			const client = newClient();
			answer(undefined);
			comeBack(client);
			await screen.findByRole("alert");
			fireEvent.pointerDown(document.body);
			answer(lead());
			await readAgain(client);
			expect(await screen.findByRole("treeitem", { name: /^Checkout release/ })).toHaveAttribute("aria-expanded", "false");
			expect(screen.queryByRole("group", { name: "Selected session" })).not.toBeInTheDocument();
		});

		it("goes to the worker at once when the list is loaded and empty", async () => {
			answer({ projects: [], sessions: [] });
			comeBack(newClient());
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(worker()).toHaveAttribute("aria-selected", "true");
		});

		it("opens the saved fold on an ordinary first read, and a later failed read moves nothing", async () => {
			const client = newClient();
			answer(lead());
			comeBack(client);
			await waitFor(() => expect(worker()).toHaveFocus());
			answer(undefined);
			await readAgain(client);
			expect(await screen.findByRole("alert")).toBeInTheDocument();
			expect(worker()).toHaveFocus();
		});

		it("goes to the worker at once over an earlier copy whose last read failed", async () => {
			const client = newClient();
			answer(lead());
			await client.fetchQuery(workspaceQueryOptions);
			answer(undefined);
			await client.fetchQuery({ ...workspaceQueryOptions, staleTime: 0, retry: false }).catch(() => undefined);
			comeBack(client);
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(screen.getByRole("alert")).toBeInTheDocument();
		});

		describe("with Needs you on and nobody waiting", () => {
			const fleet = () => within(screen.getByRole("region", { name: "Session fleet" }));
			const choose = async (submenu: RegExp, item: RegExp) => {
				fireEvent.contextMenu(screen.queryByRole("tree") ?? fleet().getByRole("heading").parentElement!);
				await userEvent.click(await screen.findByRole("menuitem", { name: submenu }));
				await userEvent.click(within(await screen.findByRole("menu", { name: submenu })).getByRole("menuitemradio", { name: item }));
			};
			const open = (client: QueryClient) => {
				realFleet.shown = true;
				realQuery.used = true;
				render(<QueryClientProvider client={client}><FleetPage /></QueryClientProvider>);
			};
			const expectAllClear = async () => {
				expect(await fleet().findByRole("heading", { name: "Nothing needs you" })).toBeInTheDocument();
				expect(fleet().getByText(/^1 session is working\./)).toBeInTheDocument();
				expect(fleet().queryByText(/This computer/)).not.toBeInTheDocument();
			};
			const expectNoAllClear = (warning: string) => {
				expect(fleet().getByRole("heading", { name: "No sessions here" })).toBeInTheDocument();
				expect(fleet().getByText(warning)).toBeInTheDocument();
				expect(fleet().queryByText(/Nothing needs you|working/)).not.toBeInTheDocument();
			};

			it("names this computer after a failed refresh, in both groupings, until a refresh succeeds", async () => {
				const client = newClient();
				answer(lead());
				open(client);
				await screen.findByRole("treeitem", { name: /^Checkout release/ });
				await choose(/^Statuses/, /^Needs you/);
				await expectAllClear();

				answer(undefined);
				await readAgain(client);
				expect(await screen.findByRole("alert")).toHaveTextContent("Could not refresh sessions. Showing the last snapshot.");
				for (const grouping of [/^By status/, /^By manager/]) {
					await choose(/^Group sessions/, grouping);
					expectNoAllClear("This computer · Could not refresh sessions. Showing the last snapshot.");
				}

				answer(lead());
				await readAgain(client);
				await expectAllClear();

				answer(undefined);
				await readAgain(client);
				await userEvent.click(screen.getByRole("button", { name: "View all sessions" }));
				expect(screen.getByRole("treeitem", { name: /^Checkout release/ })).toBeInTheDocument();
			});

			it("does not speak of a snapshot when the first read failed", async () => {
				const client = newClient();
				answer(undefined);
				open(client);
				expect(await screen.findByRole("alert")).toHaveTextContent(/^Could not load sessions\.$/);
				await choose(/^Statuses/, /^Needs you/);
				expectNoAllClear("This computer · Could not load sessions.");

				answer(lead());
				await readAgain(client);
				await expectAllClear();
				expect(screen.queryByRole("alert")).not.toBeInTheDocument();
			});

			it("speaks of a snapshot when an empty list had loaded before the refresh failed", async () => {
				const client = newClient();
				answer({ projects: [], sessions: [] });
				open(client);
				await waitFor(() => expect(client.getQueryData(workspaceQueryKey)).toEqual([]));
				expect(screen.queryByRole("alert")).not.toBeInTheDocument();

				answer(undefined);
				await readAgain(client);
				expect(await screen.findByRole("alert")).toHaveTextContent("Could not refresh sessions. Showing the last snapshot.");
				await choose(/^Statuses/, /^Needs you/);
				expectNoAllClear("This computer · Could not refresh sessions. Showing the last snapshot.");
			});
		});
	});
});
