import { useId } from "react";
import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import type { AgentInfo } from "../../lib/agent-select-options";
import { AgentAvatar } from "../AgentAvatar";
import { ArrowRight, CircleAlert, Plus } from "../app-icons";
import { labelInlineImages, splitInlineImagePaths } from "../chat/messageAttachments";
import { RequiredAgentField } from "../CreateProjectAgentSheet";
import { Button } from "../ui/button";
import { DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "../ui/dialog";
import { Label } from "../ui/label";
import { Textarea } from "../ui/textarea";
import type { SwarmWorker } from "./swarm-request";

/** The one field open for editing: the goal, or a worker (a new one has no `index`). */
export type PlanEditor =
	| { kind: "goal"; value: string }
	| { kind: "worker"; index?: number; agent: string; task: string };

export function goalImagePaths(goal: string): string[] {
	return splitInlineImagePaths(goal).flatMap((segment) => (segment.path === undefined ? [] : [segment.path]));
}

export function PlanSwarmContent({ projectName, goal, onSaveGoal, workers, onWorkers, editor, onEditor, error, agents, defaultAgent, hostId, startDisabled, onStart, onBack }: {
	projectName: string;
	goal: string;
	onSaveGoal: (goal: string) => void;
	workers: SwarmWorker[];
	onWorkers: (workers: SwarmWorker[]) => void;
	editor: PlanEditor | undefined;
	onEditor: (editor: PlanEditor | undefined) => void;
	error?: string;
	agents?: AgentInfo[];
	defaultAgent: string;
	hostId?: string;
	startDisabled: boolean;
	onStart: () => void;
	onBack: () => void;
}) {
	const { t } = useTranslation();
	const id = useId();
	// Images read as numbered labels here, as in the chat box, and keep their paths.
	const images = goalImagePaths(goal);
	const imageLabel = (index: number) => t("chat.image.numbered", { index });
	const shownGoal = labelInlineImages(goal, images, imageLabel);
	const withImagePaths = (text: string) =>
		images.reduce((result, path, index) => result.split(`[${imageLabel(index + 1)}]`).join(path), text);
	const number = editor?.kind === "worker" ? (editor.index ?? workers.length) + 1 : 0;
	const adding = editor?.kind === "worker" && editor.index === undefined;

	const saveWorker = () => {
		if (editor?.kind !== "worker" || !editor.task.trim()) return;
		const worker = { agent: editor.agent, task: editor.task.trim() };
		onWorkers(editor.index === undefined ? [...workers, worker] : workers.map((entry, index) => (index === editor.index ? worker : entry)));
		onEditor(undefined);
	};

	const workerEditor = editor?.kind === "worker" ? (
		<div className="flex flex-col gap-2 border-t border-border py-3">
			<div className="flex items-center justify-between gap-3">
				<p id={`${id}-worker`} className="text-sm font-semibold text-foreground">{t("swarm.worker", { number })}</p>
				<RequiredAgentField
					id={`${id}-agent`}
					label={t("newTask.agent")}
					placeholder={t("newTask.selectAgent")}
					value={editor.agent}
					agents={agents}
					hostId={hostId}
					variant="settings-control"
					onChange={(agent) => onEditor({ ...editor, agent })}
				/>
			</div>
			<Label id={`${id}-task-label`} htmlFor={`${id}-task`}>{t("swarm.taskLabel")}</Label>
			{/* Named by both, so each worker's box can be told apart. */}
			<Textarea id={`${id}-task`} aria-labelledby={`${id}-worker ${id}-task-label`} autoFocus value={editor.task} onChange={(event) => onEditor({ ...editor, task: event.target.value })} />
			<div className="flex items-center justify-end gap-2">
				{editor.index === undefined ? null : (
					<Button variant="quiet" size="sm" className="mr-auto" onClick={() => {
						onWorkers(workers.filter((_, index) => index !== editor.index));
						onEditor(undefined);
					}}>
						{t("swarm.remove")}
					</Button>
				)}
				<Button variant="secondary" size="sm" onClick={() => onEditor(undefined)}>{t("swarm.cancel")}</Button>
				<Button variant="primary" size="sm" disabled={!editor.task.trim()} onClick={saveWorker}>{t(adding ? "swarm.addWorker" : "swarm.save")}</Button>
			</div>
		</div>
	) : null;

	return (
		<>
			<DialogHeader>
				<DialogTitle>{t("swarm.plan")}</DialogTitle>
				<DialogDescription>{t("swarm.projectOrchestrator", { project: projectName })}</DialogDescription>
			</DialogHeader>

			{editor?.kind === "goal" ? (
				<div className="flex flex-col gap-2">
					<label htmlFor={`${id}-goal`} className="text-sm font-semibold text-foreground">{t("inspector.goal")}</label>
					<Textarea id={`${id}-goal`} autoFocus value={editor.value} placeholder={t("swarm.goalPlaceholder")} onChange={(event) => onEditor({ kind: "goal", value: event.target.value })} />
					<div className="flex justify-end gap-2">
						{/* With no goal yet there is no review to go back to. */}
						<Button variant="secondary" size="sm" onClick={() => (goal.trim() ? onEditor(undefined) : onBack())}>{t("swarm.cancel")}</Button>
						<Button variant="primary" size="sm" disabled={!editor.value.trim()} onClick={() => {
							onSaveGoal(withImagePaths(editor.value));
							onEditor(undefined);
						}}>
							{t("swarm.save")}
						</Button>
					</div>
				</div>
			) : (
				<div className="flex items-start gap-3">
					<p className="max-h-40 min-w-0 flex-1 overflow-y-auto whitespace-pre-wrap break-words text-sm text-foreground">{shownGoal}</p>
					{/* The button is taller than a line: lifted so its label sits level with the goal's first line. */}
					<Button variant="ghost" size="sm" className="-mt-1" disabled={Boolean(editor)} onClick={() => onEditor({ kind: "goal", value: shownGoal })}>
						{t("swarm.editGoal")}
					</Button>
				</div>
			)}

			<div className="flex min-h-0 flex-col">
				<div className="flex items-center justify-between gap-3 pb-1">
					<p className="text-control font-medium text-foreground">
						{workers.length === 0 ? t("swarm.workersOptional") : t("swarm.requested", { count: workers.length })}
					</p>
					{/* While a new worker's form is open, its own button carries these words. */}
					{adding ? null : (
						<Button variant="quiet" size="sm" disabled={Boolean(editor)} onClick={() => onEditor({ kind: "worker", agent: defaultAgent, task: "" })}>
							<Plus aria-hidden="true" />
							{t("swarm.addWorker")}
						</Button>
					)}
				</div>
				<div className="max-h-72 overflow-y-auto">
					{workers.length === 0 ? null : (
						<ul>
							{workers.map((worker, index) =>
								editor?.kind === "worker" && editor.index === index ? (
									<li key={index}>{workerEditor}</li>
								) : (
									<li key={index} className="flex items-start gap-3 border-t border-border py-3">
										<AgentAvatar provider={worker.agent} className="size-icon-lg" />
										<div className="min-w-0 flex-1">
											<p className="flex items-baseline gap-2">
												<span className="text-sm font-medium text-foreground">{t("swarm.worker", { number: index + 1 })}</span>
												<span className="truncate text-xs text-muted-foreground">{agentLabel(worker.agent)}</span>
											</p>
											<p className="mt-1 whitespace-pre-wrap break-words text-control text-muted-foreground">{worker.task}</p>
										</div>
										<Button variant="ghost" size="sm" disabled={Boolean(editor)} aria-label={t("swarm.editWorker", { number: index + 1 })} onClick={() => onEditor({ kind: "worker", index, ...worker })}>
											{t("swarm.edit")}
										</Button>
									</li>
								),
							)}
						</ul>
					)}
					{adding ? workerEditor : null}
				</div>
			</div>

			{error === undefined ? null : (
				<p role="alert" className="flex items-start gap-2 text-control text-destructive">
					<CircleAlert aria-hidden="true" className="size-icon-sm" />
					{error || t("chat.draft.prepareFailed")}
				</p>
			)}

			{editor ? null : (
				<div className="border-t border-border pt-4">
					<DialogFooter className="flex-row justify-end">
						<Button variant="secondary" onClick={onBack}>{t("swarm.back")}</Button>
						<Button variant="primary" disabled={startDisabled} onClick={onStart}>
							{t("swarm.start")}
							<ArrowRight aria-hidden="true" />
						</Button>
					</DialogFooter>
				</div>
			)}
		</>
	);
}
