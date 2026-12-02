import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, it } from "vitest";
import { hiddenProjectKey, useSidebarOrderStore } from "../stores/sidebar-order-store";
import type { WorkspaceSummary } from "../types/workspace";
import { clearOptimisticProjectRemoval, trackOptimisticProjectRemoval } from "./optimistic-project-removals";
import { usePruneHiddenProjects } from "./usePruneHiddenProjects";

const project = (id: string, hostId?: string): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions: [], ...(hostId ? { hostId } : {}) });
const m4Gone = hiddenProjectKey({ id: "gone", hostId: "m4" });

beforeEach(() => {
	window.localStorage.clear();
	useSidebarOrderStore.setState({ hiddenProjectKeys: ["alpha", "gone", m4Gone] });
});

afterEach(() => clearOptimisticProjectRemoval("beta"));

it("forgets hides for projects removed outside the app once their lists are confirmed", () => {
	const { rerender } = renderHook((props: Parameters<typeof usePruneHiddenProjects>[0]) => usePruneHiddenProjects(props), {
		initialProps: { projects: undefined, remoteWorkspaces: [], remoteLoadedHostIds: [] } as Parameters<typeof usePruneHiddenProjects>[0],
	});
	// Nothing is confirmed yet: a list still loading lists no projects.
	expect(useSidebarOrderStore.getState().hiddenProjectKeys).toEqual(["alpha", "gone", m4Gone]);

	rerender({ projects: [project("alpha")], remoteWorkspaces: [project("web", "m4")], remoteLoadedHostIds: ["m4"] });
	expect(useSidebarOrderStore.getState().hiddenProjectKeys).toEqual(["alpha"]);
});

it("waits while a project removal is in flight, since it can roll back", () => {
	trackOptimisticProjectRemoval("beta");
	renderHook(() => usePruneHiddenProjects({ projects: [project("alpha")], remoteWorkspaces: [], remoteLoadedHostIds: [] }));
	expect(useSidebarOrderStore.getState().hiddenProjectKeys).toEqual(["alpha", "gone", m4Gone]);
});
