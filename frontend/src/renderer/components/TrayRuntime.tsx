import { useEffect, useRef } from "react";
import { useWorkspaceTraySessions } from "../hooks/useWorkspaceQuery";
import { aoBridge } from "../lib/bridge";
import { useNavigateToAlertedSession } from "../lib/uncover-session";

export function TrayRuntime() {
	const sessions = useWorkspaceTraySessions().data ?? [];
	const navigateToSession = useNavigateToAlertedSession();

	const lastPushed = useRef<string | null>(null);
	const serialized = JSON.stringify(sessions);
	useEffect(() => {
		if (lastPushed.current === serialized) return;
		lastPushed.current = serialized;
		aoBridge.tray.setAttentionState({ sessions });
	}, [serialized, sessions]);

	useEffect(() => {
		return aoBridge.tray.onOpenSession((target) => {
			navigateToSession(target.projectId, target.sessionId);
		});
	}, [navigateToSession]);

	return null;
}
