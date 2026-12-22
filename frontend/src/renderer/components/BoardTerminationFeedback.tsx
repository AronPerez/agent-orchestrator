import { useEffect, useId, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { useProjectTerminateSessionStates } from "../hooks/useTerminateSession";
import { Button } from "./ui/button";

export function BoardTerminationFeedback({ projectId, hostId, children }: { projectId?: string; hostId?: string; children?: ReactNode }) {
	const { t } = useTranslation();
	const states = useProjectTerminateSessionStates(projectId, hostId);
	const [open, setOpen] = useState(false);
	const listId = useId();
	const errors = states.filter((state) => state.error);
	const pending = states.filter((state) => !state.error && state.cleanupPending);
	const messages = [...errors, ...pending];
	useEffect(() => {
		if (messages.length === 0) setOpen(false);
	}, [messages.length]);
	const text = (state: typeof states[number]) => state.error
		? `${state.session.title}: ${state.error}`
		: t("shell.workspaceCleanupPending", { title: state.session.title });
	return <>
		<div className="sr-only">
			{errors.map((state) => <span key={state.session.id} role="alert">{text(state)}</span>)}
			{states.filter((state) => !state.error && state.isPending).map((state) => <span key={state.session.id} role="status">{t(state.cleanupPending ? "shell.workspaceCleanupPending" : "shell.archivingNamed", { title: state.session.title })}</span>)}
		</div>
		{children || messages.length > 0 ? <div className="flex min-w-0 shrink-0 flex-wrap items-center gap-2 border-b border-border px-3 py-2" data-testid="board-topbar-message">
			{children}
			{messages.length > 0 ? <div className="min-w-0 w-full text-caption" data-testid="board-archive-feedback">
				{messages.length === 1 ? <p className={errors.length ? "break-words text-destructive" : "break-words text-muted-foreground"}>{text(messages[0])}</p> : <>
					<div className="flex min-w-0 items-center justify-between gap-2">
						<span className="min-w-0">
							{errors.length > 0 ? <span className="text-destructive">{t("backgroundTasks.output.errors", { count: errors.length })}</span> : null}
							{errors.length > 0 && pending.length > 0 ? " · " : null}
							{pending.length > 0 ? <span className="text-muted-foreground">{t("board.archivePending", { count: pending.length })}</span> : null}
						</span>
						<Button type="button" variant="quiet" size="sm" aria-expanded={open} aria-controls={listId} onClick={() => setOpen(!open)}>{t(open ? "board.archiveHide" : "shell.showHiddenProjectAction")}</Button>
					</div>
					<div id={listId} role="region" aria-label={t("shell.sessionTerminationStatus")} tabIndex={0} hidden={!open} className="mt-2 max-h-40 overflow-y-auto">
						<ul className="space-y-2">
							{messages.map((state) => <li key={state.session.id} className={state.error ? "break-words text-destructive" : "break-words text-muted-foreground"}>{text(state)}</li>)}
						</ul>
					</div>
				</>}
			</div> : null}
		</div> : null}
	</>;
}
