import { useMinuteClock } from "@aoagents/product-ui";
import { useId, useLayoutEffect, useRef, useState, type CSSProperties, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { ExternalLink, GitBranch } from "@/components/app-icons";
import type { WorkspaceSession } from "../types/workspace";
import { formatContractTimeLeft } from "../lib/format-time";
import { sessionVerificationDisplay, sessionVerificationPresentation } from "../lib/session-verification";
import { cn } from "../lib/utils";
import { AppLink } from "./AppLink";
import { Button } from "./ui/button";

/**
 * What the session is for and how long it has left. A goal over three lines is
 * cut, and its button is there only while lines are really hidden at this width.
 */
function FleetSessionGoal({ goal, deadline }: { goal: string; deadline?: string }) {
	const { t } = useTranslation();
	const now = useMinuteClock(Boolean(deadline));
	const id = useId();
	const text = useRef<HTMLParagraphElement>(null);
	const [open, setOpen] = useState(false);
	const [cut, setCut] = useState(false);
	useLayoutEffect(() => {
		const element = text.current;
		if (!element) return;
		const measure = () => {
			// Measured as if closed, so an open goal also notices when it would fit.
			element.classList.add("line-clamp-3");
			setCut(element.scrollHeight > element.clientHeight + 1);
			element.classList.toggle("line-clamp-3", !open);
		};
		measure();
		const resized = new ResizeObserver(measure);
		resized.observe(element);
		return () => resized.disconnect();
	}, [goal, open]);
	const timeLeft = deadline ? formatContractTimeLeft(deadline, now) : "";
	return (
		<div className="flex flex-col space-y-2">
			<h3 className="text-sm font-medium">{t("inspector.goal")}</h3>
			<p ref={text} id={id} className={cn("break-words text-xs", !open && "line-clamp-3")}>{goal}</p>
			{cut ? (
				<Button
					type="button"
					variant="quiet"
					size="xs"
					className="-ms-2 self-start"
					aria-expanded={open}
					aria-controls={id}
					onClick={() => setOpen(!open)}
				>
					{t(open ? "shell.showLess" : "shell.showMore")}
				</Button>
			) : null}
			{timeLeft ? <p className="text-xs text-muted-foreground">{timeLeft}</p> : null}
		</div>
	);
}

/** The advisory marker only: its reasons and evidence are read in the session. */
function FleetSessionVerification({ session }: { session: WorkspaceSession }) {
	const { t } = useTranslation();
	const presentation = sessionVerificationPresentation(session);
	if (!presentation) return null;
	const { label, Icon, tone } = sessionVerificationDisplay(t, presentation.state);
	return (
		<div className="space-y-2">
			<h3 className="text-sm font-medium">{t("verification.title")}</h3>
			<p className="flex items-center gap-2 text-xs">
				<Icon aria-hidden="true" className={cn("size-icon-sm shrink-0", tone)} />
				<span>{label}</span>
			</p>
		</div>
	);
}

/**
 * One fleet session's state, goal, verification and work, unfolded under its
 * row in the fleet tree. Its reports and messages are not listed here: they
 * made the block longer than the window. A worker's reports are drawn in its
 * orchestrator's chat; whether a report was delivered is not shown on the desktop.
 */
export function FleetSessionDetails({
	session,
	roleLabel,
	statusLabel,
	parentName,
	onOpen,
	onClose,
	className,
	style,
}: {
	session: WorkspaceSession;
	roleLabel: string;
	statusLabel: string;
	/** Parent title or qualified address; undefined when no parent is recorded. */
	parentName?: string;
	onOpen: () => void;
	onClose: () => void;
	className?: string;
	style?: CSSProperties;
}) {
	const { t } = useTranslation();
	const goal = session.goal?.trim();
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
		if (event.key !== "Escape") return;
		event.preventDefault();
		event.stopPropagation();
		onClose();
	};

	return (
		<div
			aria-label={t("fleet.selected")}
			className={cn("min-w-0 space-y-5 rounded-md bg-surface p-4", className)}
			onKeyDown={handleKeyDown}
			role="group"
			style={style}
		>
			<div className="space-y-2">
				<div className="flex items-start justify-between gap-3">
					<h2 className="min-w-0 break-words text-sm font-semibold">{session.title}</h2>
					<Button variant="secondary" size="sm" onClick={onOpen}>
						{t("notify.openSessionTitle")}
						<ExternalLink className="size-icon-xs" />
					</Button>
				</div>
				<p className="break-all font-mono text-xs text-muted-foreground">{session.id}</p>
				<p className="text-sm">{roleLabel} · {statusLabel}</p>
				<p className="text-xs text-muted-foreground">
					{parentName ? t("fleet.spawnedBy", { name: parentName }) : t("fleet.noParentExplanation")}
				</p>
			</div>
			{goal ? <FleetSessionGoal goal={goal} deadline={session.contractOutcome ? undefined : session.timeboxDeadlineAt} /> : null}
			<FleetSessionVerification session={session} />
			<div className="space-y-2">
				<h3 className="text-sm font-medium">{t("fleet.work")}</h3>
				{session.issueId ? <p className="text-xs">{session.issueId}</p> : null}
				{session.branch ? (
					<p className="flex items-center gap-2 break-all text-xs text-muted-foreground">
						<GitBranch className="size-icon-xs shrink-0" />
						{session.branch}
					</p>
				) : null}
				{session.prs?.length ? (
					session.prs.map((pr) => (
						<div key={pr.url} className="text-xs">
							<AppLink
								className="text-primary underline underline-offset-2"
								href={pr.url}
								target="_blank"
								rel="noreferrer"
							>
								{t("fleet.prLink", { number: pr.number })}
							</AppLink>{" "}
							· {pr.state}
							<p className="mt-1 text-muted-foreground">
								{t("fleet.checks", { ci: pr.ci, review: pr.review })}
							</p>
						</div>
					))
				) : (
					<p className="text-xs text-muted-foreground">{t("fleet.noPRs")}</p>
				)}
				{session.artifactFiles?.length ? (
					<p className="text-xs text-muted-foreground">
						{t("fleet.artifacts", { count: session.artifactFiles.length })}
					</p>
				) : null}
			</div>
		</div>
	);
}
