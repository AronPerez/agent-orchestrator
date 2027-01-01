import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { sessionUiKey } from "../lib/hosts";
import { opensInPanel } from "../lib/session-panel";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { useCloudCp } from "./useCloudCp";
import { useCloudOrg } from "./useCloudOrg";
import { toCloudWorkspaceSession, useCloudProjectsQuery, useCloudSessionsQuery, useSharedCloudWorkspacesQuery, useRemoteWorkspaces, workspaceQueryOptions } from "./useWorkspaceQuery";

const NO_SESSIONS: WorkspaceSession[] = [];

// Selects only the given ids, so other sessions' activity never redraws the caller.
export function useSessionTabSessions(ids: readonly string[]): { sessions: readonly WorkspaceSession[]; pending: boolean } {
	const key = ids.join("\n");
	const select = useMemo(() => {
		const wanted = new Set(key ? key.split("\n") : []);
		return (workspaces: WorkspaceSummary[]) => {
			const found = workspaces.flatMap((workspace) => workspace.sessions.filter((session) => wanted.has(sessionUiKey(session.id, session.hostId ?? workspace.hostId)) && opensInPanel(session)));
			return found.length > 0 ? found : NO_SESSIONS;
		};
	}, [key]);
	const local = useQuery({ ...workspaceQueryOptions, select, enabled: ids.length > 0 });
	const remote = useRemoteWorkspaces({ enabled: ids.some((id) => id.startsWith("remote:")) });
	const localSessions = useMemo(() => {
		const extra = select(remote.data);
		return extra.length > 0 ? [...(local.data ?? NO_SESSIONS), ...extra] : local.data ?? NO_SESSIONS;
	}, [local.data, remote.data, select]);
	const needsCloud = ids.length > 0 && local.data !== undefined && ids.some((id) => !id.startsWith("remote:") && !localSessions.some((session) => sessionUiKey(session.id, session.hostId) === id));
	const cloudProjects = useCloudProjectsQuery({ enabled: needsCloud, subscribed: needsCloud });
	const cloudSessions = useCloudSessionsQuery({ enabled: needsCloud, subscribed: needsCloud });
	const shared = useSharedCloudWorkspacesQuery({ enabled: needsCloud, subscribed: needsCloud });
	const { org, ready } = useCloudOrg();
	const { loading: cloudLoading } = useCloudCp();
	const sessions = useMemo(() => {
		if (!needsCloud || !ready) return localSessions;
		const wanted = new Set(key.split("\n"));
		const found = new Set(localSessions.map((session) => sessionUiKey(session.id, session.hostId)));
		const extra: WorkspaceSession[] = [];
		if (org?.id && cloudProjects.data && cloudSessions.data) {
			for (const session of cloudSessions.data) {
				if (!wanted.has(session.id) || found.has(session.id)) continue;
				const project = cloudProjects.data.find((candidate) => candidate.id === session.projectId);
				if (!project) continue;
				const tab = toCloudWorkspaceSession(session, project, org.id);
				if (!opensInPanel(tab)) continue;
				found.add(session.id);
				extra.push(tab);
			}
		}
		for (const session of (shared.data ?? []).flatMap((workspace) => workspace.sessions)) {
			if (!wanted.has(session.id) || found.has(session.id) || !opensInPanel(session)) continue;
			found.add(session.id);
			extra.push(session);
		}
		return extra.length > 0 ? [...localSessions, ...extra] : localSessions;
	}, [cloudProjects.data, cloudSessions.data, key, localSessions, needsCloud, org?.id, ready, shared.data]);
	return { sessions, pending: ids.length > 0 && (local.data === undefined || (ids.some((id) => id.startsWith("remote:")) && remote.pendingHostIds.length > 0) || (needsCloud && (cloudLoading || (ready && [cloudProjects, cloudSessions, shared].some((list) => list.data === undefined))))) };
}
