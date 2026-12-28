import { useLocalSearchParams, useRouter } from "expo-router";
import { useEffect, useMemo, useState } from "react";
import { backOr } from "../../lib/backNavigation";
import type { HostedSession } from "../../lib/hostedRows";
import { ManagerPickerSheet } from "../../lib/ManagerPickerSheet";
import { releaseSheetResult, takeSheetResult, type ClosedSession, type ManagerChoice } from "../../lib/sheetResult";
import { useApp } from "../../lib/store";

/**
 * Who a session reports to. The list is the machine's own, not Fleet's: a
 * search, a filter or a focused team there leaves nobody out here.
 */
export default function ManagerSheetRoute() {
	const router = useRouter();
	const { resultKey, sessionId = "", hostId = "", projectId = "", closed } = useLocalSearchParams<{
		resultKey?: string; sessionId?: string; hostId?: string; projectId?: string; closed?: string;
	}>();
	const { allSessions, allOrchestrators, refreshHost } = useApp();
	const [refreshing, setRefreshing] = useState(false);
	useEffect(() => () => releaseSheetResult(resultKey), [resultKey]);

	const closedSessions = useMemo(
		() => (closed ? JSON.parse(closed) as ClosedSession[] : []).map((session) => ({ ...session, hostId, projectId, status: "terminated", isTerminated: true }) as HostedSession),
		[closed, hostId, projectId],
	);
	const here = (row: { hostId: string; projectId: string }) => row.hostId === hostId && row.projectId === projectId;
	const sessions = allSessions.filter(here);
	const listed = new Set(sessions.map((session) => session.id));
	const refresh = async () => {
		setRefreshing(true);
		try { await refreshHost(hostId); } finally { setRefreshing(false); }
	};
	return (
		<ManagerPickerSheet
			sessionId={sessionId}
			sessions={[...sessions, ...closedSessions.filter((session) => !listed.has(session.id))]}
			orchestrators={allOrchestrators.filter(here)}
			onClose={() => backOr(router)}
			onSelect={(choice) => takeSheetResult<ManagerChoice>(resultKey)?.(choice)}
			refreshing={refreshing}
			onRefresh={refresh}
		/>
	);
}

export { SheetErrorBoundary as ErrorBoundary } from "../../lib/RouteErrorBoundary";
