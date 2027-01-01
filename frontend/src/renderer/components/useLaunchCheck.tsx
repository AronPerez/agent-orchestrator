import { useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { CircleCheck, X } from "@/components/app-icons";
import { replaceSharedAttachments } from "../hooks/useFileAttachments";
import { useLatestCallback } from "../hooks/useStable";
import {
	chatDraftScopeKey,
	clearAcceptedChatComposer,
	getChatComposerMutation,
	isParkableChatComposerDelivery,
	loadChatSessionDraft,
	markChatComposerDeliveryAccepted,
	parkChatComposerDelivery,
	returnUnsentChatComposerDelivery,
	subscribeChatDraftRuntime,
	type ChatComposerDelivery,
	type ChatDraftScope,
} from "../lib/chat-drafts";
import { releaseLostStagedFiles } from "../lib/held-files";
import { askLaunchOutcome, type LaunchOutcome, type StartedTask } from "../lib/launch-outcome";
import { sessionNavigateTarget } from "../lib/navigate-to-session";
import { keepSentRequests, readSentRequests, type PendingLaunch } from "../lib/new-task-launch-requests";
import { useNewTaskGoalStore, type NewTaskGoalDraft } from "../stores/new-task-goal-store";
import { useUiStore } from "../stores/ui-store";
import { STANDALONE_WORKSPACE_ID } from "../types/workspace";
import type { ChatComposerHandle } from "./chat/ChatComposer";
import { isTaskPreparationAlive } from "./TaskComposer";
import { Button } from "./ui/button";

const ASK_AGAIN_MS = 5_000;

/** What a send took along besides its message. */
export type SentWith = { projectId?: string; managerId?: string; folder?: string | null; goal?: NewTaskGoalDraft };
/** The same, while it waits above the box. */
type ParkedLaunch = SentWith & { id: string };
const parkedLaunchKey = (hostKey: string) => `ao.newTask.parkedLaunch.v1:${hostKey}`;

function readParkedLaunch(hostKey: string, id: string): ParkedLaunch | undefined {
	try {
		const parked = JSON.parse(window.localStorage.getItem(parkedLaunchKey(hostKey)) ?? "null") as ParkedLaunch | null;
		return parked?.id === id ? parked : undefined;
	} catch {
		return undefined;
	}
}

function writeParkedLaunch(hostKey: string, parked: ParkedLaunch | undefined): void {
	try {
		if (parked) window.localStorage.setItem(parkedLaunchKey(hostKey), JSON.stringify(parked));
		else window.localStorage.removeItem(parkedLaunchKey(hostKey));
	} catch {
		// Its message is kept with the draft; only its goal, manager and folder would have to be given again.
	}
}

/**
 * Finds out what became of a New task send whose answer was lost, so its text never locks the box.
 * A task that started leaves the box. One that did not, or is still starting, comes back to it, under the same id unless
 * that is used up. While the service cannot be asked, the message waits above a free box. Nothing is ever sent from here.
 */
export function useLaunchCheck({ hostId, hostKey, draftScope, projectId, composerRef, isSending, savedLaunch, forgetLaunch, clearGoal, restoreTarget, onNeverStarted }: {
	hostId?: string;
	hostKey: string;
	draftScope: ChatDraftScope;
	projectId: string;
	composerRef: RefObject<ChatComposerHandle | null>;
	/** This page still waits for a send's answer. */
	isSending: () => boolean;
	/** What the send was saved with, if it was. */
	savedLaunch: (clientMessageId: string) => PendingLaunch | undefined;
	forgetLaunch: (clientMessageId: string) => void;
	clearGoal: () => void;
	/** The text of a send is back in the box. One that waited above it left the box free meanwhile. */
	restoreTarget: (sent: SentWith, waited: boolean) => void;
	/** The text of this send is back in the box and its task is known not to run. Not called while nobody knows. */
	onNeverStarted: (clientMessageId: string) => void;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const [quiet, setQuiet] = useState(true);
	const [startedId, setStartedId] = useState<string>();
	const [started, setStarted] = useState<StartedTask & { hostKey: string }>();
	const showStarted = (task: StartedTask) => setStarted({ ...task, hostKey });
	// The box reads its draft when it mounts, and takes the files still in memory over the draft's.
	const reloadBox = () => {
		const { ok, draft } = loadChatSessionDraft(draftScope);
		if (ok) replaceSharedAttachments(chatDraftScopeKey(draftScope), draft.composer.attachments.map(({ path, ...file }) => ({ ...file, stagedPath: path || undefined })));
		useUiStore.setState((state) => ({ newChatDraftRevision: state.newChatDraftRevision + 1 }));
	};

	const returnToBox = (delivery: ChatComposerDelivery, launch: SentWith | undefined, keepsId: boolean | "unedited"): boolean => {
		const waited = loadChatSessionDraft(draftScope).draft.unsent?.clientMessageId === delivery.clientMessageId;
		if (!returnUnsentChatComposerDelivery(draftScope, delivery.clientMessageId, undefined, keepsId).ok) return false;
		const goals = useNewTaskGoalStore.getState();
		if (launch?.goal && !goals.drafts[hostKey]) goals.setDraft(hostKey, launch.goal);
		if (launch) restoreTarget({ ...launch, folder: launch.folder ?? null }, waited);
		// Files staged for another project's workspace come back from their copies.
		releaseLostStagedFiles(draftScope, (preparation) => isTaskPreparationAlive(preparation, projectId));
		reloadBox();
		return true;
	};

	/** The text, the files, the goal or a setting changed since this id first went out. */
	const isEdited = ({ editedFrom, clientMessageId }: ChatComposerDelivery) => editedFrom !== undefined || Boolean(readSentRequests(hostKey, draftScope)[clientMessageId]?.changed);

	/** A task started under this id, but maybe from before its edit, so what is there now stays for a send of its own. */
	const returnEdited = (delivery: ChatComposerDelivery, launch: SentWith | undefined, task: StartedTask): boolean => {
		if (!returnToBox(delivery, launch, false)) return false;
		showStarted(task);
		return true;
	};

	useEffect(() => keepSentRequests(hostKey, draftScope), [hostKey, draftScope]);

	const filesReady = useRef<() => void>(undefined);
	// New task renders again when the composer reports its held files.
	useEffect(() => {
		if (filesReady.current && !composerRef.current?.hasPendingAttachments?.()) filesReady.current();
	});

	/** Settles the send that holds the box. Reports whether to ask again later. */
	const settleHeld = async (delivery: ChatComposerDelivery, isCurrent: () => boolean): Promise<boolean> => {
		const id = delivery.clientMessageId;
		const launch = savedLaunch(id);
		// The page is on its way back to the send's project.
		if (launch && launch.projectId !== projectId) return true;
		// Nobody can say what became of a Cloud send. Its text comes back, and Send repeats the same request. Cloud takes
		// an id again only for the same request, and with files would send the old ones, so an edited text goes out as a new one.
		const outcome: LaunchOutcome = launch?.cloud ? { kind: "none" } : await askLaunchOutcome(hostId, id);
		while (isCurrent() && composerRef.current?.hasPendingAttachments?.()) {
			await new Promise<void>((resolve) => {
				const finish = () => {
					clearTimeout(timer);
					filesReady.current = undefined;
					resolve();
				};
				const timer = setTimeout(finish, ASK_AGAIN_MS);
				filesReady.current = finish;
			});
		}
		const box = composerRef.current;
		// A file still loading would be saved over the files put back here.
		if (!isCurrent() || box?.hasUnsavedText?.() || box?.hasPendingAttachments?.()) return true;
		const loaded = loadChatSessionDraft(draftScope);
		if (!loaded.ok || isSending() || getChatComposerMutation(draftScope).pending || loaded.draft.composer.delivery?.clientMessageId !== id) return true;
		const { goal, timeboxSeconds, managerSessionId: managerId, folder } = launch?.replay ?? {};
		const sentWith: SentWith = { projectId: launch?.projectId, managerId, folder, ...(goal ? { goal: { goal, timeboxSeconds } } : {}) };
		if (outcome.kind === "started" && isEdited(delivery)) {
			if (!returnEdited(delivery, sentWith, outcome.task)) return true;
		} else if (outcome.kind === "started") {
			if (!markChatComposerDeliveryAccepted(draftScope, id, delivery.revision).ok ||
				!clearAcceptedChatComposer(draftScope, delivery.revision, undefined, loaded.draft.composer.attachments.map((file) => file.id)).ok) return true;
			if (goal) clearGoal();
			showStarted(outcome.task);
			reloadBox();
		} else if (outcome.kind === "none" || outcome.kind === "starting" || outcome.kind === "failed") {
			if (!returnToBox(delivery, sentWith, launch?.cloud ? "unedited" : outcome.kind !== "failed")) return true;
			if (!launch?.cloud && outcome.kind !== "starting") onNeverStarted(id);
		} else if (outcome.kind === "undecided" && isParkableChatComposerDelivery(delivery) && parkChatComposerDelivery(draftScope, id).ok) {
			writeParkedLaunch(hostKey, { id, ...sentWith });
			if (goal) clearGoal();
			reloadBox();
		} else {
			setQuiet(false);
			return outcome.kind === "undecided";
		}
		forgetLaunch(id);
		keepSentRequests(hostKey, draftScope);
		setQuiet(true);
		return true;
	};

	/** Settles the send waiting above the box, once the box is not in the middle of something. */
	const settleParked = async (delivery: ChatComposerDelivery, isCurrent: () => boolean): Promise<void> => {
		const id = delivery.clientMessageId;
		const outcome = await askLaunchOutcome(hostId, id);
		if (!isCurrent() || outcome.kind === "undecided") return;
		if (outcome.kind === "started" && !isEdited(delivery)) {
			// The box lets go of it by itself, so typing goes on.
			setStartedId(id);
			showStarted(outcome.task);
			writeParkedLaunch(hostKey, undefined);
			return;
		}
		const box = composerRef.current;
		if (isSending() || getChatComposerMutation(draftScope).pending || box?.hasPendingAttachments?.() || box?.hasUnsavedText?.()) return;
		const launch = readParkedLaunch(hostKey, id);
		if (!(outcome.kind === "started" ? returnEdited(delivery, launch, outcome.task) : returnToBox(delivery, launch, outcome.kind !== "failed"))) return;
		if (outcome.kind === "none" || outcome.kind === "failed") onNeverStarted(id);
		writeParkedLaunch(hostKey, undefined);
		keepSentRequests(hostKey, draftScope);
	};

	const settle = useLatestCallback(async (isCurrent: () => boolean): Promise<boolean> => {
		const { ok, draft: { composer: { delivery }, unsent } } = loadChatSessionDraft(draftScope);
		if (!ok) return true;
		const held = delivery?.state === "dispatching" && !isSending() && !getChatComposerMutation(draftScope).pending ? delivery : undefined;
		const again = held ? await settleHeld(held, isCurrent) : false;
		if (unsent) await settleParked(unsent, isCurrent);
		return again || Boolean(unsent);
	});

	useEffect(() => {
		let closed = false;
		let asking = false;
		let askedMeanwhile = false;
		// A message put away can come back with Undo, so a page that had one keeps looking.
		let found = false;
		let timer: ReturnType<typeof setTimeout> | undefined;
		const ask = async () => {
			if (asking) askedMeanwhile = true;
			if (closed || asking) return;
			clearTimeout(timer);
			asking = true;
			found = await settle(() => !closed) || found;
			asking = false;
			if (closed || !found && !askedMeanwhile) return;
			timer = setTimeout(() => void ask(), askedMeanwhile ? 0 : ASK_AGAIN_MS);
			askedMeanwhile = false;
		};
		void ask();
		// A send that ends without an answer is asked about at once.
		const unsubscribe = subscribeChatDraftRuntime(draftScope, () => void ask());
		return () => {
			closed = true;
			filesReady.current?.();
			clearTimeout(timer);
			unsubscribe();
		};
	}, [draftScope, projectId, settle]);

	const session = started?.session;
	return {
		showStarted,
		check: {
			quiet,
			startedId,
			strip: started?.hostKey === hostKey ? (
				<div className="overflow-hidden rounded-(--radius-chat-composer) border border-border bg-surface" data-testid="started-task-strip" role="status">
					<div className="flex h-10 w-full min-w-0 items-center gap-2.5 overflow-hidden pl-3 pr-1.5">
						<CircleCheck aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
						<span className="shrink-0 text-xs font-medium text-muted-foreground">{t("newTask.alreadyStarted")}</span>
						<p className="min-w-0 flex-1 truncate text-xs leading-relaxed text-foreground" title={session?.title}>{session?.title}</p>
						<div className="flex shrink-0 items-center gap-0.5 whitespace-nowrap">
							{session ? (
								<Button type="button" variant="quiet" size="sm" onClick={() => void navigate(sessionNavigateTarget(session.projectId || STANDALONE_WORKSPACE_ID, session.id, hostId))}>
									{t("command.open")}
								</Button>
							) : null}
							<Button type="button" variant="quiet" size="icon-sm" aria-label={t("chat.goal.dismiss")} title={t("chat.goal.dismiss")} onClick={() => setStarted(undefined)}>
								<X aria-hidden="true" className="size-icon-sm shrink-0" />
							</Button>
						</div>
					</div>
				</div>
			) : null,
		},
	};
}
