import { renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceSummary } from "../types/workspace";

const { remoteQuery, connected } = vi.hoisted(() => ({
	remoteQuery: vi.fn(),
	connected: { current: ["h_box"] as string[] },
}));
const localWorkspaces = [{ id: "shop", sessions: [{ id: "w-1" }] }] as unknown as WorkspaceSummary[];
const remoteWorkspaces = [{ id: "cloud", sessions: [{ id: "w-9" }] }] as unknown as WorkspaceSummary[];
vi.mock("./useDecisionInbox", () => ({ useDecisionBoard: () => ({ data: { servingHostId: "h_here" } }) }));
vi.mock("./useHostConnection", () => ({ useConnectedHosts: () => connected.current }));
vi.mock("./useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ isSuccess: true, isError: false, data: localWorkspaces }),
	useRemoteHostWorkspacesQuery: (hostId: string, options: { enabled?: boolean }) => remoteQuery(hostId, options),
}));

import { useDecisionMachine } from "./useDecisionSessionTarget";

beforeEach(() => {
	connected.current = ["h_box"];
	remoteQuery.mockReset().mockReturnValue({ isSuccess: true, isError: false, data: remoteWorkspaces });
});

describe("useDecisionMachine", () => {
	it("starts the read of a connected machine's workspaces for a call raised there", () => {
		const { result } = renderHook(() => useDecisionMachine({ hostId: "h_box", machineLabel: "box" }));
		expect(remoteQuery).toHaveBeenCalledWith("h_box", { enabled: true });
		expect(result.current).toEqual({ kind: "ready", host: "h_box", workspaces: remoteWorkspaces });
	});

	it("is still checking while that read is in flight, and says when it failed", () => {
		remoteQuery.mockReturnValue({ isSuccess: false, isError: false, data: undefined });
		const { result, rerender } = renderHook(() => useDecisionMachine({ hostId: "h_box", machineLabel: "box" }));
		expect(result.current).toEqual({ kind: "checking" });
		remoteQuery.mockReturnValue({ isSuccess: false, isError: true, data: undefined });
		rerender();
		expect(result.current).toEqual({ kind: "error" });
	});

	it("reads no other machine for a call raised on this one", () => {
		const { result } = renderHook(() => useDecisionMachine({ hostId: "h_here", machineLabel: "here" }));
		expect(remoteQuery).toHaveBeenCalledWith("h_here", { enabled: false });
		expect(result.current).toEqual({ kind: "ready", host: "local", workspaces: localWorkspaces });
	});

	it("reads nothing for a machine that is not connected, and names it", () => {
		connected.current = [];
		const { result } = renderHook(() => useDecisionMachine({ hostId: "h_box", machineLabel: "box" }));
		expect(remoteQuery).toHaveBeenCalledWith("h_box", { enabled: false });
		expect(result.current).toEqual({ kind: "offline", machine: "box" });
	});
});
