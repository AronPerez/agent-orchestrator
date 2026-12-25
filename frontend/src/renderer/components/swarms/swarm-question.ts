import type { ConversationActivity } from "../../types/conversation";
import { cardQuestions } from "../chat/BotQuestionCard";
import { approvalWording } from "../chat/ChatTimelineItems";
import type { SwarmQuestion } from "../swarm/swarm-record";

/** The words of a question waiting in a chat, as the side panel reads them. */
export function swarmQuestionText(question: SwarmQuestion, provider: string | undefined): string {
	const activity = question.activity as unknown as ConversationActivity;
	const approval = activity.activityKind === "approval" ? approvalWording(activity) : undefined;
	const card = approval ? undefined : cardQuestions(activity, provider)?.[0];
	const message = typeof activity.detail?.message === "string" ? activity.detail.message : activity.summary;
	return card?.prompt ?? approval?.question ?? message;
}
