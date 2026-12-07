/**
 * How a surface's EntityLink opens what it names. Only what the app already knows
 * opens: a session it lists, a pull request a session owns, a file or artifact of
 * this chat's session, a decision. Anything else, and every branch, stays a label,
 * so text from an agent never becomes a URL.
 */
import { createContext, useCallback, type ReactNode } from "react";
import { artifactAtPath } from "../../../../../../packages/shared/artifacts/deliverables";
import { useSessionScmSummary } from "../../../hooks/useSessionScmSummary";
import type { A2uiChat } from "../../../lib/a2ui";
import { decisionLink, parseDecisionLink } from "../../../lib/decision-links";
import { openLinkInSystemBrowser } from "../../../lib/external-link-policy";
import { useNavigateToSession } from "../../../lib/navigate-to-session";
import { sessionPRDisplaySummaries } from "../../../lib/pr-display";
import { useDecisionLinkNavigation } from "../../../lib/use-decision-link-navigation";
import { useSessionLinkSource } from "../../../lib/use-session-link-navigation";
import { useUiStore } from "../../../stores/ui-store";

export type EntityOpener = (kind: string, ref: string) => (() => void) | undefined;

export const EntityOpenContext = createContext<EntityOpener>(() => undefined);

/** Whether url is the pull request (or merge request) written as `owner/repo#number`. */
function isPullRequest(url: string, ref: string): boolean {
	const [repository, number] = ref.split("#");
	const path = URL.canParse(url) ? new URL(url).pathname.toLowerCase() : "";
	const prefix = `/${repository}`.toLowerCase();
	return path === `${prefix}/pull/${number}` || path === `${prefix}/-/merge_requests/${number}`;
}

export function ChatEntityOpener({ chat, children }: { chat: A2uiChat; children: ReactNode }) {
	const { session, hostId, filePaths, openFile, openPullRequest } = chat;
	const { workspaces } = useSessionLinkSource(hostId, session.cloud ? "cloud" : undefined);
	const navigateToSession = useNavigateToSession();
	const openDecision = useDecisionLinkNavigation();
	const requestWorkspaceFileOpen = useUiStore((state) => state.requestWorkspaceFileOpen);
	// The chat session's PRs as its Summary card lists them, which is what the PR opener knows.
	const scm = useSessionScmSummary(session.id, !session.cloud, undefined, false, hostId).data;
	const open = useCallback<EntityOpener>((kind, ref) => {
		const sessions = workspaces.flatMap((workspace) => workspace.sessions);
		switch (kind) {
			case "session": {
				// Opening shows the session as it is; a finished one is not restarted.
				const target = sessions.find((candidate) => candidate.id === ref);
				return target && (() => navigateToSession(target.workspaceId, target.id, hostId));
			}
			case "decision": {
				const link = decisionLink(ref);
				return parseDecisionLink(link) ? () => void openDecision(link) : undefined;
			}
			case "artifact": {
				const artifact = artifactAtPath(session.artifactFiles, ref);
				return artifact && (() => requestWorkspaceFileOpen(session.id, artifact.path, hostId, "artifact"));
			}
			case "file":
				// A path the list does not hold would open a same-named file elsewhere, even
				// when the list was cut short, so it stays a label.
				return openFile && filePaths.includes(ref) ? () => openFile(ref) : undefined;
			case "pullRequest": {
				// A summary may hold the API's address in `url` and the web one in `htmlUrl`.
				const url = [
					...sessionPRDisplaySummaries(session, scm?.prs).flatMap((pr) => [pr.htmlUrl, pr.url]),
					...sessions.flatMap((candidate) => candidate.prs.map((pr) => pr.url)),
				].find((candidate) => candidate && isPullRequest(candidate, ref));
				return url ? () => { if (!openPullRequest?.(url)) void openLinkInSystemBrowser(url); } : undefined;
			}
			default:
				return undefined;
		}
	}, [workspaces, session, hostId, filePaths, openFile, openPullRequest, navigateToSession, openDecision, requestWorkspaceFileOpen, scm]);
	return <EntityOpenContext.Provider value={open}>{children}</EntityOpenContext.Provider>;
}
