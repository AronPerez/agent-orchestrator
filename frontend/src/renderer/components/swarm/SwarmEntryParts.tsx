import { useTranslation } from "react-i18next";
import { ArrowRight } from "@/components/app-icons";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { stripSteerSenderPrefix } from "../chat/ChatTimelineItems";
import { Button } from "../ui/button";
import { isSwarmOrchestrator, type SwarmConversation, type SwarmUpdate } from "./swarm-feed";
import type { Swarm } from "./swarm-record";
import type { SwarmFeedState } from "./useSwarmFeed";

/** How the lines of Updates and the steps of Replay name who spoke and what kind it was. */
export function useSwarmEntryWords(swarm: Swarm) {
	const { t, i18n } = useTranslation();
	const name = (party: SwarmUpdate["from"]) => {
		if (isSwarmOrchestrator(swarm, party.sessionId)) return t("swarm.feed.orchestrator");
		if (party.sessionId === swarm.askedBySessionId && swarm.askedByName) return swarm.askedByName;
		return swarm.workers.find((worker) => worker.sessionId === party.sessionId)?.name || party.name || party.sessionId;
	};
	const kind = (update: SwarmUpdate) => {
		if (update.kind === "assignment") return t("swarm.feed.task");
		if (update.kind === "message") return t("swarm.feed.message");
		if (update.kind === "report") return update.state === "done" ? t("swarm.state.finished") : t("swarm.feed.report");
		if (update.kind === "question") return update.state === "resolved" ? t("swarm.feed.answered") : t("swarm.feed.question");
		if (update.kind === "result") return t("swarm.feed.result");
		// A kind added since this app was built is shown without a word.
		return "";
	};
	/** Both sides of a conversation, the one who spoke last first. The second is absent where nobody received it. */
	const sides = (conversation: SwarmConversation): [string, string?] => {
		const last = conversation.updates.at(-1)!;
		if (last.to) return [name(last.from), name(last.to)];
		return last.kind === "question" ? [name(last.from), t("swarm.feed.you")] : [t("swarm.feed.reportsOf", { ...VALUES_AS_TYPED, name: name(last.from) })];
	};
	const format = new Intl.DateTimeFormat(i18n.language, { hour: "numeric", minute: "2-digit" });
	const time = (update: SwarmUpdate) => format.format(new Date(update.at));
	// What `ao send` puts in front of a message names the sender, which the line already does.
	const text = (update: SwarmUpdate) => {
		const said = stripSteerSenderPrefix(update.text, update.from.sessionId);
		return update.truncated ? `${said}…` : said;
	};
	return { name, kind, sides, time, text, isOrchestrator: (sessionId: string) => isSwarmOrchestrator(swarm, sessionId) };
}

/** Who said something to whom. A question has no receiver. */
export function SwarmRoute({ from, to }: { from: string; to?: string }) {
	return (
		<span className="flex min-w-0 flex-wrap items-center gap-x-1.5 text-control font-medium text-foreground">
			<span className="min-w-0 wrap-anywhere">{from}</span>
			{to ? (
				<>
					<ArrowRight aria-hidden="true" className="size-icon-xs shrink-0 text-muted-foreground" />
					<span className="min-w-0 wrap-anywhere">{to}</span>
				</>
			) : null}
		</span>
	);
}

/** The feed's own failed read, above whatever was already read. */
export function SwarmFeedError({ feed }: { feed: SwarmFeedState }) {
	const { t } = useTranslation();
	if (!feed.failed) return null;
	return (
		<div role="alert" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
			<span className="text-destructive">{t("settings.credits.failed")}</span>
			<Button className="max-md:min-h-11" size="sm" type="button" variant="secondary" onClick={feed.retry}>
				{t("decisions.retry")}
			</Button>
		</div>
	);
}
