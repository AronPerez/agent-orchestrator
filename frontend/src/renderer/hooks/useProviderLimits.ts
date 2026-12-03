import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { apiErrorException } from "../lib/api-error-exception";
import { clientForSessionHost } from "../lib/host-clients";
import { LOCAL_HOST, type HostId } from "../lib/hosts";

/** The usage limits of a harness that has no saved accounts, from its own sign-in on that computer. */
export type ProviderLimits = components["schemas"]["ProviderLimits"];

const remoteHost = (hostId?: HostId) => (hostId && hostId !== LOCAL_HOST ? hostId : undefined);

export const providerLimitsQueryKeyFor = (hostId?: HostId) => {
	const host = remoteHost(hostId);
	return host ? ["provider-limits", "host", host] : ["provider-limits"];
};

export async function fetchProviderLimits(refresh = false, hostId?: HostId): Promise<ProviderLimits[]> {
	const { data, error, response } = await clientForSessionHost(remoteHost(hostId)).GET("/api/v1/usage/provider-limits", {
		params: { query: refresh ? { refresh: true } : {} },
	});
	// An older daemon on another host has no such route: there is nothing to show.
	if (response?.status === 404 || response?.status === 501) return [];
	if (error) throw apiErrorException(error);
	return data?.providers ?? [];
}

/** The daemon reuses a reading for five minutes, as it does for accounts. */
export function useProviderLimits(enabled = true, hostId?: HostId) {
	return useQuery({ queryKey: providerLimitsQueryKeyFor(hostId), queryFn: () => fetchProviderLimits(false, hostId), refetchInterval: 60_000, enabled });
}

/** Has the daemon read the limits again, ahead of its cache and any wait. */
export function useRefreshProviderLimits(hostId?: HostId) {
	const queryClient = useQueryClient();
	return async () => {
		queryClient.setQueryData(providerLimitsQueryKeyFor(hostId), await fetchProviderLimits(true, hostId));
	};
}
