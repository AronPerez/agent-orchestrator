import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import { formatResetTime, UsageLimitMarker } from "../chat/UsageLimitNotice";

/**
 * The project orchestrator's usage limit, over a box that is about to send it a
 * goal. It offers nothing to press: the goal can still be sent, and waits there.
 */
export function SwarmUsageLimit({ orchestratorId, turnId, hostId }: { orchestratorId: string; turnId?: string; hostId?: string }) {
	const { t, i18n } = useTranslation();
	// The session list says a limit was hit; only the chat says until when.
	const resetsAt = useQuery({
		queryKey: ["swarm-orchestrator-limit", hostId ?? LOCAL_HOST, orchestratorId, turnId],
		queryFn: async () => {
			const { data } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
				params: { path: { sessionId: orchestratorId }, query: { limit: 20 } },
			});
			return data?.turns.find((turn) => turn.id === turnId)?.usageLimit?.resetsAt ?? null;
		},
	}).data;
	const time = resetsAt ? formatResetTime(resetsAt, i18n.language) : undefined;
	return (
		<div data-composer-notice className="flex min-w-0 flex-wrap items-center gap-x-3 rounded-t-(--radius-chat-composer) border-b border-border bg-surface px-3 py-1.5">
			<UsageLimitMarker />
			{time ? <span className="text-xs text-muted-foreground">{t("chat.usageLimit.resetsAt", { time })}</span> : null}
		</div>
	);
}
