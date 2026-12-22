import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { runAppShortcut } from "../hooks/useAppShortcut";
import { useProjectOrchestratorAction } from "../hooks/useProjectOrchestratorAction";
import { useWorkspaceScope } from "../hooks/useWorkspaceQuery";
import { projectNavigateTarget } from "../lib/navigate-to-session";
import { isMacPlatform } from "../lib/platform";
import { captureTopbarAction } from "../lib/topbar-telemetry";
import { useOrchestratorReplyState } from "../stores/orchestrator-reply-store";
import { isOrchestratorSession, isScratchpadWorkspace, STANDALONE_WORKSPACE_ID, type WorkspaceSession } from "../types/workspace";
import { useMenuKit } from "./menu-model";
import { OrchestratorReplyIcon, orchestratorReplyLabel } from "./OrchestratorReplyIcon";
import { useShortcutKeys } from "./ui/tooltip";

export function SessionTabProjectMenu({ session }: { session: WorkspaceSession }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const kit = useMenuKit();
	const scope = useWorkspaceScope(session.workspaceId, session.id, session.hostId).data;
	const supported = !isScratchpadWorkspace(scope?.project) && session.workspaceId !== STANDALONE_WORKSPACE_ID;
	const actions = useProjectOrchestratorAction({
		projectId: supported ? session.workspaceId : undefined,
		project: supported ? scope?.project : undefined,
		orchestrator: supported ? scope?.orchestrator : undefined,
		source: "topbar", sessionId: session.id, hostId: session.hostId,
	});
	const isOrchestrator = isOrchestratorSession(session);
	const reply = useOrchestratorReplyState({ projectId: supported ? session.workspaceId : undefined, hostId: session.hostId, orchestrator: scope?.orchestrator, viewing: isOrchestrator });
	const keys = useShortcutKeys("new-session");
	if (!supported) return null;
	const view = isOrchestrator ? "orchestrator" : "worker";
	return <>
		{isOrchestrator ? <>
			<kit.Item data-telemetry-id="topbar.open_board" onSelect={() => {
				captureTopbarAction("open_board", view);
				void navigate(projectNavigateTarget(session.workspaceId, session.hostId));
			}}>{t("shell.board")}</kit.Item>
			<kit.Item data-telemetry-id="topbar.new_task" disabled={actions.isProjectRestarting || actions.isProvisioning} onSelect={() => {
				captureTopbarAction("new_task", view);
				actions.openNewTask();
			}}>
				{t("shell.newTask")}
				{keys ? <kit.Shortcut aria-hidden="true">{keys.join(isMacPlatform() ? "" : "+")}</kit.Shortcut> : null}
			</kit.Item>
		</> : <kit.Item
			data-telemetry-id="topbar.open_orchestrator"
			aria-label={orchestratorReplyLabel(t("shell.openOrchestrator"), reply, t)}
			disabled={actions.isSpawning || actions.isProjectRestarting || actions.isProvisioning}
			onSelect={() => {
				captureTopbarAction("open_orchestrator", view);
				runAppShortcut({ id: "open-orchestrator" });
			}}
		>
			<OrchestratorReplyIcon className="size-icon-sm" reply={reply} surface="topbar" />
			{t("shell.openOrchestrator")}
		</kit.Item>}
		<kit.Separator />
	</>;
}
