/**
 * Daemon-resolved offering gates.
 *
 * While settings are still loading (or the daemon predates the gates), cloud
 * stays off and local stays on, so the UI never flashes cloud affordances at
 * a deployment that may not have them. A fork build has no Cloud at all, even
 * where the daemon offers it: there is no way to sign in to use it.
 */

import { FORK_BUILD } from "../../shared/fork-build";
import { useSettings } from "./useSettings";

export interface CloudGate {
	/** Whether the cloud offering is available (user toggle or flag, plus a control plane). */
	cloudEnabled: boolean;
	/** Whether the local offering is available on this daemon. */
	localEnabled: boolean;
	/** Deployment client identity; empty when unset or still loading. */
	client: string;
	/** True until the first settings fetch settles, so callers can avoid
	 * rendering a local-only UI that flips once cloud turns out to be on. */
	loading: boolean;
}

export function useCloudGate(enabled = true): CloudGate {
	const { settings, isLoading } = useSettings(undefined, enabled);
	return {
		cloudEnabled: !FORK_BUILD && (settings?.cloudEnabled ?? false),
		localEnabled: settings?.localEnabled ?? true,
		client: settings?.client ?? "",
		loading: isLoading,
	};
}
