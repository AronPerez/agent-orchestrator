import { useContext } from "react";
import { useTranslation } from "react-i18next";
import { sessionUiKey, type HostId } from "../../lib/hosts";
import { artifactLink } from "../../lib/session-links";
import { useSessionLinkNavigation } from "../../lib/use-session-link-navigation";
import { AgentAvatar } from "../AgentAvatar";
import { ChevronRight, FileText, Loader2, Users } from "../app-icons";
import { ChatMarkdown } from "../chat/ChatMarkdown";
import { ComposerMenuRow } from "../chat/TurnSettingsBar";
import { formatResetTime, UsageLimitMarker } from "../chat/UsageLimitNotice";
import { SessionMarkerIcon } from "../SessionMarkerGlyph";
import { Button } from "../ui/button";
import { openSwarmPanel, swarmResultId, viewSwarmResult } from "./openSwarm";
import { markdownAsTyped, swarmReason } from "./swarm-failure";
import { swarmAnswer, swarmCardState, swarmFiles, type Swarm } from "./swarm-record";
import { SwarmBoxContext } from "./SwarmBoxContext";
import { chooseSwarm } from "./swarm-request";
import { useHostSessions, useSwarmStatus } from "./useSwarmRecords";

type Props = { swarm: Swarm; hostId?: HostId };
/** The chat a way to the panel is drawn in. */
type ChatProps = Props & { sessionId: string };

const CARD_LINES = {
	finished: "swarm.state.finished",
	failed: "chat.subagent.state.failed",
	stopped: "chat.subagent.state.stopped",
	paused: "swarm.card.paused",
	partly: "swarm.card.partly",
	started: "swarm.card.started",
} as const;

/**
 * The line under the goal's card, from the swarm record. A finished swarm's answer
 * says it instead, where it left one. Its card reads nothing more: what may still
 * wait for the person there shows at the message box and in the panel.
 */
export function SwarmCardStatus(props: ChatProps) {
	if (props.swarm.state !== "done") return <UnfinishedCardStatus {...props} />;
	return swarmAnswer(props.swarm) ? null : <CardLine {...props} line="finished" />;
}

function CardLine({ line, swarm, hostId, sessionId }: ChatProps & { line: keyof typeof CARD_LINES }) {
	const { t } = useTranslation();
	return (
		<div role="status" className="flex flex-wrap items-center justify-end gap-x-2 text-xs text-muted-foreground">
			<span>{t(CARD_LINES[line])}</span>
			<Button type="button" variant="quiet" size="sm" onClick={() => openSwarmPanel(sessionUiKey(sessionId, hostId), swarm.id)}>
				{t("swarm.view")}
				<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0" />
			</Button>
		</div>
	);
}

function UnfinishedCardStatus(props: ChatProps) {
	const { t, i18n } = useTranslation();
	const { state, paused } = useSwarmStatus(props.swarm, props.hostId);
	const line = swarmCardState(props.swarm, state);
	if (line === "waiting") {
		return (
			<p role="status" className="flex items-center gap-1.5 text-xs text-muted-foreground">
				<Loader2 aria-hidden="true" className="size-icon-sm shrink-0 animate-spin motion-reduce:animate-none" />
				{t("swarm.waitingForWorkers")}
			</p>
		);
	}
	const resetsAt = [...paused.values()].filter(Boolean).sort()[0];
	const time = resetsAt ? formatResetTime(resetsAt, i18n.language) : undefined;
	return (
		<>
			<CardLine {...props} line={line} />
			{line === "paused" ? (
				<div className="flex min-w-0 items-center gap-2 self-start">
					<UsageLimitMarker />
					{time ? <span className="text-xs text-muted-foreground">{t("chat.usageLimit.resetsAt", { time })}</span> : null}
				</div>
			) : null}
		</>
	);
}

/** The message box's and + menu's way to the chat's own swarm, dropping a choice made under a goal. */
function viewChatSwarm(swarm: Swarm, sessionId: string, hostId: HostId | undefined, toResult: boolean) {
	const sessionKey = sessionUiKey(sessionId, hostId);
	if (!toResult) return openSwarmPanel(sessionKey);
	chooseSwarm(sessionKey, undefined);
	void viewSwarmResult(swarm, sessionId, hostId);
}

