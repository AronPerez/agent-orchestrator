import type { TFunction } from "i18next";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import { getSessionStatusView } from "../../lib/session-presentation";
import { cn } from "../../lib/utils";
import type { WorkspaceSession } from "../../types/workspace";
import { AgentAvatar } from "../AgentAvatar";
import { ArrowUpRight, ChevronRight, CircleAlert, Clock, QuestionMark, RefreshCw } from "../app-icons";
import { labelInlineImages } from "../chat/messageAttachments";
import { Button } from "../ui/button";
import { DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "../ui/dialog";
import { Pressable } from "../ui/pressable";
import { goalImagePaths } from "./PlanSwarmContent";
import type { SwarmProgress } from "./swarm-progress";
import type { SwarmCheckResult } from "./swarm-request";

export type SwarmRequestState = "sending" | "unconfirmed" | "confirmed";

export function swarmTitle(t: TFunction, state: SwarmRequestState, progress: SwarmProgress): string {
	if (state === "sending") return t("swarm.sending");
	if (state === "unconfirmed") return t("swarm.unknown");
	return t({
		inProgress: "swarm.inProgress",
		partly: "swarm.partlyStarted",
		waiting: "swarm.waitingDecision",
		answered: "swarm.answered",
		failed: "swarm.turnFailed",
	}[progress.phase] as "swarm.inProgress");
}

export function shownSwarmGoal(t: TFunction, goal: string): string {
	return labelInlineImages(goal, goalImagePaths(goal), (index) => t("chat.image.numbered", { index }));
}

function Line({ icon, children }: { icon: ReactNode; children: ReactNode }) {
	return (
		<p className="flex items-start gap-3 text-control text-muted-foreground">
			{icon}
			<span className="min-w-0 break-words">{children}</span>
		</p>
	);
}

export function SwarmRequestContent({ state, projectName, goal, progress, workerFailure, checkResult, checking, onClose, onCheck, onDiscard, onOpenSession, onOpenFleet, onOpenOrchestrator, onOpenDecision }: {
	state: SwarmRequestState;
	projectName: string;
	goal: string;
	progress: SwarmProgress;
	/** "{worker}: {reason}", or the reason alone, for the one failed worker the task route names. */
	workerFailure?: string;
	/** What the last check said of a message it did not find: never got, or cannot tell. */
	checkResult?: Exclude<SwarmCheckResult, "sent">;
	checking: boolean;
	onClose: () => void;
	onCheck: () => void;
	onDiscard: () => void;
	onOpenSession: (sessionId: string) => void;
	onOpenFleet: () => void;
	/** Undefined when there is no orchestrator chat to open. */
	onOpenOrchestrator?: () => void;
	onOpenDecision: (callId: string) => void;
}) {
	const { t } = useTranslation();
	const waiting = state === "confirmed" && progress.phase === "waiting" ? progress.decision : undefined;
	const showWorkers = state === "confirmed" && !waiting;
	const cannotTell = state === "unconfirmed" && checkResult === "unknown";
	const clock = <Clock aria-hidden="true" className="size-icon-md" />;
	const alert = <CircleAlert aria-hidden="true" className="size-icon-md text-destructive" />;

	return (
		<>
			<DialogHeader>
				<DialogTitle>{swarmTitle(t, state, progress)}</DialogTitle>
				<DialogDescription>{t("swarm.projectOrchestrator", { project: projectName })}</DialogDescription>
			</DialogHeader>
			<p className="max-h-40 overflow-y-auto whitespace-pre-wrap break-words text-sm text-foreground">{shownSwarmGoal(t, goal)}</p>

			{state === "sending" ? <Line icon={clock}>{t("swarm.awaitingReceipt")}</Line> : null}
			{state === "unconfirmed" ? (
				<Line icon={clock}>{t(checkResult === "missing" ? "swarm.notReceived" : cannotTell ? "swarm.cannotTell" : "swarm.noReply")}</Line>
			) : null}
			{waiting ? <Line icon={<QuestionMark aria-hidden="true" className="size-icon-md text-status-in-review" />}>{t("swarm.decisionAsked", { worker: waiting.worker, title: waiting.title })}</Line> : null}
			{showWorkers && progress.phase === "failed" && progress.reason ? <Line icon={alert}>{progress.reason}</Line> : null}

			{/* One block, so the line about a worker that failed sits right under the rows. */}
			{showWorkers && (progress.workers.length > 0 || progress.couldNotStart > 0 || workerFailure) ? (
				<div className="flex min-h-0 flex-col">
					{progress.workers.length > 0 ? (
						<>
							<div className="flex items-center justify-between gap-3 pb-1">
								<p className="text-control font-medium text-foreground">
									{progress.working > 0 ? t("swarm.working", { count: progress.working }) : null}
								</p>
								<Button variant="quiet" size="sm" onClick={onOpenFleet}>
									{t("swarm.viewInFleet")}
									<ArrowUpRight aria-hidden="true" />
								</Button>
							</div>
							<ul className="max-h-72 overflow-y-auto">
								{progress.workers.map((worker) => (
									<li key={worker.id} className="border-t border-border py-1">
										<WorkerRow worker={worker} onOpen={() => onOpenSession(worker.id)} />
									</li>
								))}
							</ul>
						</>
					) : null}
					{workerFailure || progress.couldNotStart > 0 ? (
						<div className="flex flex-col gap-2 border-t border-border pt-3">
							{workerFailure ? <Line icon={alert}>{workerFailure}</Line> : null}
							{progress.couldNotStart > 0 ? <Line icon={alert}>{t("swarm.couldNotStart", { count: progress.couldNotStart })}</Line> : null}
						</div>
					) : null}
				</div>
			) : null}

			<div className="border-t border-border pt-4">
				<DialogFooter className="flex-row flex-wrap justify-end">
					{cannotTell ? <Button variant="quiet" className="mr-auto" onClick={onDiscard}>{t("swarm.discard")}</Button> : null}
					<Button variant="secondary" onClick={onClose}>{t("common.close")}</Button>
					{cannotTell && onOpenOrchestrator ? (
						<Button variant="secondary" onClick={onOpenOrchestrator}>
							{t("swarm.openOrchestrator")}
							<ArrowUpRight aria-hidden="true" />
						</Button>
					) : null}
					{state === "unconfirmed" ? (
						<Button variant="primary" disabled={checking} onClick={onCheck}>
							<RefreshCw aria-hidden="true" />
							{t("swarm.checkStatus")}
						</Button>
					) : null}
					{waiting ? (
						<Button variant="primary" onClick={() => onOpenDecision(waiting.id)}>
							{t("swarm.openDecision")}
							<ArrowUpRight aria-hidden="true" />
						</Button>
					) : showWorkers ? (
						<Button variant="primary" onClick={onOpenOrchestrator}>
							{t("swarm.openOrchestrator")}
							<ArrowUpRight aria-hidden="true" />
						</Button>
					) : null}
				</DialogFooter>
			</div>
		</>
	);
}

function WorkerRow({ worker, onOpen }: { worker: WorkspaceSession; onOpen: () => void }) {
	const { t } = useTranslation();
	const status = getSessionStatusView(worker.status, t);
	const task = worker.goal?.trim().split("\n")[0];
	return (
		<Pressable className="group flex w-full items-center gap-3 rounded-md px-2 py-2 hover:bg-interactive-hover focus-visible:ring-2 focus-visible:ring-ring/60" onClick={onOpen}>
			<AgentAvatar provider={worker.provider} className="size-icon-lg self-start" />
			{/* On a narrow window the status goes under the task. */}
			<span className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-start sm:gap-3">
				<span className="min-w-0 flex-1">
					<span className="flex items-baseline gap-2">
						<span className="truncate text-sm font-medium text-foreground">{worker.title}</span>
						<span className="shrink-0 text-xs text-muted-foreground">{agentLabel(worker.provider)}</span>
					</span>
					{task ? <span className="mt-1 line-clamp-2 break-words text-control text-muted-foreground">{task}</span> : null}
				</span>
				<span className={cn("flex shrink-0 items-center gap-1.5 text-xs", status.className)}>
					<span aria-hidden="true" className={cn("size-1.5 rounded-full", status.dotClassName)} />
					{status.label}
				</span>
			</span>
			<ChevronRight aria-hidden="true" className="size-icon-sm text-muted-foreground group-hover:text-foreground" />
		</Pressable>
	);
}
