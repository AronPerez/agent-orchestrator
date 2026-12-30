import { isFleetSessionArchived, useSessionContractTime } from "@aoagents/product-ui";
import { type CSSProperties, type KeyboardEvent, type Ref } from "react";
import { useTranslation } from "react-i18next";
import { ExternalLink, GitBranch } from "@/components/app-icons";
import type { WorkspaceSession } from "../types/workspace";
import { formatContractTimeLeft } from "../lib/format-time";
import { sessionUiKey } from "../lib/hosts";
import { sessionBranchPresentation } from "../lib/session-branch";
import { sessionNeedsInput } from "../lib/session-presentation";
import { sessionVerificationDisplay, sessionVerificationPresentation } from "../lib/session-verification";
import { uncoverSession } from "../lib/uncover-session";
import { cn } from "../lib/utils";
import { AppLink } from "./AppLink";
import { SessionGoal } from "./SessionGoal";
import { Button } from "./ui/button";

function FleetSessionGoal({ goal, session }: { goal: string; session: WorkspaceSession }) {
	const { t } = useTranslation();
	const { deadline, now } = useSessionContractTime(session);
	const timeLeft = deadline ? formatContractTimeLeft(deadline, now) : "";
	return (
		<div className="flex flex-col space-y-2">
			<h3 className="text-sm font-medium">{t("inspector.goal")}</h3>
			<SessionGoal goal={goal} className="text-xs" />
			{timeLeft ? <p className="text-xs text-muted-foreground">{timeLeft}</p> : null}
		</div>
	);
}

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

/** Leaves out reports and messages: they made it taller than the window. */
export function FleetSessionDetails({
	session,
	roleLabel,
	statusLabel,
	reportsTo,
	parentName,
	context,
	onOpen,
	onFocusTeam,
	onChangeManager,
	changingManager,
	onClose,
	titleRef,
	className,
	style,
}: {
	session: WorkspaceSession;
	roleLabel: string;
	statusLabel: string;
	/** Who gets its reports; absent when nobody does or it is not known. */
	reportsTo?: string;
	/** Who started it, by title or qualified address; undefined when nobody is recorded, null when that is already said. */
	parentName?: string | null;
	context?: readonly string[];
	onOpen: () => void;
	onFocusTeam?: () => void;
	/** Absent where its manager cannot be changed. Takes the button, for the keyboard to return to. */
	onChangeManager?: (button: HTMLElement) => void;
	/** A change is not settled yet. The button keeps the keyboard. */
	changingManager?: boolean;
	/** Absent while the details cannot be closed. */
	onClose?: () => void;
	titleRef?: Ref<HTMLHeadingElement>;
	className?: string;
	style?: CSSProperties;
}) {
	const { t } = useTranslation();
	const goal = session.goal?.trim();
	const branch = sessionBranchPresentation(session).branch;
	const archived = isFleetSessionArchived(session);
	const awaitsReply = !archived && sessionNeedsInput(session);
	const checkFailed = !archived && (session.displayStatus ? session.displayStatus === "CI failing" : session.status === "ci_failed");
	const hint = awaitsReply ? t("fleet.awaitsReplyHint") : checkFailed ? t("fleet.checkFailedHint") : undefined;
	const open = () => {
		// Reply asks for the chat, which a narrow window's side panel would lie over.
		if (awaitsReply) uncoverSession(sessionUiKey(session.id, session.hostId));
		onOpen();
	};
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
		if (event.key !== "Escape" || !onClose) return;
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
				<h2
					className="break-words rounded-xs text-sm font-semibold focus-visible:outline-2 focus-visible:outline-ring"
					ref={titleRef}
					tabIndex={-1}
				>
					{session.title || session.id}
				</h2>
				{session.title && session.title !== session.id ? (
					<p className="break-all font-mono text-xs text-muted-foreground">{session.id}</p>
				) : null}
				<p className="text-sm">{roleLabel} · {statusLabel}</p>
				{hint ? <p className="text-sm text-muted-foreground">{hint}</p> : null}
				{reportsTo ? <p className="text-xs">{t("fleet.reportsTo", { name: reportsTo })}</p> : null}
				{parentName === null ? null : (
					<p className="text-xs text-muted-foreground">
						{parentName ? t("fleet.spawnedBy", { name: parentName }) : t("fleet.noParentExplanation")}
					</p>
				)}
				{context?.map((line) => <p className="text-xs text-muted-foreground" key={line}>{line}</p>)}
				<div className="flex flex-col items-start gap-2 pt-1 @sm/details:flex-row">
					<Button variant="primary" size="sm" onClick={open}>
						{awaitsReply ? t("fleet.reply") : t("notify.openSessionTitle")}
						<ExternalLink className="size-icon-xs" />
					</Button>
					{onFocusTeam ? (
						<Button className="w-full @sm/details:w-auto" variant="secondary" size="sm" onClick={onFocusTeam}>
							{t("fleet.focusTeamAction")}
						</Button>
					) : null}
					{onChangeManager ? (
						<Button className="w-full @sm/details:w-auto" disabled={changingManager} focusableWhenDisabled variant="secondary" size="sm" onClick={(event) => onChangeManager(event.currentTarget)}>
							{t("fleet.changeManager")}
						</Button>
					) : null}
				</div>
			</div>
			{goal ? <FleetSessionGoal goal={goal} session={session} /> : null}
			<FleetSessionVerification session={session} />
			<div className="space-y-2">
				<h3 className="text-sm font-medium">{t("fleet.work")}</h3>
				{session.issueId ? <p className="text-xs">{session.issueId}</p> : null}
				{branch ? (
					<p className="flex items-center gap-2 break-all text-xs text-muted-foreground">
						<GitBranch className="size-icon-xs shrink-0" />
						{branch}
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