/** The message box's way to this chat's swarm. */
export function SwarmEntry({ swarm, hostId, sessionId }: ChatProps) {
	const { t } = useTranslation();
	const needsYou = useSwarmStatus(swarm, hostId).state === "needsYou";
	const answered = Boolean(swarmAnswer(swarm));
	// Before its first worker the + menu is the way in, unless the person is needed.
	if (!needsYou && swarm.state === "open" && swarm.workers.length === 0) return null;
	const label = t(needsYou ? "swarm.needsYou" : answered ? "swarm.viewResultShort" : "swarm.view");
	const words = <span className="composer-word"><span className="block truncate">{label}</span></span>;
	return (
		<Button
			type="button"
			variant="ghost"
			size="sm"
			title={label}
			data-swarm-entry=""
			// "View result" goes to the answer in the chat; the other two open the panel.
			onClick={() => viewChatSwarm(swarm, sessionId, hostId, answered && !needsYou)}
		>
			{needsYou ? (
				<span className="flex items-center gap-1.5 text-status-in-review">
					<SessionMarkerIcon aria-hidden="true" marker="input" />
					{words}
				</span>
			) : (
				<>
					<Users aria-hidden="true" className="size-icon-sm shrink-0" />
					{words}
				</>
			)}
		</Button>
	);
}

/** The + menu row: the worker activity, or the answer once there is one. */
export function SwarmViewRow({ swarm, hostId, sessionId }: ChatProps) {
	const { t } = useTranslation();
	const answered = Boolean(swarmAnswer(swarm));
	return (
		<ComposerMenuRow
			icon={Users}
			title={t(answered ? "swarm.viewResultShort" : "swarm.view")}
			description={t(answered ? "swarm.seeResult" : "swarm.seeActivity")}
			onSelect={() => viewChatSwarm(swarm, sessionId, hostId, answered)}
		/>
	);
}

/** A settled swarm's answer in the chat that started it, with the files its workers made. */
export function SwarmResult({ id }: { id: string }) {
	const result = useContext(SwarmBoxContext)?.results?.find((entry) => entry.swarm.id === id);
	return result ? <SwarmAnswer {...result} /> : null;
}

function SwarmAnswer({ swarm, hostId }: Props) {
	const { t } = useTranslation();
	const orchestrator = useHostSessions(hostId).get(swarm.recipientSessionId);
	return (
		<div className="flex min-w-0 flex-col gap-2 text-sm text-foreground" data-testid="swarm-result" data-chat-focus-id={swarmResultId(swarm.id)}>
			<p className="flex items-center gap-2 font-medium">
				<AgentAvatar provider={orchestrator?.provider ?? ""} className="size-icon-md shrink-0" decorative />
				{t("swarm.orchestrator")}
			</p>
			<ChatMarkdown text={swarm.result || swarmReason(swarm, t, markdownAsTyped) || t("chat.subagent.state.failed")} />
			<SwarmFiles swarm={swarm} hostId={hostId} />
		</div>
	);
}

/** The files a swarm's workers made, under its answer. */
export function SwarmFiles({ swarm, hostId }: Props) {
	const { t } = useTranslation();
	const openLink = useSessionLinkNavigation(hostId);
	const files = swarmFiles(swarm);
	if (files.length === 0) return null;
	return (
		<ul className="flex flex-col gap-1 border-t border-border pt-2">
			{files.map(({ sessionId, path }) => (
				<li key={`${sessionId}/${path}`} className="flex min-w-0 items-center gap-2">
					<FileText aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
					<span className="min-w-0 flex-1 truncate font-medium" title={path}>{path.slice(path.lastIndexOf("/") + 1)}</span>
					<Button type="button" variant="secondary" size="sm" onClick={() => openLink(artifactLink(swarm.projectId, sessionId, path))}>
						{t("swarm.open")}
					</Button>
				</li>
			))}
		</ul>
	);
}
