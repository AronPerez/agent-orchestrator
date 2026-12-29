import {
	attentionZone,
	fleetRollupStatus,
	fleetSessionKey,
	isFleetSessionArchived,
	type FleetGroupBy,
	type FleetState,
	type SessionStatus,
} from "@aoagents/product-ui";
import { useNavigate, useRouter } from "@tanstack/react-router";
import type { TFunction } from "i18next";
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import { boardSearchText, boardSearchTokens } from "../lib/board-search";
import { LOCAL_HOST } from "../lib/hosts";
import { projectNavigateTarget, sessionNavigateTarget } from "../lib/navigate-to-session";
import { getAttentionZoneViewForZone, getSessionStatusView } from "../lib/session-presentation";
import { recordManualWorkerOpen } from "../lib/session-management-telemetry";
import type { WorkspaceSession } from "../types/workspace";

export type FleetReturn = {
	targetKey: string;
	scope?: { projectId: string; machineId: string };
	query: string;
	filter?: FleetState;
	teamKey?: string;
	groupBy: FleetGroupBy;
	layout: "down" | "right" | "mine";
	showArchived: boolean;
	/** Saved on the page being left: Back stays there even if the session is gone. */
	onBack?: boolean;
};

declare module "@tanstack/history" {
	interface HistoryState {
		fleetReturn?: FleetReturn;
	}
}

function fleetPrStatus(pr: WorkspaceSession["prs"][number]): SessionStatus {
	if (pr.ci === "failing") return "ci_failed";
	if (pr.state === "draft") return "draft";
	if (pr.review === "changes_requested") return "changes_requested";
	if (pr.reviewComments) return "commented";
	if (pr.mergeability === "mergeable") return "mergeable";
	if (pr.review === "review_required") return "review_pending";
	if (pr.mergeability === "blocked") return "pr_open";
	if (pr.review === "approved") return "approved";
	return "pr_open";
}

export function sessionRollupStatus(session: WorkspaceSession): SessionStatus {
	return fleetRollupStatus({
		status: session.status,
		isTerminated: session.isTerminated,
		activity: session.activity?.state,
		displayStatus: session.displayStatus,
		scmStatus: session.scmStatus,
		openPrStatuses: session.prs.filter((pr) => pr.state === "open" || pr.state === "draft").map(fleetPrStatus),
		hasMergedPr: session.prs.some((pr) => pr.state === "merged"),
	});
}

export function stateView(state: FleetState, t: TFunction): { label: string; dotClassName: string } {
	if (state === "idle") return { label: getSessionStatusView("idle", t).label, dotClassName: "bg-muted-foreground/60" };
	const view = getAttentionZoneViewForZone(state, t);
	return { label: view.label, dotClassName: view.dotClassName };
}

export function fleetReturnConflicts(session: WorkspaceSession, origin: FleetReturn): { filter: boolean; query: boolean } {
	const status = sessionRollupStatus(session);
	const state = isFleetSessionArchived(session) ? "done" : status === "idle" ? "idle" : attentionZone(status);
	const text = `${boardSearchText(session)}\n${session.workspaceName.toLowerCase()}`;
	return {
		filter: Boolean(origin.filter && origin.filter !== state),
		query: !boardSearchTokens(origin.query).every((word) => text.includes(word)),
	};
}

/** Open a fleet row's session on the machine it runs on (undefined: this computer). */
export function useOpenFleetSession(): (session: WorkspaceSession, hostId?: string, origin?: FleetReturn) => void {
	const navigate = useNavigate();
	const router = useRouter({ warn: false });
	return useCallback((session: WorkspaceSession, hostId?: string, origin?: FleetReturn) => {
		if (session.kind === "worker") recordManualWorkerOpen(session.id, hostId);
		if (router && origin) {
			const { href, state } = router.history.location;
			router.history.replace(href, { ...state, fleetReturn: { ...origin, onBack: true } }, { ignoreBlocker: true });
			// Unflushed, the history merges this with the push below and drops it.
			router.history.flush();
		}
		void navigate({
			...sessionNavigateTarget(session.workspaceId, session.id, hostId),
			...(origin ? { state: { fleetReturn: origin } } : {}),
		});
	}, [navigate, router]);
}

export function useFleetReturn(): [returnTo: FleetReturn | undefined, forget: () => void] {
	const router = useRouter({ warn: false });
	const [returnTo, setReturnTo] = useState(() => router?.history.location.state.fleetReturn);
	const clearSaved = useCallback(() => {
		const location = router?.history.location;
		if (location?.state.fleetReturn) router.history.replace(location.href, { ...location.state, fleetReturn: undefined });
	}, [router]);
	useEffect(clearSaved, [clearSaved]);
	return [returnTo, useCallback(() => {
		setReturnTo(undefined);
		clearSaved();
	}, [clearSaved])];
}

export function useShowInFleet(session: WorkspaceSession, hostId?: string): { show?: () => void; clears?: string } {
	const { t } = useTranslation();
	const router = useRouter({ warn: false });
	const saved = useSyncExternalStore(
		useCallback((changed: () => void) => router ? router.history.subscribe(changed) : () => {}, [router]),
		() => router?.history.location.state.fleetReturn,
	);
	const targetKey = fleetSessionKey(session.workspaceId, hostId ?? LOCAL_HOST, session.id);
	const origin = saved?.targetKey === targetKey ? saved : undefined;
	const show = useCallback(() => {
		void router?.navigate({
			...(origin?.scope ? projectNavigateTarget(origin.scope.projectId, origin.scope.machineId) : { to: "/fleet" }),
			state: { fleetReturn: origin ?? { targetKey, query: "", groupBy: "manager", layout: "down", showArchived: false } },
		});
	}, [origin, router, targetKey]);
	const conflicts = origin && fleetReturnConflicts(session, origin);
	const clears = [
		conflicts?.filter && origin?.filter ? stateView(origin.filter, t).label : undefined,
		conflicts?.query ? t("chat.excerpt.quoted", { text: origin?.query.trim() }) : undefined,
	].filter(Boolean).join(", ");
	return { show: router ? show : undefined, clears: clears || undefined };
}
