import { useQuery } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { apiClient } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { useShellMaybe } from "../lib/shell-context";

type Identity = components["schemas"]["IdentityResponse"];

/** Reset by useDaemonStatus when a different daemon takes over. */
export const localHostIdentityQueryKey = ["local-host-identity"] as const;

// Short enough for a session link, which waits 15 seconds, to see a second try.
const FAILED_READ_RETRY_MS = 5_000;

/**
 * This computer's stable daemon host ID. Session lineage from other machines
 * names local parents by this ID, while the renderer calls this machine `local`.
 * Undefined until loaded or when the daemon cannot answer; a failed read is
 * tried again until it succeeds.
 */
export function useLocalHostId(enabled = true): string | undefined {
	// Null in the shell itself, which passes its daemon's readiness as `enabled`.
	const daemonStatus = useShellMaybe()?.daemonStatus;
	return useQuery<Identity>({
		queryKey: localHostIdentityQueryKey,
		enabled: enabled && (!daemonStatus || daemonStatus.state === "ready"),
		retry: false,
		refetchInterval: (query) => query.state.status === "error" ? FAILED_READ_RETRY_MS : false,
		staleTime: Infinity,
		queryFn: async ({ signal }) => {
			const { data, error } = await apiClient.GET("/api/v1/identity", { signal });
			if (error || !data) throw apiErrorException(error);
			return data;
		},
	}).data?.hostId;
}
