import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import { labelForHost } from "../../lib/host-clients";
import { useUiStore } from "../../stores/ui-store";
import { ComposerErrorNotice } from "../chat/AgentSwitchPicker";
import { ChatLoginBand } from "../chat/ChatLoginBand";
import { formatResetTime, UsageLimitMarker } from "../chat/UsageLimitNotice";
import type { SuggestionFailure } from "./worker-suggestions";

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
		const harness = failure.harness ?? "claude-code";
		return (
			<div data-composer-notice className="rounded-t-(--radius-chat-composer) border-b border-border bg-surface">
				<ChatLoginBand
					harness={harness}
					agent={agentLabel(harness)}
					host={hostId ? (labelForHost(hostId) ?? hostId) : undefined}
					state="signedOut"
					queued={false}
					nothingToResend
					onLogin={() => useUiStore.getState().openGlobalSettings("harness", { focusAgentId: harness, hostId, harnessView: "local", startLogin: true, preserveProject: true })}
				/>
			</div>
		);
	}
	return <ComposerErrorNotice title={t("swarm.suggestWorkers")} message={failure.message} onDismiss={onDismiss} />;
}
