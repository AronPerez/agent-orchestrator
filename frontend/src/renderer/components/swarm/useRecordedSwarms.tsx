import { useCallback, useMemo } from "react";
import type { HostId } from "../../lib/hosts";
import type { WorkspaceSession } from "../../types/workspace";
import { IMAGE_ATTACHMENT_PATH, labelInlineImages, stagedAttachmentParts } from "../chat/messageAttachments";
import { isPersonsSwarm, recordedGoal, swarmAnswer, type Swarm } from "./swarm-record";
import type { SwarmBox, SwarmCardView, SwarmGoalView } from "./SwarmBoxContext";
import { SwarmCardStatus, SwarmEntry, SwarmViewRow } from "./SwarmChatViews";
import { useChatSwarm } from "./useSwarmRecords";

/** Worker lines stay under the goal while no worker has started. */
const awaitingWorkers = (swarm: Swarm) => swarm.state === "open" && swarm.workers.length === 0;

/** Adds what the service's swarm record says to a chat's box: its cards, messages and answers, and the ways to the panel. */
export function useRecordedSwarms(box: SwarmBox, session: WorkspaceSession, hostId?: HostId): SwarmBox {
	const enabled = !session.cloud && session.mode !== "tui";
	const { swarm, swarms, unrecorded, refetch } = useChatSwarm({ hostId, projectId: session.workspaceId, sessionId: session.id, enabled });
	const sessionId = session.id;
	const footer = useCallback((of: Swarm) => <SwarmCardStatus swarm={of} hostId={hostId} sessionId={sessionId} />, [hostId, sessionId]);
	// Joins a read already on its way, as when a chat opens.
	const reread = useCallback(() => void refetch({ cancelRefetch: false }), [refetch]);
	// Kept apart from the box, which changes far more often than what the rows draw.
	const goals = useMemo(() => {
		// A goal sent from here stands as a swarm as soon as its message arrives, record read or not.
		const goals = new Map<string, SwarmGoalView>(box.cards.map((card) => [card.id, { workers: card.workers }]));
		for (const of of swarms.filter(isPersonsSwarm)) {
			if (of.sentToSessionId !== sessionId && of.recipientSessionId !== sessionId) continue;
			const workers = awaitingWorkers(of) ? recordedGoal(of.goal).workers : [];
			goals.set(of.clientMessageId, { workers, footer: footer(of), swarm: of, hostId });
		}
		return goals;
	}, [box.cards, swarms, sessionId, hostId, footer]);
	return useMemo(() => {
		// Without the record, a goal is the plain message it was.
		if (!enabled || unrecorded) return box;
		const shown = { ...box, goals, reread };
		if (!swarm && swarms.length === 0) return shown;
		const recorded = new Map(swarms.filter(isPersonsSwarm).map((of) => [of.clientMessageId, of]));
		// Goals started here that this chat does not hold as messages of its own.
		const startedHere = [...recorded.values()].filter(
			(of) => of.startedInSessionId === sessionId && of.sentToSessionId !== sessionId && of.recipientSessionId !== sessionId,
		);
		// What a card says once the record is read, ordered by the service's clock as its answer is.
		const recordedCard = (of: Swarm) => {
			const goal = recordedGoal(of.goal);
			// Images read by number, as at Send; a goal that was only images has no words to hold them.
			const images = stagedAttachmentParts(of.goal).attachments.filter((path) => IMAGE_ATTACHMENT_PATH.test(path));
			const text = labelInlineImages(goal.text || images.join(" "), images);
			return { goal: text, workers: awaitingWorkers(of) ? goal.workers : [], createdAt: of.requestedAt, footer: footer(of) };
		};
		// The card drawn at Send is taken over where it stands, never drawn twice.
		const kept = box.cards.map((card): SwarmCardView => {
			const of = recorded.get(card.id);
			return of && card.status === "sent" ? { ...card, ...recordedCard(of) } : card;
		});
		const drawn = new Set(box.cards.map((card) => card.id));
		const restored = startedHere
			.filter((of) => !drawn.has(of.clientMessageId))
			.map((of): SwarmCardView => ({ id: of.clientMessageId, status: "sent", droppable: false, ...recordedCard(of) }));
		return {
			...shown,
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
	}, [box, enabled, unrecorded, goals, reread, swarm, swarms, footer, hostId, sessionId]);
}
