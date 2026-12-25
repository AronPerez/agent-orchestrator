import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import { labelForHost } from "../../lib/host-clients";
import { useUiStore } from "../../stores/ui-store";
import { ComposerErrorNotice } from "../chat/AgentSwitchPicker";
import { ChatLoginBand } from "../chat/ChatLoginBand";
import { formatResetTime, UsageLimitMarker } from "../chat/UsageLimitNotice";
import type { SuggestionFailure } from "./worker-suggestions";

// Suggestions are made only by this agent, so a signed-out answer is always its.
const SUGGESTING_AGENT = "claude-code";

/**
 * The usage limit's strip over the box, with the time it lifts where that is
 * known. It offers nothing to press: the goal can still be sent, and waits.
 */
export function SwarmUsageLimit({ resetsAt }: { resetsAt?: string }) {
	const { t, i18n } = useTranslation();
	const time = resetsAt ? formatResetTime(resetsAt, i18n.language) : undefined;
	return (
		<div data-composer-notice className="flex min-w-0 flex-wrap items-center gap-x-3 rounded-t-(--radius-chat-composer) border-b border-border bg-surface px-3 py-1.5">
			<UsageLimitMarker />
			{time ? <span className="text-xs text-muted-foreground">{t("chat.usageLimit.resetsAt", { time })}</span> : null}
		</div>
	);
}

/** Why a worker suggestion failed, over the box: the app's own notices, with nothing new to say. */
export function SwarmSuggestionNotice({ failure, hostId, onDismiss }: { failure: SuggestionFailure; hostId?: string; onDismiss: () => void }) {
	const { t } = useTranslation();
	if (failure.code === "CHAT_USAGE_LIMITED") return <SwarmUsageLimit />;
	if (failure.code === "CHAT_AUTH_REQUIRED") {
		return (
			<div data-composer-notice className="rounded-t-(--radius-chat-composer) border-b border-border bg-surface">
				<ChatLoginBand
					harness={SUGGESTING_AGENT}
					agent={agentLabel(SUGGESTING_AGENT)}
					host={hostId ? (labelForHost(hostId) ?? hostId) : undefined}
					state="signedOut"
					queued={false}
					nothingToResend
					onLogin={() => useUiStore.getState().openGlobalSettings("harness", { focusAgentId: SUGGESTING_AGENT, hostId, harnessView: "local", startLogin: true, preserveProject: true })}
				/>
			</div>
		);
	}
	return <ComposerErrorNotice title={t("swarm.suggestWorkers")} message={failure.message} onDismiss={onDismiss} />;
}
