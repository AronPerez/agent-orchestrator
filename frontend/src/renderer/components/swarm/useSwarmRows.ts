import { useEffect, useMemo } from "react";
import { sameContent, useStableList } from "../../lib/stable-list";
import type { ConversationSnapshot } from "../../types/conversation";
import { findSwarmAnswer, swarmAnswer, swarmFiles } from "./swarm-record";
import type { SwarmBox } from "./SwarmBoxContext";

/**
 * What the rows of a chat that got a goal draw: the goal as a swarm, and its
 * workers' files under the answer.
 */
export function useSwarmRows(box: SwarmBox | undefined, items: ConversationSnapshot["items"]) {
	const goals = box?.goals;
	// Kept while it reads the same, or every streamed word would redraw the rows.
	const answers = useStableList(
		[...(goals?.values() ?? [])].flatMap(({ swarm, hostId }) => {
			if (!swarm || !swarmAnswer(swarm) || swarmFiles(swarm).length === 0) return [];
			const answer = findSwarmAnswer(swarm, items.filter((item) => item.kind === "message"));
			return answer ? [{ messageId: answer.id, swarm, hostId }] : [];
		}),
		(answer) => answer.messageId,
		sameContent,
	);
	// A goal can arrive from another chat, ahead of the next read of the record.
	const newestAsked = items.findLast((item) => item.kind === "message" && item.role === "user" && item.origin === "human");
	const newestAskedId = newestAsked?.kind === "message" ? newestAsked.clientMessageId : undefined;
	const reread = box?.reread;
	useEffect(() => {
		if (newestAskedId && !goals?.has(newestAskedId)) reread?.();
		// Once a message: one that is no goal would otherwise be asked about for good.
	}, [newestAskedId, reread]);
	return useMemo(() => ({ goals, files: new Map(answers.map((answer) => [answer.messageId, answer])) }), [goals, answers]);
}
