import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { useAgentReadinessQuery } from "../../hooks/useAgentReadinessQuery";
import { X } from "../app-icons";
import { RequiredAgentField } from "../CreateProjectAgentSheet";
import { Button } from "../ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "../ui/tooltip";
import { setSwarmWorkers, useSwarmStore, type SwarmWorker } from "./swarm-request";
import { SwarmSuggest } from "./SwarmSuggest";
import { useKeepSendInView } from "./useKeepSendInView";

const NO_WORKERS: SwarmWorker[] = [];

// A row keeps its key through its edits, so that rows a suggestion adds or takes
// away never move the focus onto another one.
const rowKeys = new WeakMap<SwarmWorker, number>();
let rowCount = 0;
function rowKey(worker: SwarmWorker) {
	let key = rowKeys.get(worker);
	if (key === undefined) rowKeys.set(worker, (key = ++rowCount));
	return key;
}

/** The requested workers, under the goal: an agent and its task on each row. */
export function SwarmWorkerRows({ draftId, hostId, projectId, limited, defaultAgent, onDone }: {
	draftId: string;
	hostId?: string;
	projectId: string;
	/** The orchestrator is at its usage limit. */
	limited: boolean;
	/** The agent a new row starts with. */
	defaultAgent: string;
	/** Back to the goal, after a task is written. */
	onDone: () => void;
}) {
	const { t } = useTranslation();
	const workers = useSwarmStore((state) => state.workers[draftId]) ?? NO_WORKERS;
	const agents = useAgentReadinessQuery(true, hostId).data?.agents;
	const list = useRef<HTMLUListElement>(null);
	const added = useRef(false);
	const [removing, setRemoving] = useState<SwarmWorker>();

	useEffect(() => {
		if (!added.current) return;
		added.current = false;
		const row = list.current?.lastElementChild;
		row?.querySelector("textarea")?.focus();
		row?.scrollIntoView({ block: "nearest" });
	}, [workers.length]);
	useKeepSendInView(list);

	const change = (index: number, next: Partial<SwarmWorker>) =>
		setSwarmWorkers(draftId, workers.map((worker, at) => {
			if (at !== index) return worker;
			// Touched by hand, so no suggestion replaces it.
			const { suggested: _suggested, ...own } = worker;
			const changed = { ...own, ...next };
			rowKeys.set(changed, rowKey(worker));
			return changed;
		}));
	// The row with the focus, or with its agent menu open: that is drawn outside the row.
	const editingRow = () => Array.from(list.current?.children ?? []).findIndex((row) =>
		row.contains(document.activeElement) || row.querySelector('[aria-expanded="true"]') !== null);
	const onTaskKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
		if (event.nativeEvent.isComposing || (event.key !== "Enter" && event.key !== "Escape") || event.shiftKey) return;
		event.preventDefault();
		event.stopPropagation();
		onDone();
	};
	// Tab scrolls a list only as far as the control it lands on, which can leave the rest of its row cut off.
	// On the key's release, so that a click never moves a button from under the pointer.
	const showTabbedRow = (event: KeyboardEvent<HTMLUListElement>) => {
		if (event.key === "Tab") (event.target as HTMLElement).closest("li")?.scrollIntoView({ block: "nearest" });
	};

	return (
		<div className="flex cursor-default flex-col gap-1 border-b border-border px-1.75 pb-1" data-testid="swarm-worker-rows">
			{/* Pulled left so the agent's icon lines up with the goal text. The list is pulled, not the row:
			    a list that scrolls would cut off what reaches past it. The same on the right, where the
			    padding keeps room for the focus ring of the remove button. */}
			<ul ref={list} className="@container -ml-2 -mr-1 flex flex-col gap-1 pr-1" onKeyUp={showTabbedRow}>
				{workers.map((worker, index) => (
					<li key={rowKey(worker)} className="flex min-w-0 shrink-0 items-center gap-1">
						<div className={removing === worker ? "shrink-0 @max-md:hidden" : "shrink-0"}>
							<RequiredAgentField
								variant="compact-chip"
								triggerVariant="ghost"
								triggerClassName="w-fit min-w-30 max-w-36"
								id={`swarm-worker-${index}`}
								label={t("swarm.workerAgent", { number: index + 1 })}
								placeholder={t("swarm.workerAgent", { number: index + 1 })}
								value={worker.agent}
								agents={agents}
								hostId={hostId}
								onChange={(agent) => change(index, { agent })}
							/>
						</div>
						<div className="relative min-w-0 flex-1">
							<Tooltip delayDuration={700}>
								<TooltipTrigger asChild onFocus={(event) => event.preventDefault()} onPointerMove={(event) => {
									const field = event.currentTarget;
									if (field === document.activeElement || field.scrollHeight <= field.clientHeight) event.preventDefault();
								}}>
									<textarea
										rows={1}
										value={worker.task}
										aria-label={t("swarm.workerTask", { number: index + 1 })}
										placeholder={t("swarm.taskPlaceholder")}
										onChange={(event) => change(index, { task: event.target.value })}
										onBlur={(event) => { event.currentTarget.scrollTop = 0; }}
										onKeyDown={onTaskKeyDown}
										// Important: the message box sizes every textarea in it for its own input.
										className="peer block field-sizing-content max-h-12 w-full cursor-text resize-none scrollbar-none overflow-y-auto bg-transparent text-body! leading-6 text-foreground outline-none placeholder:text-passive"
									/>
								</TooltipTrigger>
								<TooltipContent className="max-w-sm whitespace-pre-wrap wrap-anywhere">{worker.task}</TooltipContent>
							</Tooltip>
							{worker.task && (
								<span aria-hidden="true" className="pointer-events-none absolute inset-0 line-clamp-2 bg-(--composer-bg-solid) text-body leading-6 whitespace-pre-wrap wrap-anywhere text-foreground peer-focus:hidden">
									{worker.task}
								</span>
							)}
						</div>
						<div
							className="flex shrink-0 flex-row-reverse"
							onBlur={(event) => {
								if (!event.currentTarget.contains(event.relatedTarget)) setRemoving(undefined);
							}}
							onKeyDown={(event) => {
								if (event.key !== "Escape" || removing !== worker) return;
								event.stopPropagation();
								event.currentTarget.querySelector("button")?.focus();
								setRemoving(undefined);
							}}
						>
							<Button
								type="button"
								variant="quiet"
								size={removing === worker ? "sm" : "icon-sm"}
								aria-label={removing === worker ? undefined : t("swarm.removeWorker", { number: index + 1 })}
								onClick={() => setRemoving(removing === worker ? undefined : worker)}
							>
								{removing === worker ? t("chat.edit.cancelAction") : <X aria-hidden="true" className="size-icon-sm" />}
							</Button>
							{removing === worker && (
								<Button type="button" variant="destructive-ghost" size="sm" aria-label={t("swarm.removeWorker", { number: index + 1 })} onClick={() => {
									setRemoving(undefined);
									setSwarmWorkers(draftId, workers.filter((_, at) => at !== index));
									onDone();
								}}>
									{t("shell.remove")}
								</Button>
							)}
						</div>
					</li>
				))}
			</ul>
			<div className="-ml-2 flex flex-wrap items-center gap-1">
				<Button
					type="button"
					variant="quiet"
					size="sm"
					onClick={() => {
						added.current = true;
						setSwarmWorkers(draftId, [...workers, { agent: defaultAgent, task: "" }]);
					}}
				>
					{t("swarm.addWorker")}
				</Button>
				<SwarmSuggest draftId={draftId} hostId={hostId} projectId={projectId} limited={limited} editingRow={editingRow} onDone={onDone} />
			</div>
		</div>
	);
}
