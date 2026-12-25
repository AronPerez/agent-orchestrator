import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import { AgentAvatar } from "../AgentAvatar";
import { Users } from "../app-icons";
import type { SwarmWorker } from "./swarm-request";

// What marks a bubble as a swarm, shared by the card drawn at Send and by the
// goal's own message.

export function SwarmMark() {
	const { t } = useTranslation();
	return (
		<p className="flex items-center gap-1.5 text-xs text-muted-foreground">
			<Users aria-hidden="true" className="size-icon-sm shrink-0" />
			{t("swarm.marker")}
		</p>
	);
}

/** The workers asked for, under the goal. */
export function SwarmAskedWorkers({ workers }: { workers: SwarmWorker[] }) {
	if (workers.length === 0) return null;
	return (
		<ul className="mt-2 flex flex-col gap-0.5 border-t border-border pt-2">
			{workers.map((worker, index) => (
				<li key={index} className="flex min-w-0 items-start gap-1.5">
					<AgentAvatar provider={worker.agent} className="mt-1 size-icon-sm shrink-0" decorative />
					<span className="min-w-0 wrap-anywhere">{`${agentLabel(worker.agent)} · ${worker.task}`}</span>
				</li>
			))}
		</ul>
	);
}
