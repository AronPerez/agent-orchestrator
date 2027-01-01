import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useSyncExternalStore } from "react";
import type { components } from "../../api/schema";
import { getApiBaseUrl, subscribeApiBaseUrl } from "../lib/api-client";
import { clientForSessionHost } from "../lib/host-clients";
import type { OrchestratorTarget } from "./useProjectBot";

export type FollowUpInput = components["schemas"]["CreateProjectFollowUpRequest"];
export type FollowUpChange = components["schemas"]["EditProjectFollowUpRequest"];

const neverChanges = () => () => {};
const noService = () => "";

/** Creating and editing reminders and watches, once the orchestrator's service says it can; an older one is asked again now and then. */
export function useFollowUpsManage(projectId: string, { hostId }: OrchestratorTarget, enabled: boolean, listKey: QueryKey) {
	const queryClient = useQueryClient();
	const localService = useSyncExternalStore(enabled ? subscribeApiBaseUrl : neverChanges, enabled ? getApiBaseUrl : noService);
	const capability = useQuery({
		queryKey: ["follow-ups-manage", hostId ?? localService],
		queryFn: async () => {
			const { data } = await clientForSessionHost(hostId).GET("/api/v1/coordination/capabilities");
			return data?.capabilities.includes("follow-ups-manage") === true;
		},
		enabled,
		retry: false,
		staleTime: 60_000,
		refetchInterval: (query) => (query.state.data ? false : 60_000),
	});
	const can = enabled && capability.data === true;
	const key = useRef(listKey);
	key.current = listKey;
	return useMemo(() => {
		const settled = !enabled || capability.isFetched;
		if (!can) return { settled };
		const save = async (request: () => Promise<{ error?: unknown }>) => {
			const { error } = await request();
			await queryClient.invalidateQueries({ queryKey: key.current });
			if (error) throw error;
		};
		return {
			settled,
			create: (body: FollowUpInput) => save(() => clientForSessionHost(hostId).POST("/api/v1/projects/{id}/follow-ups", { params: { path: { id: projectId } }, body })),
			edit: (followUpId: string, body: FollowUpChange) => save(() => clientForSessionHost(hostId).PATCH("/api/v1/projects/{id}/follow-ups/{followUpId}", { params: { path: { id: projectId, followUpId } }, body })),
		};
	}, [can, capability.isFetched, enabled, hostId, projectId, queryClient]);
}
