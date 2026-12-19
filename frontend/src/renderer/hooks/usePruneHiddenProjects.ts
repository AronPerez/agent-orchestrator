import { useEffect, useSyncExternalStore } from "react";
import { useSidebarOrderStore } from "../stores/sidebar-order-store";
import type { WorkspaceSummary } from "../types/workspace";
import { observeProjectGroupPruning, type ProjectGroupConfirmation, type RemoteProjectGroupConfirmations } from "../lib/workspace-project-receipts.fork";
import { hasOptimisticProjectRemovals, optimisticProjectRemovalsVersion, subscribeOptimisticProjectRemovals } from "./optimistic-project-removals";

/**
 * Forgets sidebar hides for projects removed outside this app (`ao project rm`,
 * another client), so adding the same folder again does not start hidden.
 * Only confirmed lists count: `projects` is the local and Cloud list once all
 * of it has loaded, and a remote host counts once its project list was read on
 * its current connection. Nothing is pruned while a removal is in flight, as
 * a failed one puts the project back.
 */
export function usePruneHiddenProjects({
	projects,
	remoteWorkspaces,
	remoteLoadedHostIds,
	groupOrderConfirmation,
	remoteGroupOrderConfirmations,
}: {
	projects: readonly WorkspaceSummary[] | undefined;
	remoteWorkspaces: readonly WorkspaceSummary[];
	remoteLoadedHostIds: readonly string[];
	groupOrderConfirmation?: ProjectGroupConfirmation;
	remoteGroupOrderConfirmations?: RemoteProjectGroupConfirmations;
}) {
	const removalVersion = useSyncExternalStore(subscribeOptimisticProjectRemovals, optimisticProjectRemovalsVersion);
	useEffect(() => {
		if (hasOptimisticProjectRemovals()) return;
		const remote = new Map(remoteLoadedHostIds.map((hostId) => [
			hostId,
			remoteWorkspaces.filter((workspace) => workspace.hostId === hostId).map((workspace) => workspace.id),
		]));
		useSidebarOrderStore.getState().pruneHiddenProjects({ projects, remote });
	}, [projects, remoteLoadedHostIds, remoteWorkspaces, removalVersion]);
	useEffect(() => observeProjectGroupPruning(groupOrderConfirmation, remoteGroupOrderConfirmations, (snapshot) => useSidebarOrderStore.getState().pruneGroupOrders(snapshot)), [groupOrderConfirmation, remoteGroupOrderConfirmations, removalVersion]);
}
