import { useTranslation } from "react-i18next";
import { Button } from "../ui/button";
import type { SwarmCheckResult } from "./swarm-request";

/** What the message box says of a swarm's send: on its way, unanswered, or turned down. */
export function SwarmNotice({ sending, terminal, unanswered, error, checkResult, checking, onCheck, onDiscard, onOpenOrchestrator }: {
	sending: boolean;
	/** The project's orchestrator runs in a terminal, so Send is off. */
	terminal: boolean;
	unanswered: boolean;
	/** Why the last press was turned down; empty when no reason was given. */
	error?: string;
	/** What the last check said of a message it did not find: never got, or cannot tell. */
	checkResult?: Exclude<SwarmCheckResult, "sent">;
	checking: boolean;
	onCheck: () => void;
	onDiscard: () => void;
	/** Set after a check that cannot tell, when there is a chat to look in. */
	onOpenOrchestrator?: () => void;
}) {
	const { t } = useTranslation();
	if (sending || terminal) {
		return <p role="status" className="px-1.5 text-xs leading-snug text-muted-foreground">{t(sending ? "swarm.sending" : "swarm.terminalOrchestrator")}</p>;
	}
	if (!unanswered) {
		return <p role="alert" className="px-1.5 text-xs leading-snug text-destructive">{error || t("chat.draft.prepareFailed")}</p>;
	}
	return (
		<div role="status" className="flex flex-wrap items-center gap-2 px-1.5 text-xs leading-snug text-warning">
			<span>{t(checkResult === "missing" ? "swarm.notReceived" : checkResult === "unknown" ? "swarm.cannotTell" : "swarm.noReply")}</span>
			<Button type="button" variant="secondary" size="sm" disabled={checking} onClick={onCheck}>
				{t("swarm.checkStatus")}
			</Button>
			{onOpenOrchestrator ? (
				<Button type="button" variant="secondary" size="sm" onClick={onOpenOrchestrator}>
					{t("swarm.openOrchestrator")}
				</Button>
			) : null}
			{checkResult ? (
				<Button type="button" variant="quiet" size="sm" onClick={onDiscard}>
					{t("swarm.discard")}
				</Button>
			) : null}
		</div>
	);
}
