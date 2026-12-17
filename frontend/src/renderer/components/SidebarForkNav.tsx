import { useCallback, type ComponentType, type ReactNode } from "react";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { FolderTree, Layers, ListChecks } from "@/components/app-icons";
import { useDecisionBoard } from "../hooks/useDecisionInbox";
import { formatDecisionCount } from "../lib/decisions-route";
import { SidebarMenuItem, useSidebar } from "./ui/sidebar";

export function SidebarForkNav({ Row, children }: {
	Row: ComponentType<{ active?: boolean; ariaLabel?: string; icon: ReactNode; label: string; onClick: () => void; tooltip?: string; trailing?: string; trailingTone?: "needs-you" }>;
	children: ReactNode;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const pathname = useRouterState({ select: (state) => state.location.pathname });
	// The page opens on what waits for the person when anything does, otherwise on the board.
	// Before the count is known the page decides, once it has loaded.
	const goDecisions = useCallback((waiting: number | undefined) => void navigate({
		to: "/decisions",
		search: waiting === undefined ? { view: "auto" } : waiting > 0 ? { view: "needs" } : {},
	}), [navigate]);
	const goFleet = useCallback(() => void navigate({ to: "/fleet" }), [navigate]);
	const goBacklog = useCallback(() => void navigate({ to: "/backlog" }), [navigate]);
	const isCollapsed = useSidebar().state === "collapsed";
	// The page shares this query, so the count is the board's exact Needs-you
	// number. A failed or still-loading board shows no count rather than zero.
	const decisionBoard = useDecisionBoard();
	const decisionsNeedingYou = decisionBoard.isError ? undefined : decisionBoard.data?.needsYouCount;
	const decisionsBadge = typeof decisionsNeedingYou === "number" ? formatDecisionCount(decisionsNeedingYou) : undefined;
	return (
		<>
			<SidebarMenuItem>
				<Row
					active={pathname === "/decisions"}
					ariaLabel={decisionsBadge ? t("decisions.navNeedsYou", { count: decisionsNeedingYou }) : undefined}
					icon={<ListChecks aria-hidden="true" />}
					label={t("decisions.title")}
					onClick={() => goDecisions(decisionsNeedingYou)}
					tooltip={isCollapsed ? t("decisions.title") : undefined}
					trailing={decisionsBadge}
					trailingTone="needs-you"
				/>
			</SidebarMenuItem>
			{children}
			<SidebarMenuItem>
				<Row
					active={pathname === "/fleet"}
					ariaLabel={t("fleet.title")}
					icon={<FolderTree aria-hidden="true" />}
					label={t("fleet.tab")}
					onClick={goFleet}
					tooltip={isCollapsed ? t("fleet.tab") : undefined}
				/>
			</SidebarMenuItem>
			<SidebarMenuItem>
				<Row
					active={pathname === "/backlog"}
					icon={<Layers aria-hidden="true" />}
					label={t("backlog.tab")}
					onClick={goBacklog}
					tooltip={isCollapsed ? t("backlog.tab") : undefined}
				/>
			</SidebarMenuItem>
		</>
	);
}
