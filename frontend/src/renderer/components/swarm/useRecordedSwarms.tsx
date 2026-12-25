import { useMemo } from "react";
import type { HostId } from "../../lib/hosts";
import type { WorkspaceSession } from "../../types/workspace";
import { isPersonsSwarm, recordedGoal, swarmAnswer, type Swarm } from "./swarm-record";
import type { SwarmBox, SwarmCardView } from "./SwarmBoxContext";
import { SwarmCardStatus, SwarmEntry, SwarmViewRow } from "./SwarmChatViews";
import { useChatSwarm } from "./useSwarmRecords";

/** Worker lines stay under the goal while no worker has started. */
const awaitingWorkers = (swarm: Swarm) => swarm.state === "open" && swarm.workers.length === 0;

/** Adds what the service's swarm record says to a chat's box: its cards and answers, and the ways to the panel. */
export function useRecordedSwarms(box: SwarmBox, session: WorkspaceSession, hostId?: HostId): SwarmBox {
	const { swarm, swarms } = useChatSwarm({
		hostId,
		projectId: session.workspaceId,
		sessionId: session.id,
		enabled: !session.cloud && session.mode !== "tui",
	});
	const sessionId = session.id;
	return useMemo(() => {
		if (!swarm && swarms.length === 0) return box;
		const recorded = new Map(swarms.filter(isPersonsSwarm).map((of) => [of.clientMessageId, of]));
		// Goals started here that this chat does not hold as messages of its own.
		const startedHere = [...recorded.values()].filter(
			(of) => of.startedInSessionId === sessionId && of.sentToSessionId !== sessionId && of.recipientSessionId !== sessionId,
		);
		const footer = (of: Swarm) => <SwarmCardStatus swarm={of} hostId={hostId} sessionId={sessionId} />;
		// The card drawn at Send is taken over where it stands, never drawn twice.
		const kept = box.cards.map((card): SwarmCardView => {
			const of = recorded.get(card.id);
			return of && card.status === "sent" ? { ...card, workers: awaitingWorkers(of) ? card.workers : [], footer: footer(of) } : card;
		});
		const drawn = new Set(box.cards.map((card) => card.id));
		const restored = startedHere.filter((of) => !drawn.has(of.clientMessageId)).map((of): SwarmCardView => {
			const goal = recordedGoal(of.goal);
			return {
				id: of.clientMessageId, status: "sent", droppable: false, goal: goal.text,
				workers: awaitingWorkers(of) ? goal.workers : [], createdAt: of.requestedAt, footer: footer(of),
			};
		});
		return {
			...box,
			cards: [...kept, ...restored],
			results: startedHere.filter((of) => swarmAnswer(of)).map((of) => ({ swarm: of, hostId })),
			entry: swarm ? <SwarmEntry swarm={swarm} hostId={hostId} sessionId={sessionId} /> : undefined,
			menuItem: swarm ? (
				<>
					<SwarmViewRow swarm={swarm} hostId={hostId} sessionId={sessionId} />
					{/* One swarm at a time from here: the next one once this one is over. */}
					{swarm.state === "open" && !box.on ? null : box.menuItem}
				</>
			) : box.menuItem,
		};
	}, [box, swarm, swarms, hostId, sessionId]);
}
