import { useQueries } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { getApiBaseUrl, subscribeApiBaseUrl } from "../lib/api-client";
import { clientForSessionHost } from "../lib/host-clients";
import { LOCAL_HOST } from "../lib/hosts";
import { queryClient } from "../lib/query-client";

/**
 * The computers whose service starts a session for a manager. An older one would ignore the
 * manager and start the session without it. Asked before anybody opens a menu, so the menu
 * does not grow while open.
 */
export function useCanStartForManagers(machineIds: readonly string[]): ReadonlySet<string> {
	const localService = useSyncExternalStore(subscribeApiBaseUrl, getApiBaseUrl);
	const answers = useQueries({
		queries: machineIds.map((machineId) => {
			const hostId = machineId === LOCAL_HOST ? undefined : machineId;
			return {
				queryKey: ["can-start-for-managers", hostId ?? localService],
				queryFn: async () => {
					const { data } = await clientForSessionHost(hostId).GET("/api/v1/coordination/capabilities");
					return data?.capabilities.includes("spawn-manager") === true;
				},
				enabled: Boolean(hostId || localService),
				retry: false,
				staleTime: 60_000,
			};
		}),
	}, queryClient);
	return new Set(machineIds.filter((_, index) => answers[index]?.data));
}
