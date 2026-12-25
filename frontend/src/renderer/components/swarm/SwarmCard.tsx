import { useContext } from "react";
import { Trans, useTranslation } from "react-i18next";
import { Loader2, RotateCw, Trash2 } from "../app-icons";
import { humanBubbleClass } from "../chat/ChatTimelineItems";
import { UnsentMessageStrip } from "../chat/UnsentMessageStrip";
import { Button } from "../ui/button";
import { SwarmBoxContext } from "./SwarmBoxContext";
import { SwarmAskedWorkers, SwarmMark } from "./SwarmGoal";

/** A goal sent from this chat: what was asked, and how its delivery went. */
export function SwarmCard({ id }: { id: string }) {
	const { t } = useTranslation();
	const box = useContext(SwarmBoxContext);
	const card = box?.cards.find((entry) => entry.id === id);
	if (!box || !card) return null;
	if (card.status === "discarded") {
		return <div className="ml-auto w-full max-w-lg"><UnsentMessageStrip discarded onUndo={box.undo} /></div>;
	}
	const openChat = <Button type="button" variant="link" onClick={box.openOrchestrator} />;
	return (
		<div className="flex min-w-0 flex-col items-end gap-1" data-testid="swarm-card">
			<div className={humanBubbleClass()}>
				<SwarmMark />
				<p className="mt-1.25 whitespace-pre-wrap wrap-anywhere">{card.goal}</p>
				<SwarmAskedWorkers workers={card.workers} />
			</div>
			{card.status === "sending" ? (
				<p role="status" className="flex items-center gap-1.5 text-xs text-muted-foreground">
					<Loader2 aria-hidden="true" className="size-icon-sm shrink-0 animate-spin motion-reduce:animate-none" />
					{t("chat.unsent.sending")}
				</p>
			) : card.status === "noReply" || card.status === "notDelivered" ? (
				<div role="status" className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1 text-xs text-muted-foreground">
					<span>
						<Trans t={t} i18nKey={card.status === "noReply" ? "swarm.noReplyFrom" : "swarm.notDeliveredTo"} components={{ chat: openChat }} />
					</span>
					<Button type="button" variant="quiet" size="sm" onClick={box.retry} title={t("chat.unsent.retryHint")}>
						<RotateCw aria-hidden="true" className="size-icon-sm shrink-0" />
						{t("chat.unsent.retry")}
					</Button>
					{card.droppable ? (
						<Button type="button" variant="destructive-ghost" size="icon-sm" onClick={box.discard} aria-label={t("chat.unsent.discard")} title={t("chat.unsent.discard")}>
							<Trash2 aria-hidden="true" className="size-icon-sm shrink-0" />
						</Button>
					) : null}
				</div>
			) : null}
			{card.footer}
		</div>
	);
}
