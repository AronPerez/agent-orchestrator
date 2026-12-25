import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";

/**
 * Whether the project orchestrator's usage limit still holds, and until when.
 * The session list says a limit was hit, and keeps saying it until another turn;
 * only the chat says when it lifts. A time nobody named is not guessed at.
 */
export function useOrchestratorLimit(orchestratorId: string | undefined, turnId: string | undefined, hostId?: string) {
	const resetsAt = useQuery({
		queryKey: ["swarm-orchestrator-limit", hostId ?? LOCAL_HOST, orchestratorId, turnId],
		enabled: Boolean(orchestratorId),
		queryFn: async () => {
			const { data } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
				params: { path: { sessionId: orchestratorId! }, query: { limit: 20 } },
			});
			return data?.turns.find((turn) => turn.id === turnId)?.usageLimit?.resetsAt ?? null;
		},
	}).data ?? undefined;
	const lifts = resetsAt ? Date.parse(resetsAt) : NaN;
	// Draws again at that moment: nothing else is bound to.
	const [, setLifted] = useState<number>();
	useEffect(() => {
		const left = lifts - Date.now();
		if (!(left > 0)) return;
		const timer = window.setTimeout(() => setLifted(lifts), left);
		return () => window.clearTimeout(timer);
	}, [lifts]);
	return { limited: Boolean(orchestratorId) && !(lifts <= Date.now()), resetsAt };
}
