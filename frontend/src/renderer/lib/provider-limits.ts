import type { TFunction } from "i18next";
import type { ProviderLimits } from "../hooks/useProviderLimits";

export const PROVIDER_LIMITS_NAME: Record<ProviderLimits["harness"], string> = { agy: "Agy" };

/** Whether there is anything to say about this harness's limits at all. */
export function providerLimitsShown(limits: ProviderLimits): boolean {
	return limits.state !== "not_installed";
}

export type ProviderLimitsIssue = {
	text: string;
	/** The CLI's own account of the failure. */
	detail?: string;
	/** A check that failed on its own clears by itself: no warning for it. */
	needsUser: boolean;
};

/** Why a harness's limits are missing or old, in plain words; null when they are current. */
export function providerLimitsIssue(limits: ProviderLimits, t: TFunction): ProviderLimitsIssue | null {
	const provider = PROVIDER_LIMITS_NAME[limits.harness];
	const detail = limits.problem || undefined;
	switch (limits.state) {
		case "ok":
		case "not_installed":
			return null;
		case "signed_out":
			return { text: t("usage.limits.signedOut"), needsUser: true };
		case "api_key":
			return { text: t("usage.providerLimits.apiKey"), needsUser: false };
		case "update_required":
			return { text: t("usage.providerLimits.updateRequired", { provider }), needsUser: true };
		case "unsupported":
			// The daemon names a problem only when it stopped checking for safety.
			return detail
				? { text: t("usage.providerLimits.stopped", { provider }), detail, needsUser: true }
				: { text: t("usage.providerLimits.unsupported", { provider }), needsUser: false };
		default:
			return { text: t("settings.agentAccounts.problem.unavailable"), detail, needsUser: false };
	}
}
