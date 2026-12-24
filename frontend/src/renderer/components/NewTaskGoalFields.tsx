import { useEffect, useId, useRef, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { goalNeedsTimeLimit, type NewTaskGoalDraft } from "../stores/new-task-goal-store";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "./ui/select";

const MAX_GOAL_LENGTH = 1000;
const NO_LIMIT = "none";
const TIME_LIMITS = [1800, 3600, 7200, 14_400];

/** The optional goal and time limit under the New task page's brief. */
export function NewTaskGoalFields({ open, onOpen, draft, onChange, disabled, action }: {
	open: boolean;
	onOpen: () => void;
	draft: NewTaskGoalDraft | undefined;
	onChange: (draft: NewTaskGoalDraft | undefined) => void;
	disabled?: boolean;
	/** Drawn at the end of the shut Goal line. */
	action?: ReactNode;
}) {
	const { t } = useTranslation();
	const id = useId();
	const goalRef = useRef<HTMLInputElement>(null);
	const focusGoal = useRef(false);
	useEffect(() => {
		if (!open || !focusGoal.current) return;
		focusGoal.current = false;
		goalRef.current?.focus();
	}, [open]);
	const hasGoal = Boolean(draft?.goal.trim());
	const needsLimit = !disabled && goalNeedsTimeLimit(draft);
	const describedBy = needsLimit ? `${id}-error ${id}-note` : `${id}-note`;
	const limitLabel = (seconds: number) => seconds < 3600
		? t("automations.repeat.minutes", { count: seconds / 60 })
		: t("automations.repeat.hours", { count: seconds / 3600 });
	const changeGoal = (goal: string) => {
		const timeboxSeconds = goal.trim() ? draft?.timeboxSeconds : undefined;
		onChange(goal ? { goal, ...(timeboxSeconds ? { timeboxSeconds } : {}) } : undefined);
	};
	return (
		// The composer's box moves focus to its editor on a press; these fields keep it.
		<div className="mx-2 flex flex-col gap-2 border-t border-border py-2" onMouseDown={(event) => event.stopPropagation()}>
			{open ? (
				<>
					<div className="flex items-end gap-3">
						<div className="flex min-w-0 flex-1 flex-col gap-1">
							<label htmlFor={`${id}-goal`} className="text-xs font-medium text-foreground">{t("inspector.goal")}</label>
							<Input
								ref={goalRef}
								id={`${id}-goal`}
								value={draft?.goal ?? ""}
								maxLength={MAX_GOAL_LENGTH}
								placeholder={t("settings.compute.optional")}
								disabled={disabled}
								aria-describedby={describedBy}
								onChange={(event) => changeGoal(event.target.value)}
								onKeyDown={(event) => {
									if (event.key === "Enter") event.preventDefault();
								}}
							/>
						</div>
						<div className="flex shrink-0 flex-col gap-1">
							<label htmlFor={`${id}-limit`} className="text-xs font-medium text-foreground">{t("newTask.timeLimit")}</label>
							<Select
								value={draft?.timeboxSeconds ? String(draft.timeboxSeconds) : NO_LIMIT}
								disabled={disabled || !hasGoal}
								onValueChange={(value) => onChange({ goal: draft?.goal ?? "", ...(value === NO_LIMIT ? {} : { timeboxSeconds: Number(value) }) })}
							>
								<SelectTrigger id={`${id}-limit`} size="sm" aria-describedby={describedBy}>
									<SelectValue />
								</SelectTrigger>
								<SelectContent>
									<SelectItem value={NO_LIMIT}>{t("settings.compute.optional")}</SelectItem>
									{TIME_LIMITS.map((seconds) => <SelectItem key={seconds} value={String(seconds)}>{limitLabel(seconds)}</SelectItem>)}
								</SelectContent>
							</Select>
						</div>
					</div>
					{needsLimit ? <p id={`${id}-error`} role="alert" className="text-xs text-destructive">{t("newTask.goalNeedsTimeLimit")}</p> : null}
					<p id={`${id}-note`} className="text-xs text-muted-foreground">{t("newTask.timeLimitNote")}</p>
				</>
			) : (
				<div className="flex items-center justify-between gap-3">
					<Button
						type="button"
						variant="quiet"
						size="xs"
						className="-ml-2"
						aria-expanded={false}
						disabled={disabled}
						onClick={() => {
							focusGoal.current = true;
							onOpen();
						}}
					>
						{t("inspector.goal")}
					</Button>
					{action}
				</div>
			)}
		</div>
	);
}
