import { useNavigate } from "@tanstack/react-router";
import type { TFunction } from "i18next";
import { useId, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown } from "@/components/app-icons";
import type { DecisionCall } from "../lib/decision-inbox";
import { useDecisionLeave } from "../lib/decision-leave";
import { decisionSessionChain, decisionSessionTarget, type DecisionMachine, type DecisionSessionTarget } from "../lib/decision-session-target";
import { formatTimeCompact } from "../lib/format-time";
import { projectNavigateTarget } from "../lib/navigate-to-session";
import { cn } from "../lib/utils";
import { CLOUD_STANDALONE_WORKSPACE_ID, STANDALONE_WORKSPACE_ID } from "../types/workspace";
import { DecisionSessionChip, shortSessionName } from "./DecisionReference";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";

/** Why the raising session cannot simply be opened and resumed; nothing while it is running or still being checked. */
function ownerProblem(target: DecisionSessionTarget, t: TFunction): string | undefined {
	switch (target.kind) {
		case "open": return target.terminated ? t("decisions.sessionEnded") : undefined;
		case "offline": return t("decisions.sessionOffline", { machine: target.machine });
		case "missing": return t("decisions.sessionMissing");
		case "error": return t("decisions.sessionCheckFailed");
		case "checking": return undefined;
	}
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
	return (
		<div className="grid grid-cols-5 gap-x-2">
			<dt className="col-span-2 min-w-0 break-words text-muted-foreground">{label}</dt>
			<dd className="col-span-3 flex min-w-0 flex-col items-start gap-0.5 break-words text-foreground">{children}</dd>
		</div>
	);
}

/**
 * Where a call came from and what it rests on. Beside the question when the
 * view is wide; behind one line above the context when it is narrow. Both are
 * the same elements, so resizing keeps an opened file open.
 */
export function DecisionRequestDetails({ call, machine, machineLabel, machineIdShown, syncMachine, raisedAtExact, showProjectLink, open, onOpenChange, className, children }: {
	call: DecisionCall;
	machine: DecisionMachine;
	machineLabel: string;
	/** True when another machine carries the same name. */
	machineIdShown: boolean;
	/** The other machine an answer has to reach, when the call is not on this one. */
	syncMachine?: string;
	raisedAtExact: string;
	showProjectLink: boolean;
	/** Whether the narrow line is unfolded; a wide view always shows the details. */
	open: boolean;
	onOpenChange: (open: boolean) => void;
	className?: string;
	/** The call's supporting material. */
	children?: ReactNode;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const leave = useDecisionLeave();
	const id = useId();
	const target = decisionSessionTarget(machine, call.ownerSessionId);
	const problem = ownerProblem(target, t);
	const chain = decisionSessionChain(machine, call.ownerSessionId);
	const name = shortSessionName(call.ownerSessionName || call.ownerSessionId);
	// The managers above the session already name its stream.
	const stream = call.streamSessionId && call.streamSessionId !== call.ownerSessionId && !chain.some((session) => session.id === call.streamSessionId)
		? call.streamSessionId
		: undefined;
	const projectName = call.projectName || call.projectId;
	const ended = target.kind === "open" && target.terminated;
	const summary = projectName && machineLabel
		? ended
			? t("decisions.requestSummaryEnded", { session: name, project: projectName, machine: machineLabel })
			: t("decisions.requestSummary", { session: name, project: projectName, machine: machineLabel })
		: t("decisions.requestDetails");
	const project = showProjectLink && target.kind === "open" && call.projectId && target.projectId === call.projectId && target.projectId !== STANDALONE_WORKSPACE_ID && target.projectId !== CLOUD_STANDALONE_WORKSPACE_ID
		? target
		: undefined;
	return (
		<div className={cn("flex min-w-0 flex-col items-start gap-3", className)}>
			<Pressable
				aria-expanded={open}
				aria-controls={`${id}-panel`}
				className="flex min-h-control-sm max-w-full min-w-0 items-center gap-1 rounded-(--radius-control) text-xs text-muted-foreground transition-colors hover:text-foreground focus-visible:text-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring decision-wide:hidden"
				onClick={() => onOpenChange(!open)}
			>
				<span className="min-w-0 break-words">{summary}</span>
				<ChevronDown aria-hidden="true" className={cn("size-icon-xs shrink-0 transition-transform duration-(--duration-fast) motion-reduce:transition-none", open && "rotate-180")} />
			</Pressable>
			<div
				id={`${id}-panel`}
				className={cn(
					"w-full min-w-0 flex-col gap-4 border-y border-border py-4 decision-wide:flex decision-wide:h-full decision-wide:border-y-0 decision-wide:border-l decision-wide:py-0 decision-wide:pl-5",
					open ? "flex" : "hidden",
				)}
			>
				<section aria-labelledby={`${id}-heading`} className="flex min-w-0 flex-col gap-3">
					<h3 id={`${id}-heading`} className="text-control font-semibold text-foreground">{t("decisions.requestDetails")}</h3>
					<dl data-decision-raised-by="" className="flex min-w-0 flex-col gap-2 text-control">
						{projectName || stream ? (
							<Fact label={t("decisions.detailProject")}>
								{projectName ? <span className="max-w-full">{projectName}</span> : null}
								{stream ? <DecisionSessionChip machine={machine} sessionId={stream}>{shortSessionName(call.streamName || stream)}</DecisionSessionChip> : null}
							</Fact>
						) : null}
						<Fact label={t("decisions.detailSession")}>
							<DecisionSessionChip machine={machine} sessionId={call.ownerSessionId} plain>{name}</DecisionSessionChip>
							{name !== call.ownerSessionId ? <span className="max-w-full break-all text-xs text-muted-foreground">{call.ownerSessionId}</span> : null}
							{problem ? <span className="max-w-full text-xs text-muted-foreground">{problem}</span> : null}
						</Fact>
						{machineLabel ? (
							<Fact label={t("decisions.detailMachine")}>
								<span className="max-w-full">{machineLabel}</span>
								{machineIdShown ? <span className="max-w-full break-all text-xs text-muted-foreground">{call.hostId}</span> : null}
								{syncMachine ? <span className="max-w-full text-xs text-muted-foreground" data-decision-origin-line="">{t("decisions.panel.onMachine", { machine: call.machineLabel || syncMachine })}</span> : null}
							</Fact>
						) : null}
						<Fact label={t("decisions.history.raised")}>
							<time dateTime={call.raisedAt} title={raisedAtExact}>{formatTimeCompact(call.raisedAt)}</time>
						</Fact>
						{chain.length > 0 ? (
							<Fact label={t("decisions.under")}>
								{chain.map((session) => (
									<DecisionSessionChip key={session.id} machine={machine} sessionId={session.id}>
										{session.kind === "orchestrator" ? t("shell.orchestrator") : shortSessionName(session.title || session.id)}
									</DecisionSessionChip>
								))}
							</Fact>
						) : null}
					</dl>
					{project ? (
						<Button type="button" size="xs" variant="quiet" className="self-start" onClick={() => leave(() => { void navigate(projectNavigateTarget(project.projectId, project.host)); })}>
							{t("shell.openProjectDashboard", { name: call.projectName || project.projectId })}
						</Button>
					) : null}
				</section>
				{children}
			</div>
		</div>
	);
}
