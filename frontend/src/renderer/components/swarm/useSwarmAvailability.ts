import { useQuery } from "@tanstack/react-query";
import { useProjectSettingsQuery } from "../../hooks/useProjectSettingsQuery";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import type { WorkspaceSession } from "../../types/workspace";

// An id no session has, so asking about its task only shows whether the route exists.
const PROBE_SESSION_ID = "swarm-route-probe";

/** "never" leaves no way to start a swarm here; "loading" is not known yet. */
export type SwarmAvailability = "never" | "loading" | "ready";

/**
 * Whether a swarm can be started here: the orchestrator has to be a Chat one and
 * the service has to know the task route.
 */
export function useSwarmAvailability({ enabled, hostId, projectId, orchestrator }: {
	enabled: boolean;
	hostId?: string;
	projectId: string;
	orchestrator: WorkspaceSession | undefined;
}): SwarmAvailability {
	// With none running, the project's setting says what Start would open.
	const settings = useProjectSettingsQuery(projectId, hostId, enabled && !orchestrator).query.data;
	const route = useQuery({
		queryKey: ["swarm-task-route", hostId ?? LOCAL_HOST],
		enabled,
		staleTime: Infinity,
		queryFn: async () => {
			const { error, response } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/task", {
				params: { path: { sessionId: PROBE_SESSION_ID } },
			});
			return !(response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND");
		},
	});
	const terminal = orchestrator ? orchestrator.mode === "tui" : settings?.config?.sessionInterface === "tui";
	if (!enabled || route.data === false || terminal) return "never";
	return route.data && (orchestrator || settings) ? "ready" : "loading";
}
