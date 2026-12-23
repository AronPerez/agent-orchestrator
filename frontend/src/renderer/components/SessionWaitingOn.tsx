import { InspectorSection } from "@aoagents/product-ui";
import { useTranslation } from "react-i18next";
import { useCachedRemoteWorkspaces, useWorkspaceQuery } from "../hooks/useWorkspaceQuery";
import { LOCAL_HOST, type HostId } from "../lib/hosts";
import { sessionNameAndId } from "../lib/session-name-id";
import type { WorkspaceSession } from "../types/workspace";

export function SessionWaitingOn({ hostId = LOCAL_HOST, session }: { hostId?: HostId; session: WorkspaceSession }) {
	const { t } = useTranslation();
	const local = useWorkspaceQuery({ includeCloud: false, enabled: hostId === LOCAL_HOST && !session.cloud });
	const remote = useCachedRemoteWorkspaces(hostId === LOCAL_HOST ? undefined : hostId);
	if (session.cloud) return null;
	const sessions = (hostId === LOCAL_HOST ? local.data ?? [] : remote).flatMap((workspace) => workspace.sessions);
	const current = sessions.find((candidate) => candidate.id === session.id) ?? session;
	const wait = current.waitingOn;
	if (!wait) return null;
	const target = sessions.find((candidate) => candidate.id === wait.sessionId);
	return (
		<InspectorSection surface={false} title={t("inspector.waitingFor", { session: sessionNameAndId(target?.title, wait.sessionId) })}>
			{target?.isTerminated === true && <p className="mb-2 text-sm text-foreground">{t("threads.sessionEnded")}</p>}
			<p className="text-xs text-muted-foreground wrap-anywhere">{wait.note}</p>
		</InspectorSection>
	);
}
