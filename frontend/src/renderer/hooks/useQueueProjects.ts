import { useMemo } from "react";
import { canQueue } from "../lib/backlog-projects";
import { useShellMaybe } from "../lib/shell-context";
import type { WorkspaceSummary } from "../types/workspace";
import { useWorkspaceQuery } from "./useWorkspaceQuery";

export type QueueProject = {
	/** Unique across machines: a project id is only unique on its own. */
	key: string;
	/** Absent for this computer. */
	hostId?: string;
	hostLabel?: string;
	/** The machine is not connected, so nothing about its queue is known. */
	offline: boolean;
	workspace: WorkspaceSummary;
};

/** Every project that can queue work, on this computer and on saved machines. */
export function useQueueProjects() {
	const local = useWorkspaceQuery();
	const shell = useShellMaybe();
	const projects = useMemo(() => {
		const here = (local.data ?? []).filter(canQueue).map((workspace): QueueProject => ({ key: `local:${workspace.id}`, offline: false, workspace }));
		const hosts = shell?.remoteHosts ?? [];
		const there = (shell?.remoteWorkspaces ?? []).filter(canQueue).flatMap((workspace): QueueProject[] => {
			const host = hosts.find((candidate) => candidate.hostId === workspace.hostId);
			return host ? [{ key: `${host.hostId}:${workspace.id}`, hostId: host.hostId, hostLabel: host.label, offline: host.status !== "connected", workspace }] : [];
		});
		// This computer first, then each saved machine in its saved order.
		const order = new Map(hosts.map((host, index) => [host.hostId, index]));
		return [...here, ...there.sort((a, b) => (order.get(a.hostId!) ?? 0) - (order.get(b.hostId!) ?? 0))];
	}, [local.data, shell?.remoteHosts, shell?.remoteWorkspaces]);
	return { projects, loading: local.isPending, failed: local.isError };
}
