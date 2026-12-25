import { fleetSessionKey } from "@aoagents/product-ui";
import { createMemoryHistory, createRootRoute, createRouter, RouterContextProvider } from "@tanstack/react-router";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import type { FleetReturn } from "../hooks/useOpenFleetSession";
import { FleetPage } from "./FleetPage";

const { fleetProps, navigateMock, realFleet } = vi.hoisted(() => ({
	realFleet: { shown: false },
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

vi.mock("../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ data: localWorkspaces, isError: false }),
}));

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
});
