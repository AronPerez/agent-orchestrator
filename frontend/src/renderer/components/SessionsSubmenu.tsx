import { Chat } from "@/components/app-icons";
import { type QueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { useCloudMeUserId } from "../hooks/useCloudMeUserId";
import { useRemoteWorkspaces, useWorkspaceQuery, workspaceQueryOptions } from "../hooks/useWorkspaceQuery";
import { getSessionRowIndicator } from "../lib/session-presentation";
import { sessionUiKey } from "../lib/hosts";
import { sessionMenuGroups } from "../lib/session-menu";
import { cn } from "../lib/utils";
import { useSidebarViewStore } from "../stores/sidebar-view-store";
import { ownScratchpadWorkspaces, type WorkspaceSession, type WorkspaceSummary } from "../types/workspace";
import { BotMascot } from "./bots/BotMascot";
import { sidebarOrchestrators, sidebarWorkerOwners } from "./projectbots/ProjectBotsSidebar";
import { SessionMessageAge, SessionStatusDot } from "./SessionRowStatus";
import { ListSubmenu } from "./ListSubmenu";
import { DropdownMenuGroup, DropdownMenuItem, DropdownMenuLabel } from "./ui/dropdown-menu";

export function prefetchSessionsMenu(queryClient: QueryClient): void {
	void queryClient.prefetchQuery(workspaceQueryOptions);
}

export function useRecentMenuSessions(exclude: readonly string[], limit: number): WorkspaceSession[] {
	const local = useWorkspaceQuery().data;
	const remote = useRemoteWorkspaces().data;
	const workspaces = useMemo(() => [...(local ?? []), ...remote], [local, remote]);
	const excludeKey = exclude.join("\n");
	return useMemo(() => {
		const groups = sessionMenuGroups(workspaces ?? [], [], new Map(), new Set(excludeKey ? excludeKey.split("\n") : []));
		return (groups[0]?.sessions ?? []).slice(0, limit);
	}, [excludeKey, limit, workspaces]);
}

export function SessionMenuItem({ session, onOpen }: { session: WorkspaceSession; onOpen: (session: WorkspaceSession) => void }) {
	const indicator = getSessionRowIndicator(session);
	const startFailed = indicator === "attention" && session.provisionState === "failed";
	return (
		<DropdownMenuItem
			data-session-id={session.id}
			onSelect={() => onOpen(session)}
			textValue={session.title || session.id}
		>
			{/* ! because the row's [&_svg] colour outranks the mark's own. */}
			<span className={cn("inline-flex size-icon-sm shrink-0 items-center justify-center", startFailed && "[&_svg]:text-destructive!")}>
				<SessionStatusDot indicator={indicator} session={session} />
			</span>
			<span className="min-w-0 flex-1 truncate">{session.title || session.id}</span>
			<SessionMessageAge inline session={session} />
		</DropdownMenuItem>
	);
}

export function SessionsSubmenu({ exclude, icon = false, label, onOpen, testId }: {
	exclude: readonly string[];
	icon?: boolean;
	label?: string;
	onOpen: (session: WorkspaceSession) => void;
	testId: string;
}) {
	const { t } = useTranslation();
	const [query, setQuery] = useState("");
	const local = useWorkspaceQuery().data;
	const remote = useRemoteWorkspaces().data;
	const liveWorkspaces = useMemo(() => [...(local ?? []), ...remote], [local, remote]);
	const [openedWorkspaces, setOpenedWorkspaces] = useState<WorkspaceSummary[]>();
	const workspaces = openedWorkspaces ?? liveWorkspaces;
	const orchestratorProjectIds = useSidebarViewStore((state) => state.orchestratorProjectIds);
	const orchestratorOrder = useSidebarViewStore((state) => state.orchestratorOrder);
	const orchestratorSort = useSidebarViewStore((state) => state.orchestratorSort);
	const liveActivityAt = useSidebarViewStore((state) => state.orchestratorActivityAt);
	const [openedActivityAt, setOpenedActivityAt] = useState<typeof liveActivityAt>();
	const orchestratorActivityAt = openedActivityAt ?? liveActivityAt;
	const pinnedOrchestratorIds = useSidebarViewStore((state) => state.pinnedOrchestratorIds);
	const cloudUserId = useCloudMeUserId();
	const excludeKey = exclude.join("\n");
	const groups = useMemo(() => {
		const all = workspaces ?? [];
		const scratchpads = new Set(ownScratchpadWorkspaces(all));
		const projects = all.filter((workspace) => !scratchpads.has(workspace));
		const owners = sidebarWorkerOwners(all);
		const orchestrators = sidebarOrchestrators(projects, [], { orchestratorProjectIds, orchestratorOrder, orchestratorSort, orchestratorActivityAt, pinnedOrchestratorIds, cloudUserId }, owners);
		return sessionMenuGroups(all, orchestrators, owners, new Set(excludeKey ? excludeKey.split("\n") : []), query);
	}, [cloudUserId, excludeKey, orchestratorActivityAt, orchestratorOrder, orchestratorProjectIds, orchestratorSort, pinnedOrchestratorIds, query, workspaces]);
	const search = { label: t("sessionsMenu.search"), query, setQuery };
	return (
		<ListSubmenu
			empty={groups.length === 0 ? (query.trim() ? t("board.searchNoMatches", { query: query.trim() }) : t("sessionsMenu.empty")) : undefined}
			onOpenChange={(open) => {
				setOpenedWorkspaces(open ? liveWorkspaces : undefined);
				setOpenedActivityAt(open ? liveActivityAt : undefined);
				if (!open) setQuery("");
			}}
			search={search}
			testId={testId}
			trigger={<>
				{icon ? <span className="inline-flex size-icon-sm shrink-0 items-center justify-center [&_svg]:size-icon-sm"><Chat aria-hidden="true" /></span> : null}
				<span className="truncate">{label ?? t("shell.sessions")}</span>
			</>}
		>
			{groups.map((group) => (
				<DropdownMenuGroup aria-label={group.orchestrator?.name ?? t("shell.standaloneSessions")} key={group.key}>
					<DropdownMenuLabel><span className="flex items-center gap-1.5">
						{group.orchestrator ? <BotMascot color={group.orchestrator.color} size="xs" /> : null}
						<span className="min-w-0 truncate">{group.orchestrator?.name ?? t("shell.standaloneSessions")}</span>
					</span></DropdownMenuLabel>
					{group.sessions.map((session) => <SessionMenuItem key={sessionUiKey(session.id, session.hostId)} onOpen={onOpen} session={session} />)}
				</DropdownMenuGroup>
			))}
		</ListSubmenu>
	);
}
