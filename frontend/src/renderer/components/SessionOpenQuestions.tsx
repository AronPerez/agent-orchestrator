import { InspectorSection } from "@aoagents/product-ui";
import { useNavigate } from "@tanstack/react-router";
import { useId, useMemo, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { useDecisionBoard } from "../hooks/useDecisionInbox";
import { useDecisionMachine } from "../hooks/useDecisionSessionTarget";
import type { DecisionCall } from "../lib/decision-inbox";
import { affectedDecisionSessions } from "../lib/decision-affected-sessions";
import { waitingCalls } from "../lib/decision-queue";
import { findDecisionSession } from "../lib/decision-session-target";
import { LOCAL_HOST, type HostId } from "../lib/hosts";
import type { WorkspaceSession } from "../types/workspace";
import { Button } from "./ui/button";

/** The calls a session raised that still wait for the person. */
export function sessionCalls(board: ReturnType<typeof useDecisionBoard>, session: WorkspaceSession, host: HostId): DecisionCall[] {
	if (session.cloud || board.isError || !board.data) return [];
	const { calls = [], servingHostId } = board.data;
	const computerId = host === LOCAL_HOST ? servingHostId : host;
	return waitingCalls(calls).filter((call) => call.hostId === computerId && call.ownerSessionId === session.id);
}

function useSessionCalls(session: WorkspaceSession, host: HostId): DecisionCall[] {
	return sessionCalls(useDecisionBoard(), session, host);
}

function OpenQuestion({ call, only, affected }: { call: DecisionCall; only: boolean; affected: number }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const titleId = useId();
	return (
		<li className="flex min-w-0 flex-col items-start gap-2">
			<p className="w-full text-sm text-foreground wrap-anywhere" id={titleId}>{call.title}</p>
			<div className="flex flex-wrap items-center gap-2">
				<Button
					aria-describedby={titleId}
					onClick={() => void navigate({ to: "/decisions", search: { view: "needs", call: call.id } })}
					size="sm"
					type="button"
					variant={only ? "primary" : "secondary"}
				>
					{t("inspector.openDecision")}
				</Button>
				{affected > 0 && <span className="text-xs text-muted-foreground">{t("decisions.sessionsAffected", { count: affected })}</span>}
			</div>
		</li>
	);
}

type Frame = (title: string, questions: ReactNode) => ReactNode;

function NeedsYouSection({ calls, frame, host, sessionId }: { calls: [DecisionCall, ...DecisionCall[]]; frame?: Frame; host: HostId; sessionId: string }) {
	const { t } = useTranslation();
	const machine = useDecisionMachine(calls[0]);
	const workspaces = machine.kind === "ready" ? machine.workspaces : undefined;
	const machineHost = machine.kind === "ready" ? machine.host : undefined;
	const affected = useMemo(() => workspaces && machineHost ? affectedDecisionSessions({ kind: "ready", host: machineHost, workspaces }, sessionId) : undefined, [workspaces, machineHost, sessionId]);
	if (machine.kind !== "ready" || machine.host !== host || !findDecisionSession(machine, sessionId)) return null;
	const count = affected?.some((session) => session.id !== sessionId) ? affected.length : 0;
	const questions = calls.map((call) => <OpenQuestion affected={count} call={call} key={call.id} only={calls.length === 1} />);
	if (frame) return frame(t("decisions.state.needsYou"), questions);
	return (
		<InspectorSection surface={false} title={t("decisions.state.needsYou")}>
			<ul className="flex flex-col gap-3">{questions}</ul>
		</InspectorSection>
	);
}

export function SessionOpenQuestions({ frame, hostId = LOCAL_HOST, session }: { frame?: Frame; hostId?: HostId; session: WorkspaceSession }) {
	const [first, ...rest] = useSessionCalls(session, hostId);
	// The machine lookup reads workspace lists, so it waits for a question.
	return first ? <NeedsYouSection calls={[first, ...rest]} frame={frame} host={hostId} sessionId={session.id} /> : null;
}
