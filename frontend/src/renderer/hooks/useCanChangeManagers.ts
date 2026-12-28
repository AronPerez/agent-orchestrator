import { useQueries } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { getApiBaseUrl, subscribeApiBaseUrl } from "../lib/api-client";
import { clientForSessionHost } from "../lib/host-clients";
import { queryClient } from "../lib/query-client";

/** One project on one computer, with any session in it whose manager could be changed. */
export type ManagedProject = { key: string; projectId: string; hostId?: string; sessionId: string };

/**
 * The projects in which this app may change managers. Asked once for each, because access can be
 * limited to a project, and before anybody opens a menu, so the menu does not grow while open.
 * An older service does not know the call and answers with an error.
 */
export function useCanChangeManagers(projects: readonly ManagedProject[]): ReadonlySet<string> {
	const localService = useSyncExternalStore(subscribeApiBaseUrl, getApiBaseUrl);
	const answers = useQueries({
		queries: projects.map(({ projectId, hostId, sessionId }) => ({
			queryKey: ["can-change-managers", hostId ?? localService, projectId],
			queryFn: async () => {
				const { data } = await clientForSessionHost(hostId).POST("/api/v1/access/check", {
					body: { method: "PUT", path: `/api/v1/sessions/${encodeURIComponent(sessionId)}/manager` },
				});
				return data?.allowed === true;
			},
			enabled: Boolean(hostId || localService),
			retry: false,
			staleTime: 60_000,
		})),
	}, queryClient);
	return new Set(projects.filter((_, index) => answers[index]?.data).map(({ key }) => key));
}
