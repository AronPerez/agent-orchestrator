import { useNavigate, useRouter } from "@tanstack/react-router";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import { swarmEntryKey, useActiveRepeat, useSwarmRecord, useSwarmSessions, type SwarmEntry } from "../../hooks/useSwarms";
import { LOCAL_HOST, sessionUiKey, type HostId } from "../../lib/hosts";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { requestSessionChat } from "../../lib/session-search-reveal";
import { useUiStore } from "../../stores/ui-store";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { ArrowRight, Bot, ChevronLeft, MessagesSquare, RotateCw } from "../app-icons";
import { ChatMarkdown } from "../chat/ChatMarkdown";
import { PageTopbar } from "../PageTopbar";
import { openSwarmPanel } from "../swarm/openSwarm";
import { swarmReason } from "../swarm/swarm-failure";
import { useSwarmStatus } from "../swarm/useSwarmRecords";
import { Button } from "../ui/button";
import { Skeleton } from "../ui/skeleton";
import { ownWorkers, refusedWorkers, stoppedByPerson, swarmClock, swarmDay, swarmGoalText, swarmPulls, swarmStanding, type SwarmStanding } from "./swarm-history";
import { useSwarmListStore } from "./swarm-list-store";
import { swarmQuestionText } from "./swarm-question";
import { SwarmRecordFiles, SwarmRecordPulls, SwarmSection } from "./SwarmRecordMaterials";
import { SwarmRecordWorkers } from "./SwarmRecordWorkers";
import { SwarmStandingLabel } from "./SwarmStandingLabel";
import { useSwarmEscape } from "./useSwarmEscape";
import { askGoalAgain } from "./useGoalAgain";

export function SwarmRecordView({ swarmId, hostId }: { swarmId: string; hostId?: HostId }) {
	const { t } = useTranslation();
	const router = useRouter();
	const navigate = useNavigate();
	const record = useSwarmRecord(swarmId, hostId);

	useEffect(() => {
		useSwarmListStore.setState({ shownKey: swarmEntryKey(swarmId, hostId) });
		return () => useSwarmListStore.setState({ shownKey: undefined });
	}, [swarmId, hostId]);

	// Opened from a row, Back returns to where that row is, as it was left.
	const opened = router.history.location.state.swarmOpened;
	const from = opened?.from ?? "list";
	const origin = t(from === "home" ? "swarms.home" : from === "search" ? "shell.search" : "swarms.title");
	const back = () => {
		if (!opened || !router.history.canGoBack()) return void navigate({ to: "/swarms" });
		// The list and Home give the keyboard to this swarm's row, whichever was opened last.
		useSwarmListStore.setState({ returning: true, openedKey: swarmEntryKey(swarmId, hostId), openedFrom: from, scrollTop: opened.scrollTop, paletteQuery: from === "search" ? opened.search : undefined });
		router.history.back();
		// Search is not a page: it opens again over the one it was used on.
		if (from === "search") useUiStore.getState().setCommandPaletteOpen(true);
	};

	if (record.entry) return <SwarmRecord back={back} entry={record.entry} key={swarmEntryKey(swarmId, hostId)} origin={origin} />;
	return (
		<SwarmFrame back={back} origin={origin}>
			<EscapeGoesBack back={back} />
			{record.isPending ? (
				<div aria-label={t("common.loading")} className="flex flex-col gap-3" role="status">
					<Skeleton className="h-6 w-2/3" />
					<Skeleton className="h-4 w-1/3" />
					<Skeleton className="h-24 w-full" />
				</div>
			) : (
				<div className="flex flex-col items-start gap-3">
					<p className="text-sm text-muted-foreground" role="alert">
						{record.failed ? t("swarms.loadFailed") : t("swarms.notFound")}
					</p>
					{record.failed ? (
						<Button onClick={record.retry} size="sm" variant="secondary">
							{t("artifacts.hostLoadRetry")}
						</Button>
					) : null}
				</div>
			)}
		</SwarmFrame>
	);
}

function EscapeGoesBack({ back }: { back: () => void }) {
	useSwarmEscape(back);
	return null;
}

