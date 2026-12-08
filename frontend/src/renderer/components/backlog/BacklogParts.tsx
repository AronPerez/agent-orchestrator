import { useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, Ellipsis, Minus, Plus } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, MAX_BACKLOG_LIMIT, type Backlog, type BacklogPriority, type BacklogTask } from "../../hooks/useBacklog";
import type { MessageKey } from "../../i18n";
import { cn } from "../../lib/utils";
import { trackerIssueLink } from "../../types/workspace";
import { ConfirmDialog } from "../ConfirmDialog";
import { Button } from "../ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "../ui/dialog";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuLabel,
	DropdownMenuRadioGroup,
	DropdownMenuRadioItem,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "../ui/dropdown-menu";
import { Label } from "../ui/label";
import { Textarea } from "../ui/textarea";

export const PRIORITY_KEYS: Record<BacklogPriority, MessageKey> = {
	urgent: "backlog.priorityUrgent",
	high: "backlog.priorityHigh",
	normal: "backlog.priorityNormal",
	low: "backlog.priorityLow",
};

/** A task is named by its name, or by the first line of what it asks for. */
export const backlogTaskTitle = (task: BacklogTask) => task.name || task.prompt.split("\n", 1)[0];

const HOUR_MS = 3_600_000;

/** The ticket a task came from, as people write it. */
export function backlogTaskTicket(task: BacklogTask): string | undefined {
	const issue = trackerIssueLink(task.issueId);
	return issue ? `#${issue.number}` : task.issueId?.replace(/^linear:/, "");
}

/** Hours left, only in a waiting task's last day. */
export function backlogHoursLeft(task: BacklogTask): number | undefined {
	if (task.status !== "queued" || !task.expiresAt) return undefined;
	const hours = Math.ceil((Date.parse(task.expiresAt) - Date.now()) / HOUR_MS);
	return hours > 0 && hours <= 24 ? hours : undefined;
}

/** Priority is a shape, never a colour: status colours already mean other things. */
export function PriorityMark({ priority }: { priority: BacklogPriority }) {
	if (priority === "urgent") {
		return (
			<svg aria-hidden="true" className="size-3 shrink-0 text-foreground" viewBox="0 0 12 12" fill="currentColor">
				<path fillRule="evenodd" d="M2.5 0h7A2.5 2.5 0 0 1 12 2.5v7A2.5 2.5 0 0 1 9.5 12h-7A2.5 2.5 0 0 1 0 9.5v-7A2.5 2.5 0 0 1 2.5 0Zm2.6 2.5.2 4.5h1.4l.2-4.5H5.1Zm.9 5.7a.95.95 0 1 0 0 1.9.95.95 0 0 0 0-1.9Z" />
			</svg>
		);
	}
	const bars = priority === "high" ? 3 : priority === "normal" ? 2 : 1;
	return (
		<svg aria-hidden="true" className="size-3 shrink-0 text-muted-foreground" viewBox="0 0 12 12" fill="currentColor">
			{[0, 1, 2].map((bar) => (
				<rect key={bar} x={1 + bar * 3.5} y={8 - bar * 3} width="2.2" height={3 + bar * 3} rx="0.6" opacity={bar < bars ? 1 : 0.25} />
			))}
		</svg>
	);
}

const MAX_METER_SEGMENTS = 10;

export function SlotMeter({ used, limit }: { used: number; limit: number }) {
	const segments = Math.min(limit, MAX_METER_SEGMENTS);
	const filled = limit > segments ? Math.round((used / limit) * segments) : used;
	return (
		<span className="flex shrink-0 items-center gap-0.5" aria-hidden="true">
			{Array.from({ length: segments }, (_, i) => (
				<span key={i} className={cn("h-1.5 w-2 rounded-full", i < filled ? "bg-status-working" : "bg-foreground/10")} />
			))}
		</span>
	);
}

export function LimitStepper({ limit, disabled, onChange }: { limit: number; disabled?: boolean; onChange: (limit: number) => void }) {
	const { t } = useTranslation();
	return (
		<span className="flex shrink-0 items-center gap-0.5 text-2xs text-passive">
			{t("backlog.limit")}
			<Button variant="quiet" size="icon-xs" aria-label={t("backlog.lowerLimit")} disabled={disabled || limit <= 1} onClick={() => onChange(limit - 1)}>
				<Minus aria-hidden="true" />
			</Button>
			<span className="min-w-4 text-center text-xs tabular-nums text-foreground">{limit}</span>
			<Button variant="quiet" size="icon-xs" aria-label={t("backlog.raiseLimit")} disabled={disabled || limit >= MAX_BACKLOG_LIMIT} onClick={() => onChange(limit + 1)}>
				<Plus aria-hidden="true" />
			</Button>
		</span>
	);
}

