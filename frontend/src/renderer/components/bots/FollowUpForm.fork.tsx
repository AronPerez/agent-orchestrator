import { useId, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import type { FollowUpChange, FollowUpInput } from "../../hooks/useFollowUpsManage.fork";
import type { OrchestratorFollowUp } from "../../hooks/useOrchestratorFollowUps";
import { useRestoreFocusOnClose } from "../../hooks/useRestoreFocusOnClose";
import type { MessageKey } from "../../i18n";
import { apiErrorCode } from "../../lib/api-client";
import type { WorkspaceSession } from "../../types/workspace";
import { Button } from "../ui/button";
import { CompactSelectTrigger, MutedLabel } from "../ui/compact-fields";
import { Dialog, DialogContent, DialogDescription, DialogTitle, settingsDialogBodyClass, settingsDialogFooterClass, settingsDialogHeaderClass } from "../ui/dialog";
import { Input } from "../ui/input";
import { Select, SelectContent, SelectItem, SelectValue } from "../ui/select";
import { Textarea } from "../ui/textarea";
import { type BotView, useBotOps } from "./bot-ops";
import { isReminder, WATCH_EVENT_KEYS } from "./OrchestratorFollowUpLine";

type WatchEvent = NonNullable<FollowUpInput["event"]>;
type Kind = "reminder" | "pr" | "worker";
type Problem = { field: "text" | "time" | "pr" | "worker" | "form"; message: string };

const PR_EVENTS: readonly WatchEvent[] = ["ci_finished", "closed", "new_commits", "review_requested", "addressed", "needs_user"];
const WORKER_EVENTS: readonly WatchEvent[] = ["done", "blocked", "silent"];
const PR_REFERENCE = /^(?:[\w.-]+\/[\w.-]+#\d+|(?:https?:\/\/)?(?:www\.)?github\.com\/[\w.-]+\/[\w.-]+\/pull\/\d+(?:[/?#]\S*)?)$/i;
const MAX_TEXT = 1000;
const MAX_AHEAD_MS = 30 * 86_400_000;

const ERROR_KEYS: Record<string, MessageKey> = {
	FOLLOW_UP_TIME_PAST: "followUps.error.past",
	FOLLOW_UP_TIME_TOO_FAR: "followUps.error.tooFar",
	FOLLOW_UP_NOT_OPEN: "followUps.error.notOpen",
	FOLLOW_UP_NOT_FOUND: "followUps.error.notOpen",
	FOLLOW_UP_CHANGED: "followUps.error.changed",
	FOLLOW_UP_KEPT_ON_WORKER_PR: "followUps.error.kept",
	FOLLOW_UP_WORKER_UNREACHABLE: "followUps.error.worker",
	FOLLOW_UP_WORKER_NOT_FOUND: "followUps.error.worker",
	FOLLOW_UP_WORKER_REPORTS_TO_PARENT: "followUps.error.otherManager",
	PR_ALREADY_WATCHED: "followUps.error.watched",
	PR_WATCH_UNAVAILABLE: "followUps.error.prUnavailable",
	PR_WATCH_LIMIT_REACHED: "followUps.error.tooMany",
	TOO_MANY_PR_WATCHES: "followUps.error.tooMany",
	PR_WATCH_INSTRUCTION_LIMIT: "followUps.error.tooLong",
};

/** Why the service refused a change, in the app's words. */
export function followUpErrorText(error: unknown, t: TFunction, fallback: string): string {
	const key = ERROR_KEYS[apiErrorCode(error) ?? ""];
	return key ? t(key) : fallback;
}

const two = (n: number) => String(n).padStart(2, "0");
const localDate = (at: Date) => `${at.getFullYear()}-${two(at.getMonth() + 1)}-${two(at.getDate())}`;
const localTime = (at: Date) => `${two(at.getHours())}:${two(at.getMinutes())}`;

function nextHour(): Date {
	const at = new Date();
	at.setHours(at.getHours() + 1, 0, 0, 0);
	return at;
}

/** The workers whose reports reach the orchestrator: a running manager's own go to it instead. */
function watchableWorkers(sessions: readonly WorkspaceSession[], homeId?: string): WorkspaceSession[] {
	return sessions.filter((session) => {
		const manager = session.managerSessionId ?? session.parentSessionId;
		return !manager || manager === homeId || !sessions.some((other) => other.id === manager);
	});
}

/** Sets a reminder or watch for the user, or changes the one given; subject is the PR or worker it watches. */
export function FollowUpForm({ bot, followUp, subject, onClose }: { bot: BotView; followUp?: OrchestratorFollowUp; subject?: string; onClose: () => void }) {
	const { t, i18n } = useTranslation();
	const { followUps, sessions } = useBotOps();
	const formId = useId();
	const restoreFocus = useRestoreFocusOnClose(true);
	const workers = watchableWorkers(sessions.data ?? [], bot.homeSessionId);
	const [kind, setKind] = useState<Kind>(!followUp || isReminder(followUp) ? "reminder" : followUp.target === "pr" ? "pr" : "worker");
	const defaultText = t("followUps.form.thenDefault");
	const [text, setText] = useState(followUp?.instruction ?? "");
	const [start] = useState(() => (followUp?.dueAt ? new Date(followUp.dueAt) : nextHour()));
	const [date, setDate] = useState(localDate(start));
	const [time, setTime] = useState(localTime(start));
	const [pr, setPr] = useState("");
	const [workerId, setWorkerId] = useState("");
	const [event, setEvent] = useState(followUp?.event ?? "");
	const [problem, setProblem] = useState<Problem | null>(null);
	const [busy, setBusy] = useState(false);
	const form = useRef<HTMLFormElement>(null);
	const reminder = kind === "reminder";
	const waits = !reminder && followUp?.target !== "user";
	const events = kind === "pr" ? PR_EVENTS : WORKER_EVENTS;
	const offered: readonly string[] = !event || (events as readonly string[]).includes(event) ? events : [event, ...events];
	const timeMoved = date !== localDate(start) || time !== localTime(start);

	const eventText = (value: string) => {
		const key = WATCH_EVENT_KEYS[value];
		const words = key ? t(key) : value;
		return words.charAt(0).toLocaleUpperCase(i18n.language) + words.slice(1);
	};
	const changeKind = (next: Kind) => {
		setKind(next);
		setEvent(next === "pr" ? PR_EVENTS[0] : next === "worker" ? WORKER_EVENTS[0] : "");
		if (!text.trim() || text === defaultText) setText(next === "reminder" ? "" : defaultText);
		setProblem(null);
	};
	const findProblem = (instruction: string, at: Date): Problem | null => {
		if (!followUp && kind === "pr" && !PR_REFERENCE.test(pr.trim())) return { field: "pr", message: t("followUps.error.pr") };
		if (!followUp && kind === "worker" && !workerId) return { field: "worker", message: t("followUps.error.pickWorker") };
		if (!instruction) return { field: "text", message: t("followUps.error.text") };
		if (!reminder || (followUp && !timeMoved)) return null;
		if (Number.isNaN(at.getTime())) return { field: "time", message: t("followUps.error.time") };
		if (at.getTime() <= Date.now()) return { field: "time", message: t("followUps.error.past") };
		if (at.getTime() - Date.now() > MAX_AHEAD_MS) return { field: "time", message: t("followUps.error.tooFar") };
		return null;
	};
	const save = async () => {
		const instruction = text.trim();
		const at = new Date(`${date}T${time}`);
		const found = findProblem(instruction, at);
		setProblem(found);
		if (found) {
			form.current?.querySelector<HTMLElement>(`[data-field="${found.field}"]`)?.focus();
			return;
		}
		setBusy(true);
		try {
			if (!followUp) {
				await followUps?.create?.({
					instruction,
					...(reminder ? { dueAt: at.toISOString() } : { event: event as WatchEvent }),
					...(kind === "pr" ? { pr: pr.trim() } : {}),
					...(kind === "worker" ? { workerId } : {}),
				});
			} else {
				const change: FollowUpChange = {
					...(instruction !== followUp.instruction ? { instruction } : {}),
					...(reminder && timeMoved ? { dueAt: at.toISOString() } : {}),
					...(waits && event !== followUp.event ? { event: event as WatchEvent } : {}),
				};
				if (Object.keys(change).length > 0) await followUps?.edit?.(followUp.id, change);
			}
			onClose();
		} catch (error) {
			setProblem({ field: "form", message: followUpErrorText(error, t, t("followUps.error.save")) });
			setBusy(false);
		}
	};
	const fault = (field: Problem["field"]) => (problem?.field === field ? problem.message : undefined);
	const title = !followUp ? t("followUps.form.addTitle") : reminder ? t("followUps.form.editReminder") : t("followUps.form.editWatch");

	return (
		<Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
			<DialogContent size="settings" showCloseButton={false} onCloseAutoFocus={restoreFocus} {...(subject ? {} : { "aria-describedby": undefined })}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle variant="settings">{title}</DialogTitle>
					{subject ? <DialogDescription className="wrap-anywhere">{subject}</DialogDescription> : null}
				</div>
				<form
					className={settingsDialogBodyClass}
					id={formId}
					noValidate
					ref={form}
					onSubmit={(submitted) => {
						submitted.preventDefault();
						if (!busy) void save();
					}}
				>
					{followUp ? null : (
						<Field label={t("followUps.form.type")}>
							{(field) => (
								<FormSelect
									{...field}
									value={kind}
									onValueChange={(value) => changeKind(value as Kind)}
									options={[
										{ value: "reminder", label: t("followUps.kind.reminder") },
										{ value: "pr", label: t("followUps.kind.prWatch") },
										{ value: "worker", label: t("followUps.form.workerWatch"), disabled: workers.length === 0 },
									]}
								/>
							)}
						</Field>
					)}
					{!followUp && kind === "pr" ? (
						<Field label={t("followUps.form.pr")} error={fault("pr")}>
							{(field) => <Input {...field} data-field="pr" autoComplete="off" spellCheck={false} maxLength={300} placeholder={t("followUps.form.prExample")} value={pr} onChange={(changed) => setPr(changed.target.value)} />}
						</Field>
					) : null}
					{!followUp && kind === "worker" ? (
						<Field label={t("followUps.form.worker")} error={fault("worker")}>
							{(field) => (
								<FormSelect
									{...field}
									data-field="worker"
									value={workerId}
									placeholder={t("followUps.form.pickWorker")}
									onValueChange={setWorkerId}
									options={workers.map((session) => ({ value: session.id, label: session.title }))}
								/>
							)}
						</Field>
					) : null}
					{/* Keyed: Radix clears a select's value when its choices change. */}
					{waits ? (
						<Field label={t("followUps.form.wait")} hint={followUp && event !== followUp.event ? t("followUps.form.fromNow") : undefined}>
							{(field) => <FormSelect key={kind} {...field} value={event} onValueChange={setEvent} options={offered.map((value) => ({ value, label: eventText(value) }))} />}
						</Field>
					) : null}
					<Field label={reminder ? t("followUps.form.text") : t("followUps.form.then")} error={fault("text")}>
						{(field) => <Textarea {...field} data-field="text" maxLength={MAX_TEXT} value={text} onChange={(changed) => setText(changed.target.value)} />}
					</Field>
					{reminder ? (
						<div className="grid gap-1.5">
							<div className="grid grid-cols-2 gap-2">
								<Field label={t("followUps.form.date")} invalid={Boolean(fault("time"))}>
									{(field) => <Input {...field} data-field="time" type="date" min={localDate(new Date())} value={date} onChange={(changed) => setDate(changed.target.value)} />}
								</Field>
								<Field label={t("followUps.form.time")} invalid={Boolean(fault("time"))}>
									{(field) => <Input {...field} type="time" value={time} onChange={(changed) => setTime(changed.target.value)} />}
								</Field>
							</div>
							{fault("time") ? <p role="alert" className="text-xs text-error">{fault("time")}</p> : null}
						</div>
					) : null}
					{fault("form") ? <p role="alert" className="text-sm text-error wrap-anywhere">{fault("form")}</p> : null}
				</form>
				<div className={settingsDialogFooterClass}>
					<Button type="button" variant="secondary" disabled={busy} onClick={onClose}>{t("confirm.cancel")}</Button>
					<Button type="submit" variant="primary" form={formId} loading={busy}>{followUp ? t("followUps.form.save") : t("followUps.form.add")}</Button>
				</div>
			</DialogContent>
		</Dialog>
	);
}

type FieldProps = { id: string; "aria-invalid"?: true; "aria-describedby"?: string };

function Field({ label, hint, error, invalid, children }: { label: string; hint?: string; error?: string; invalid?: boolean; children: (field: FieldProps) => ReactNode }) {
	const id = useId();
	const noteId = `${id}-note`;
	return (
		<div className="grid min-w-0 gap-1.5">
			<MutedLabel size="xs" weight="normal" htmlFor={id}>{label}</MutedLabel>
			{children({ id, "aria-invalid": error || invalid ? true : undefined, "aria-describedby": error || hint ? noteId : undefined })}
			{error ? <p role="alert" id={noteId} className="text-xs text-error">{error}</p> : hint ? <p id={noteId} className="text-xs text-muted-foreground">{hint}</p> : null}
		</div>
	);
}

function FormSelect({ value, onValueChange, options, placeholder, ...trigger }: FieldProps & {
	value: string;
	onValueChange: (value: string) => void;
	options: { value: string; label: string; disabled?: boolean }[];
	placeholder?: string;
	"data-field"?: string;
}) {
	return (
		<Select value={value} onValueChange={onValueChange}>
			<CompactSelectTrigger className="w-full min-w-0" {...trigger}>
				<SelectValue placeholder={placeholder} />
			</CompactSelectTrigger>
			<SelectContent position="popper" side="bottom" align="start" sideOffset={4} className="max-h-64">
				{options.map((option) => <SelectItem key={option.value} value={option.value} disabled={option.disabled}>{option.label}</SelectItem>)}
			</SelectContent>
		</Select>
	);
}
