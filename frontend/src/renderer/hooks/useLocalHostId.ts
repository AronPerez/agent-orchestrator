import { useQuery } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { apiClient } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { useShellMaybe } from "../lib/shell-context";

type Identity = components["schemas"]["IdentityResponse"];

/** Reset by useDaemonStatus when a different daemon takes over. */
export const localHostIdentityQueryKey = ["local-host-identity"] as const;

// The first two waits are short so that a session link, which waits 15 seconds, sees another try.
const FAILED_READ_RETRY_MS = 5_000;
const MAX_FAILED_READ_RETRY_MS = 60_000;

/**
 * This computer's stable daemon host ID. Session lineage from other machines
 * names local parents by this ID, while the renderer calls this machine `local`.
 * Undefined until loaded or when the daemon cannot answer; a failed read is
 * tried again, less and less often, until it succeeds.
 */
export function useLocalHostId(enabled = true): string | undefined {
	// Null in the shell itself, which passes its daemon's readiness as `enabled`.
	const daemonStatus = useShellMaybe()?.daemonStatus;
	return useQuery<Identity & { errorsBeforeAnswer?: number }>({
		queryKey: localHostIdentityQueryKey,
		enabled: enabled && (!daemonStatus || daemonStatus.state === "ready"),
		retry: false,
		refetchInterval: (query) => {
			if (query.state.status !== "error") return false;
			const failures = query.state.errorUpdateCount - (query.state.data?.errorsBeforeAnswer ?? 0);
			return Math.min(FAILED_READ_RETRY_MS * 2 ** Math.max(0, failures - 2), MAX_FAILED_READ_RETRY_MS);
		},
		staleTime: Infinity,
		queryFn: async ({ client, signal }) => {
			const { data, error } = await apiClient.GET("/api/v1/identity", { signal });
			if (error || !data) throw apiErrorException(error);
			// Counted from the last answer, so a new outage starts with short waits again.
			return { ...data, errorsBeforeAnswer: client.getQueryState(localHostIdentityQueryKey)?.errorUpdateCount };
		},
	}).data?.hostId;
}
