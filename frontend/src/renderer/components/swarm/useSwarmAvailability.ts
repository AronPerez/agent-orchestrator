import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { useProjectSettingsQuery } from "../../hooks/useProjectSettingsQuery";
import { useLatestCallback } from "../../hooks/useStable";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import type { WorkspaceSession } from "../../types/workspace";

// An id no session has, so asking about its task only shows whether the route exists.
const PROBE_SESSION_ID = "swarm-route-probe";

/**
 * "never" leaves no way to start a swarm here; "loading" is not known yet. A read
 * that failed for good leaves it "ready": the send then asks again, see `confirm`.
 */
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
}) {
	const { t } = useTranslation();
	// With none running, the project's setting says what Start would open.
	const settings = useProjectSettingsQuery(projectId, hostId, enabled && !orchestrator).query;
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
	const terminal = orchestrator ? orchestrator.mode === "tui" : settings.data?.config?.sessionInterface === "tui";
	// A read that gave up has answered too.
	const answered = (route.data || route.isError) && (orchestrator || settings.data || settings.isError);
	let availability: SwarmAvailability = answered ? "ready" : "loading";
	if (!enabled || route.data === false || terminal) availability = "never";

	/** Throws unless a send may go ahead: no orchestrator is started on a setting not just read. */
	const confirm = useLatestCallback(async () => {
		if (route.isError && (await route.refetch({ throwOnError: true })).data === false) throw new Error();
		if (orchestrator) return;
		const { data } = await settings.refetch({ throwOnError: true });
		if (data?.config?.sessionInterface === "tui") throw new Error(t("swarm.terminalOrchestrator"));
	});

	return { availability, terminal, confirm };
}
