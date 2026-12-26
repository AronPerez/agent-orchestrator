import { useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { create } from "zustand";
import { useLatestCallback } from "../../hooks/useStable";
import { useRunningRepeats } from "../../hooks/useSwarms";
import { readChatSessionDraft, type ChatDraftScope } from "../../lib/chat-drafts";
import type { HostId } from "../../lib/hosts";
import { useUiStore } from "../../stores/ui-store";
import { ComposerErrorNotice } from "../chat/AgentSwitchPicker";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { IMAGE_ATTACHMENT_PATH } from "../chat/messageAttachments";
import { ConfirmDialog } from "../ConfirmDialog";
import { splitRecordedGoal, type Swarm } from "../swarm/swarm-record";
import { setSwarmOn, setSwarmSuggestedFor, setSwarmWorkers, useSwarmStore } from "../swarm/swarm-request";
import { armSuggestions } from "../swarm/worker-suggestions";
import { goalFileName, placeGoalPictures, readGoalAgain } from "./goal-again";
import { swarmGoalText } from "./swarm-history";

/** A request New task never took is forgotten, so it cannot fill a box much later. */
const FORGET_AFTER_MS = 60_000;
/** How long a goal with a picture waits for somewhere to stage it before it is filled in anyway. */
const STAGING_WAIT_MS = 15_000;

const FILLED_STORAGE_KEY = "ao.swarm.goalAgain.v1";

type Asked = { swarm: Swarm; hostId?: HostId };
type GoalAgainState = {
	/** The goal asked for again, until New task has taken it. */
	asked?: Asked;
	/**
	 * By draft id, the boxes filled from an old goal, each with the files it went
	 * without. Kept across restarts, as the box and its Swarm on are.
	 */
	filled: Record<string, string[]>;
};

function readFilled(): Record<string, string[]> {
	try {
		const stored: unknown = JSON.parse(window.localStorage.getItem(FILLED_STORAGE_KEY) ?? "null");
		if (!stored || typeof stored !== "object") return {};
		return Object.fromEntries(Object.entries(stored).filter((entry): entry is [string, string[]] => Array.isArray(entry[1])));
	} catch {
		return {};
	}
}

export const useGoalAgainStore = create<GoalAgainState>(() => ({ filled: readFilled() }));

/** Keeps what a box was filled with, or forgets the box. */
function setFilled(draftId: string, missing: string[] | undefined) {
	const filled = { ...useGoalAgainStore.getState().filled };
	if (missing) filled[draftId] = missing;
	else delete filled[draftId];
	useGoalAgainStore.setState({ filled });
	try {
		window.localStorage.setItem(FILLED_STORAGE_KEY, JSON.stringify(filled));
	} catch {
		// Only a restart would lose it.
	}
}

/** Opens New task in the goal's project and has it take the goal into its box. */
export function askGoalAgain({ swarm, hostId }: Asked) {
	const asked = { swarm, hostId };
	useGoalAgainStore.setState({ asked });
	useUiStore.getState().requestNewTask(swarm.projectId, hostId);
	window.setTimeout(() => {
		if (useGoalAgainStore.getState().asked === asked) useGoalAgainStore.setState({ asked: undefined });
	}, FORGET_AFTER_MS);
}

/**
 * New task's part of "Use goal again": it puts the words and files back in the
 * box with Swarm on, names the files that could not be read, and holds a Send
 * while the same goal is still running.
 */
export function useGoalAgain({ enabled, hostId, projectId, composerRef, draftScope, origin, staging }: {
	/** This page's box can take a swarm now. */
	enabled: boolean;
	hostId?: HostId;
	projectId: string;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** The service the old files are read from; absent while it cannot be reached. */
	origin: string | undefined;
	/** The box stages a file as soon as it is attached, so a picture's path is known. */
	staging: boolean;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const draftId = draftScope.sessionId;
	const asked = useGoalAgainStore((state) => state.asked);
	const mine = enabled && origin !== undefined && asked && asked.hostId === hostId && asked.swarm.projectId === projectId ? asked : undefined;
	const hasPicture = Boolean(mine && splitRecordedGoal(mine.swarm.goal).attachments.some((path) => IMAGE_ATTACHMENT_PATH.test(path)));
	const [waitedOut, setWaitedOut] = useState<Asked>();
	useEffect(() => {
		if (!mine || !hasPicture) return;
		const timer = window.setTimeout(() => setWaitedOut(mine), STAGING_WAIT_MS);
		return () => window.clearTimeout(timer);
	}, [mine, hasPicture]);
	const ready = mine && (!hasPicture || staging || waitedOut === mine) ? mine : undefined;

	/** Set for a box filled from an old goal, while its Swarm stays on: the files it went without. */
	const on = useSwarmStore((state) => Boolean(state.on[draftId]));
	const kept = useGoalAgainStore((state) => state.filled[draftId]);
	const filledWithout = on ? kept : undefined;
	useEffect(() => {
		if (!on && kept) setFilled(draftId, undefined);
	}, [on, kept, draftId]);

	// The page the files are being read for; a read that ends on another page is dropped.
	const page = useRef<string | undefined>(undefined);
	useEffect(() => {
		page.current = `${hostId} ${projectId}`;
		return () => {
			page.current = undefined;
		};
	}, [hostId, projectId]);

	const fill = useLatestCallback(async (request: Asked) => {
		const composer = composerRef.current;
		// An effect run twice must fill once.
		if (!composer?.attach || origin === undefined || useGoalAgainStore.getState().asked !== request) return;
		useGoalAgainStore.setState({ asked: undefined });
		if (!composer.isEmpty()) {
			useUiStore.getState().showGlobalToast(t("newTask.restoreNeedsEmptyBox"), undefined, "error");
			return;
		}
		const startedOn = page.current;
		const goal = await readGoalAgain(request.swarm, origin);
		if (page.current !== startedOn) return;
		const staged = await composer.attach(goal.files.map(({ file }) => file));
		const moved = new Map(goal.files.flatMap(({ path }, index) => (staged[index] ? [[path, staged[index]] as const] : [])));
		const words = placeGoalPictures(goal.text, splitRecordedGoal(request.swarm.goal).attachments, moved);
		// What was typed while the files were read stays, after the goal.
		composer.setDraft([words, readChatSessionDraft(draftScope).composer.text.trim()].filter(Boolean).join("\n\n"));
		setSwarmWorkers(draftId, []);
		setSwarmSuggestedFor(draftId, undefined);
		setSwarmOn(draftId, true);
		armSuggestions(draftId);
		setFilled(draftId, goal.missing.map(goalFileName));
	});
	useEffect(() => {
		if (ready) void fill(ready);
	}, [ready, fill]);

	const repeats = useRunningRepeats(hostId, Boolean(filledWithout));
	const [running, setRunning] = useState<Swarm>();
	const checking = useRef(false);
	/** False at once for a box that was not filled here, so an ordinary send does not wait. */
	const holds = useLatestCallback((goal: string): boolean | Promise<boolean> => {
		if (!filledWithout) return false;
		// A second press while the list is read must not slip past it.
		if (checking.current) return true;
		checking.current = true;
		return repeats.findNow(projectId, goal).then((found) => {
			checking.current = false;
			setRunning(found);
			return Boolean(found);
		});
	});

	return {
		holds,
		filesNotice: filledWithout && filledWithout.length > 0 ? (
			<ComposerErrorNotice
				message={filledWithout.join(", ")}
				onDismiss={() => setFilled(draftId, [])}
				title={t("swarms.fileUnavailable")}
			/>
		) : undefined,
		dialog: running ? (
			<ConfirmDialog
				confirmLabel={t("swarm.view")}
				description={swarmGoalText(running)}
				onConfirm={() => {
					setRunning(undefined);
					void navigate({ to: "/swarms/$swarmId", params: { swarmId: running.id }, search: hostId ? { host: hostId } : {} });
				}}
				onOpenChange={(open) => {
					if (!open) setRunning(undefined);
				}}
				open
				title={t("swarms.stillRunning")}
			/>
		) : null,
	};
}
