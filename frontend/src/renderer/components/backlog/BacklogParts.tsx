import { agentLabel } from "@aoagents/product-ui";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Ellipsis, Minus, Pause, Plus } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, MAX_BACKLOG_LIMIT, type Backlog, type BacklogHold, type BacklogPriority, type BacklogTask } from "../../hooks/useBacklog";
import { useDiagnosticsEnabled } from "../../hooks/useSessionMemory";
import type { MessageKey } from "../../i18n";
import { labelForHost } from "../../lib/host-clients";
import { cn } from "../../lib/utils";
import { useUiStore } from "../../stores/ui-store";
import { trackerIssueLink } from "../../types/workspace";
import { ConfirmDialog } from "../ConfirmDialog";
import { SessionMemoryPanel } from "../SessionMemoryPanel";
import { Button } from "../ui/button";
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
		<span className="flex shrink-0 items-center gap-0.5 text-caption text-passive">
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

/** Takes the next task's position number while something holds it. */
export function HoldMark() {
	const { t } = useTranslation();
	return <Pause className="inline size-icon-xs text-status-in-review" aria-label={t("backlog.heldMark")} />;
}

/**
 * Why a queue is not starting, in one sentence, with the one place to act on it.
 * `everyQueue` words a memory hold for the machine rather than for one project.
 */
export function HoldNotice({ hold, hostId, everyQueue, className }: { hold: BacklogHold; hostId?: string; everyQueue?: boolean; className?: string }) {
	const { t, i18n } = useTranslation();
	const [memoryOpen, setMemoryOpen] = useState(false);
	const account = hold.reason === "account_limit";
	const host = hostId ? (labelForHost(hostId) ?? hostId) : undefined;
	const values = { host, agent: agentLabel(hold.harness ?? "") };
	const sentence = account
		? t(host ? "backlog.heldAccountHost" : "backlog.heldAccount", values)
		: everyQueue
			? t(host ? "backlog.heldEveryQueueHost" : "backlog.heldEveryQueue", values)
			: t(host ? "backlog.heldMemoryHost" : "backlog.heldMemory", values);
	const resets = account && hold.resetsAt
		? t("backlog.heldResets", { when: new Intl.DateTimeFormat(i18n.language, { weekday: "short", hour: "numeric", minute: "2-digit" }).format(new Date(hold.resetsAt)) })
		: undefined;
	// The memory window shows this computer only, and reads nothing with Diagnostics off.
	const diagnostics = useDiagnosticsEnabled();
	const action = account || (!hostId && diagnostics);
	return (
		<div role="status" className={cn("flex items-start gap-2 rounded-md bg-card px-2.5 py-2 text-xs leading-4", className)}>
			<Pause className="mt-0.5 size-icon-xs shrink-0 text-status-in-review" aria-hidden="true" />
			<span className="min-w-0 flex-1 text-foreground">
				{resets ? `${sentence} ${resets}` : sentence}
				{action ? (
					<Button
						variant="link"
						size="xs"
						className="ml-1 h-auto px-0 align-baseline"
						onClick={() => (account ? useUiStore.getState().openGlobalSettings("harness", { focusAgentId: hold.harness, hostId }) : setMemoryOpen(true))}
					>
						{t(account ? "backlog.heldAccounts" : "backlog.heldMemoryLink")}
					</Button>
				) : null}
			</span>
			{memoryOpen ? <SessionMemoryPanel open onOpenChange={setMemoryOpen} /> : null}
		</div>
	);
}