export function BacklogTaskMenu({ task, backlog }: { task: BacklogTask; backlog: Backlog }) {
	const { t } = useTranslation();
	const [confirming, setConfirming] = useState(false);
	const name = backlogTaskTitle(task);
	return (
		<>
			<DropdownMenu>
				<DropdownMenuTrigger asChild>
					<Button variant="quiet" size="icon-xs" aria-label={t("backlog.actions", { name })}>
						<Ellipsis aria-hidden="true" />
					</Button>
				</DropdownMenuTrigger>
				<DropdownMenuContent align="end" className="min-w-48">
					<DropdownMenuItem onSelect={() => backlog.bump.mutate({ taskId: task.id })}>{t("backlog.moveToFront")}</DropdownMenuItem>
					<DropdownMenuSeparator />
					<DropdownMenuLabel>{t("backlog.priority")}</DropdownMenuLabel>
					<DropdownMenuRadioGroup value={task.priority} onValueChange={(priority) => backlog.bump.mutate({ taskId: task.id, priority: priority as BacklogPriority })}>
						{BACKLOG_PRIORITIES.map((priority) => (
							<DropdownMenuRadioItem key={priority} value={priority}>{t(PRIORITY_KEYS[priority])}</DropdownMenuRadioItem>
						))}
					</DropdownMenuRadioGroup>
					<DropdownMenuSeparator />
					<DropdownMenuItem variant="destructive" onSelect={() => setConfirming(true)}>{t("backlog.remove")}</DropdownMenuItem>
				</DropdownMenuContent>
			</DropdownMenu>
			<ConfirmDialog
				open={confirming}
				onOpenChange={setConfirming}
				title={t("backlog.removeTitle")}
				description={t("backlog.removeBody", { name })}
				confirmLabel={t("backlog.removeConfirm")}
				destructive
				initialFocus="cancel"
				onConfirm={() => {
					backlog.remove.mutate(task.id);
					setConfirming(false);
				}}
			/>
		</>
	);
}

export function AddBacklogTaskDialog({ open, onOpenChange, backlog, where }: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	backlog: Backlog;
	/** Project, and machine when it is not this one. */
	where: string;
}) {
	const { t } = useTranslation();
	const fieldId = useId();
	const [prompt, setPrompt] = useState("");
	const [priority, setPriority] = useState<BacklogPriority>("normal");
	const { enqueue } = backlog;
	const submit = () => {
		if (!prompt.trim() || enqueue.isPending) return;
		enqueue.mutate({ prompt: prompt.trim(), priority }, {
			onSuccess: () => {
				setPrompt("");
				setPriority("normal");
				onOpenChange(false);
			},
		});
	};
	return (
		<Dialog
			open={open}
			onOpenChange={(next) => {
				if (!next) enqueue.reset();
				onOpenChange(next);
			}}
		>
			<DialogContent showCloseButton={false} className="flex w-full max-w-lg flex-col gap-3">
				<div className="flex flex-col gap-1">
					<DialogTitle className="text-subtitle font-semibold">{t("backlog.dialogTitle")}</DialogTitle>
					<DialogDescription className="text-xs text-muted-foreground">{where}</DialogDescription>
				</div>
				<div className="flex flex-col gap-1.5">
					<Label htmlFor={fieldId} className="text-xs text-muted-foreground">{t("backlog.taskLabel")}</Label>
					<Textarea
						id={fieldId}
						autoFocus
						rows={5}
						value={prompt}
						placeholder={t("backlog.taskPlaceholder")}
						onChange={(event) => setPrompt(event.target.value)}
						onKeyDown={(event) => {
							if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) submit();
						}}
					/>
				</div>
				{enqueue.error ? <p role="alert" className="text-xs text-destructive">{enqueue.error.message}</p> : null}
				<div className="flex items-center gap-2">
					<DropdownMenu>
						<DropdownMenuTrigger asChild>
							<Button variant="secondary" size="sm">
								<PriorityMark priority={priority} />
								{t(PRIORITY_KEYS[priority])}
								<ChevronDown aria-hidden="true" />
							</Button>
						</DropdownMenuTrigger>
						<DropdownMenuContent align="start">
							<DropdownMenuRadioGroup value={priority} onValueChange={(value) => setPriority(value as BacklogPriority)}>
								{BACKLOG_PRIORITIES.map((value) => (
									<DropdownMenuRadioItem key={value} value={value}>{t(PRIORITY_KEYS[value])}</DropdownMenuRadioItem>
								))}
							</DropdownMenuRadioGroup>
						</DropdownMenuContent>
					</DropdownMenu>
					<span className="text-2xs text-passive">{t("backlog.expiryNote")}</span>
					<span className="ml-auto" />
					<Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>{t("confirm.cancel")}</Button>
					<Button variant="primary" size="sm" disabled={!prompt.trim() || enqueue.isPending} onClick={submit}>
						{enqueue.isPending ? t("backlog.queueing") : t("backlog.queueTask")}
					</Button>
				</div>
			</DialogContent>
		</Dialog>
	);
}