function SwarmFrame({ back, origin, state, children }: { back: () => void; origin: string; state?: ReactNode; children: ReactNode }) {
	const button = useRef<HTMLButtonElement>(null);
	// The keyboard starts on the way back, unless something already has it.
	useEffect(() => {
		if (!document.activeElement || document.activeElement === document.body) button.current?.focus({ preventScroll: true });
	}, []);
	return (
		<div className="flex min-h-0 flex-1 flex-col bg-background">
			<PageTopbar />
			<div className="@container min-h-0 flex-1 overflow-y-auto">
				<div className="mx-auto w-full max-w-187.5 px-6.5 pb-8 @max-[40rem]:px-4">
					<div className="sticky top-0 z-10 flex items-center justify-between gap-3 bg-background py-3 text-xs">
						<Button className="-ms-2" onClick={back} ref={button} size="sm" variant="quiet">
							<ChevronLeft aria-hidden="true" className="size-icon-sm" />
							{origin}
						</Button>
						{state}
					</div>
					{children}
				</div>
			</div>
		</div>
	);
}

function Asker({ children }: { children?: ReactNode }) {
	return (
		<span>
			<Bot aria-hidden="true" className="me-1 inline size-icon-sm align-text-bottom" />
			{children}
		</span>
	);
}

function SwarmRecord({ entry, back, origin }: { entry: SwarmEntry; back: () => void; origin: string }) {
	const { swarm, hostId, offline } = entry;
	const { t, i18n } = useTranslation();
	const navigate = useNavigate();
	const { sessionsOf, projectName, hasProject } = useSwarmSessions();
	const sessions = sessionsOf(hostId);
	const status = useSwarmStatus(swarm, hostId);
	const [openKey, setOpenKey] = useState<string>();
	const [usage, setUsage] = useState<number>();
	const page = useRef<HTMLDivElement>(null);
	const standing: SwarmStanding = swarmStanding(swarm, status.state, offline);

	// Escape closes what stands open, innermost first, then goes back.
	useSwarmEscape(() => {
		const focus = (selector: string, value: string) =>
			[...(page.current?.querySelectorAll<HTMLElement>(selector) ?? [])].find((node) => Object.values(node.dataset).includes(value))?.focus();
		if (openKey !== undefined) {
			setOpenKey(undefined);
			focus("[data-swarm-open]", openKey);
		} else if (usage !== undefined) {
			setUsage(undefined);
			focus("[data-swarm-usage]", String(usage));
		} else back();
	});

	const project = projectName(swarm, hostId);
	const asker = swarm.askedByName || (swarm.askedBySessionId ? (sessions.get(swarm.askedBySessionId)?.title ?? swarm.askedBySessionId) : undefined);
	const place = swarm.startedFrom === "new_task" ? t("shell.newTask") : swarm.startedInName;

	const now = new Date();
	const day = (at: string) => swarmDay(at, now, i18n.language, t);
	const clock = (at: string) => swarmClock(at, i18n.language);
	const ended = swarm.endedAt ? (day(swarm.endedAt) === day(swarm.requestedAt) ? clock(swarm.endedAt) : `${day(swarm.endedAt)} · ${clock(swarm.endedAt)}`) : undefined;
	const when = [`${day(swarm.requestedAt)} · ${clock(swarm.requestedAt)}`, ended].filter(Boolean).join(" – ");

	const reasons =
		standing === "lastSeen"
			? [t("swarms.offlineNote")]
			: [swarmReason(swarm, t), ...(swarm.state === "open" ? refusedWorkers(swarm).map((worker) => t("swarms.couldNotStart", { name: worker.name })) : [])].filter(Boolean);

	const asked = standing === "needsYou" ? status.questions : [];
	const calls = standing === "needsYou" ? status.calls : [];
	const files = ownWorkers(swarm).flatMap((worker) => (worker.files ?? []).map((path) => ({ sessionId: worker.sessionId ?? "", worker: worker.name, path })));
	const pulls = swarmPulls(swarm);

	const openChat = (sessionId: string) => {
		requestSessionChat(sessionUiKey(sessionId, hostId));
		void navigate(sessionNavigateTarget(swarm.projectId, sessionId, hostId ?? LOCAL_HOST));
	};
	const chat = sessions.has(swarm.recipientSessionId) ? swarm.recipientSessionId : undefined;
	const active = useActiveRepeat(entry);
	// A running swarm is followed in its chat's side panel, which only a chat has.
	const viewActive = ({ id, recipientSessionId }: SwarmEntry["swarm"]) => {
		if (sessions.get(recipientSessionId)?.mode !== "chat") {
			void navigate({ to: "/swarms/$swarmId", params: { swarmId: id }, search: hostId ? { host: hostId } : {} });
			return;
		}
		openSwarmPanel(sessionUiKey(recipientSessionId, hostId), id);
		openChat(recipientSessionId);
	};

	// This page's own workers can only be followed in its chat: without one there
	// is nothing else to open.
	const viewable = active && (active.id !== swarm.id || sessions.get(active.recipientSessionId)?.mode === "chat") ? active : undefined;

	return (
		<SwarmFrame back={back} origin={origin} state={<SwarmStandingLabel byYou={stoppedByPerson(swarm)} standing={standing} />}>
			<div ref={page}>
				<p className="mt-3 mb-1.5 flex flex-wrap items-center gap-x-1 text-xs text-muted-foreground">
					<span>{project}</span>
					<span aria-hidden="true">·</span>
					<span>
						{asker ? (
							<Trans {...VALUES_AS_TYPED} components={{ session: <Asker /> }} i18nKey="swarm.askedBy" t={t} values={{ name: asker }} />
						) : place ? (
							t("swarms.youAskedIn", { place })
						) : (
							t("swarms.youAsked")
						)}
					</span>
				</p>
				<h2 className="text-heading-sm font-medium text-foreground wrap-anywhere">{swarmGoalText(swarm)}</h2>
				<p className="mt-2 text-xs text-muted-foreground">{when}</p>
				{reasons.map((reason) => (
					<p className="mt-4.5 text-sm leading-relaxed text-foreground wrap-anywhere" key={reason}>
						{reason}
					</p>
				))}
				{asked.length + calls.length > 0 ? (
					<SwarmSection title={t("decisionInbox.needed")}>
						{asked.map((question) => (
							<div className="mt-1.5 flex flex-col items-start gap-2" key={question.activity.id}>
								<p className="text-sm leading-relaxed text-foreground wrap-anywhere">{swarmQuestionText(question, sessions.get(question.sessionId)?.provider)}</p>
								<Button onClick={() => openChat(question.sessionId)} size="sm" variant="primary">
									{t("sessionImport.openChat")}
								</Button>
							</div>
						))}
						{calls.map((call) => (
							<div className="mt-1.5 flex flex-col items-start gap-2" key={call.id}>
								<p className="text-sm leading-relaxed text-foreground wrap-anywhere">{call.title}</p>
								<Button onClick={() => void navigate({ to: "/decisions", search: { view: "needs", call: call.id } })} size="sm" variant="primary">
									{t("inspector.openDecision")}
								</Button>
							</div>
						))}
					</SwarmSection>
				) : null}
				{swarm.result ? (
					<SwarmSection title={t("swarms.reply")}>
						<ChatMarkdown className="mt-1.5 text-sm leading-relaxed" linkPreviews={false} text={swarm.result} />
					</SwarmSection>
				) : null}
				{files.length > 0 ? (
					<SwarmRecordFiles files={files} hostId={hostId} openKey={openKey} projectName={project} setOpenKey={setOpenKey} />
				) : null}
				{pulls.length > 0 ? <SwarmRecordPulls hostId={hostId} offline={offline} openKey={openKey} pulls={pulls} sessions={sessions} setOpenKey={setOpenKey} /> : null}
				{swarm.workers.length > 0 ? <SwarmRecordWorkers offline={offline} sessions={sessions} setUsage={setUsage} swarm={swarm} usage={usage} /> : null}
				<div className="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-border py-4">
					<Button disabled={offline || !chat} onClick={() => chat && openChat(chat)} size="sm" variant="secondary">
						<MessagesSquare aria-hidden="true" className="size-icon-sm" />
						{t("sessionImport.openChat")}
					</Button>
					{viewable ? (
						<Button onClick={() => viewActive(viewable)} size="sm" variant="quiet">
							{t("swarms.viewActive")}
							<ArrowRight aria-hidden="true" className="size-icon-sm" />
						</Button>
					) : !active && swarm.state !== "open" && !offline && hasProject(swarm, hostId) ? (
						<Button onClick={() => askGoalAgain(entry)} size="sm" variant="quiet">
							<RotateCw aria-hidden="true" className="size-icon-sm" />
							{t("swarms.useAgain")}
						</Button>
					) : null}
				</div>
			</div>
		</SwarmFrame>
	);
}
