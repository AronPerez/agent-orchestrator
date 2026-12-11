import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { useProviderLimits, useRefreshProviderLimits, type ProviderLimits } from "../hooks/useProviderLimits";
import type { HostId } from "../lib/hosts";
import { providerLimitsIssue, providerLimitsShown } from "../lib/provider-limits";
import { formatRelativeTime } from "../lib/usage-format";
import { cn } from "../lib/utils";
import { LimitMeters, ProblemNote } from "./settings/AgentAccountsSection";

/** The harness whose one sign-in per computer has limits to show, or null. */
export function providerLimitsHarness(harness: string | undefined): ProviderLimits["harness"] | null {
	return harness === "agy" ? "agy" : null;
}

/** The compact meters of a harness's sign-in, shared by its Account tab and the
 * session summary. Renders nothing when there is nothing to say. */
export function ProviderLimitsMeters({ harness, hostId, hideSignedOut = false, signedInNow = false, signInRunning = false, authorized, className }: {
	harness: ProviderLimits["harness"];
	hostId?: HostId;
	/** The surface already says it is signed out. */
	hideSignedOut?: boolean;
	/** A sign-in was just verified here. */
	signedInNow?: boolean;
	/** A login or logout command for this harness is running in its terminal. It may
	 * end with no verdict, and without the sign-in status changing. */
	signInRunning?: boolean;
	/** Whether the harness reads as signed in; losing it is a sign-out. */
	authorized?: boolean;
	className?: string;
}) {
	const { t, i18n } = useTranslation();
	const limits = useProviderLimits(true, hostId).data?.find((entry) => entry.harness === harness);
	const refresh = useRefreshProviderLimits(hostId);

	// The daemon waits before asking a signed-out harness again, so ask it to
	// read once a sign-in or sign-out happens here.
	const previous = useRef({ signedInNow, signInRunning, authorized });
	useEffect(() => {
		const before = previous.current;
		previous.current = { signedInNow, signInRunning, authorized };
		const signedIn = signedInNow && !before.signedInNow;
		const terminalEnded = before.signInRunning && !signInRunning;
		const signedOut = before.authorized === true && authorized === false;
		if (signedIn || terminalEnded || signedOut) {
			// A failed read leaves the cached numbers; the next poll tries again.
			void refresh().catch(() => undefined);
		}
	}, [signedInNow, signInRunning, authorized, refresh]);

	if (!limits || !providerLimitsShown(limits) || (hideSignedOut && limits.state === "signed_out")) return null;
	const issue = providerLimitsIssue(limits, t);
	const staleFrom = issue && limits.windows.length > 0 && limits.fetchedAt
		? t("usage.limits.staleFrom", { value: formatRelativeTime(limits.fetchedAt, new Date(), i18n.language) })
		: null;
	return (
		<div className={cn("min-w-0", className)}>
			{issue ? <ProblemNote text={staleFrom ? `${issue.text} · ${staleFrom}` : issue.text} detail={issue.detail} actionable={issue.needsUser} kind={limits.state} className="mt-0" /> : null}
			{!issue && limits.windows.length === 0 ? <p className="text-xs text-muted-foreground">{t("usage.limits.noWindows")}</p> : null}
			<LimitMeters windows={limits.windows} />
		</div>
	);
}

/** A session's sign-in limits, in the place a saved account's would show. */
export function SessionSignInSummary({ harness, hostId }: { harness: ProviderLimits["harness"]; hostId?: HostId }) {
	const { t } = useTranslation();
	const limits = useProviderLimits(true, hostId).data?.find((entry) => entry.harness === harness);
	if (!limits || !providerLimitsShown(limits)) return null;
	return (
		<section className="mt-3 border-t border-(--color-border-settings-input) pt-3" data-testid="session-account-summary">
			<div className="flex items-center justify-between gap-3">
				<p className="text-xs text-muted-foreground">{t("settings.agentAccounts.sessionAccount")}</p>
				<p className="truncate text-sm text-secondary-foreground">{t("usage.limits.thisComputer")}</p>
			</div>
			<ProviderLimitsMeters harness={harness} hostId={hostId} className="mt-1" />
		</section>
	);
}
