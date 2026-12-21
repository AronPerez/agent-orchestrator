import { useRef, useState, type KeyboardEvent, type Ref, type RefObject } from "react";
import { flushSync } from "react-dom";
import { useTranslation } from "react-i18next";
import { useIsMobile } from "../hooks/use-mobile";
import type { ProjectOrchestratorAction } from "../hooks/useProjectOrchestratorAction";
import { getAgentActivityView } from "../lib/session-presentation";
import { captureTopbarAction } from "../lib/topbar-telemetry";
import { useOrchestratorReplyState, type OrchestratorReplyState } from "../stores/orchestrator-reply-store";
import { orchestratorReplyLabel } from "./OrchestratorReplyIcon";
import { PageTopbarMenu } from "./PageTopbarMenu";
import { DropdownMenuItem } from "./ui/dropdown-menu";

const OPEN_SEARCH_LAYOUTS = {
	besideTitle: {
		bar: "[&>div:first-child]:flex-initial [&>.workspace-topbar-actions]:flex-1! [&>.workspace-topbar-actions]:justify-end",
		field: "contents",
	},
	overTitle: {
		bar: "[&>div:first-child]:sr-only [&>.workspace-topbar-actions]:flex-1!",
		field: "contents [&>label]:w-full",
	},
	ownRow: {
		bar: "mb-11",
		field: "absolute inset-x-0 top-full border-b border-border bg-background px-3 py-2 [&>label]:w-full",
	},
};
const openSearchLayout = OPEN_SEARCH_LAYOUTS.besideTitle;
const showsReplyOnMenuButton = false;

export function useNarrowBoardSearch(query: string, inputRef: RefObject<HTMLInputElement | null>) {
	const narrow = useIsMobile();
	const menuButtonRef = useRef<HTMLButtonElement>(null);
	const [open, setOpen] = useState(false);
	const searchShown = !narrow || open || query !== "";
	return {
		narrow,
		menuButtonRef,
		searchShown,
		searchLayout: narrow && searchShown ? openSearchLayout : { bar: undefined, field: "contents" },
		openSearch: () => {
			flushSync(() => setOpen(true));
			inputRef.current?.focus();
			inputRef.current?.select();
		},
		searchEvents: {
			onFocus: () => setOpen(true),
			onBlur: () => setOpen(false),
			onKeyDown: (event: KeyboardEvent) => {
				if (narrow && query === "" && event.key === "Escape") menuButtonRef.current?.focus();
			},
		},
	};
}

/** `actions` is absent where the board offers neither Orchestrator nor New task. */
export function BoardTopbarMenu({ actions, buttonRef, onSearch }: {
	actions?: ProjectOrchestratorAction;
	buttonRef: Ref<HTMLButtonElement>;
	onSearch: () => void;
}) {
	const { t } = useTranslation();
	const searchChosen = useRef(false);
	const reply = useOrchestratorReplyState({
		projectId: actions?.projectId, hostId: actions?.hostId, orchestrator: actions?.orchestrator, viewing: false,
	});
	return (
		<PageTopbarMenu
			buttonRef={buttonRef}
			reply={showsReplyOnMenuButton ? reply : null}
			onCloseAutoFocus={(event) => {
				if (!searchChosen.current) return;
				searchChosen.current = false;
				event.preventDefault();
				onSearch();
			}}
		>
			{actions ? <ProjectRows actions={actions} reply={reply} /> : null}
			<DropdownMenuItem onSelect={() => { searchChosen.current = true; }}>{t("board.search")}</DropdownMenuItem>
		</PageTopbarMenu>
	);
}

function ProjectRows({ actions, reply }: { actions: ProjectOrchestratorAction; reply: OrchestratorReplyState }) {
	const { t } = useTranslation();
	const { orchestrator, isSpawning, isProjectRestarting, isProvisioning, openNewTask, openOrchestrator } = actions;
	const busy = isSpawning || isProjectRestarting || isProvisioning;
	const label = isProjectRestarting ? t("shell.restartingDots")
		: isProvisioning ? t("shell.provisioningDots")
		: isSpawning ? t("shell.spawningDots")
		: orchestrator ? t("shell.openOrchestrator") : t("shell.spawnOrchestrator");
	const activity = orchestrator ? getAgentActivityView(orchestrator.activity, t).label : undefined;
	return (
		<>
			<DropdownMenuItem
				data-telemetry-id="topbar.open_orchestrator"
				aria-label={orchestratorReplyLabel(activity ? `${label} · ${activity}` : label, activity && reply === "working" ? null : reply, t)}
				aria-busy={busy}
				disabled={busy}
				onSelect={() => {
					captureTopbarAction("open_orchestrator", "board");
					openOrchestrator();
				}}
			>
				{label}
			</DropdownMenuItem>
			<DropdownMenuItem
				data-telemetry-id="topbar.new_task"
				disabled={isProjectRestarting || isProvisioning}
				onSelect={() => {
					captureTopbarAction("new_task", "board");
					openNewTask();
				}}
			>
				{t("shell.newTask")}
			</DropdownMenuItem>
		</>
	);
}
