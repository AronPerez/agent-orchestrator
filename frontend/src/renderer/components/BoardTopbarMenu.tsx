import { useEffect, useRef, useState, type KeyboardEvent, type Ref, type RefObject } from "react";
import { flushSync } from "react-dom";
import { useTranslation } from "react-i18next";
import type { AppShortcutId } from "../../shared/shortcuts";
import { useIsMobile } from "../hooks/use-mobile";
import type { ProjectOrchestratorAction } from "../hooks/useProjectOrchestratorAction";
import { isMacPlatform } from "../lib/platform";
import { getAgentActivityView } from "../lib/session-presentation";
import { captureTopbarAction } from "../lib/topbar-telemetry";
import { cn } from "../lib/utils";
import { useOrchestratorReplyState, type OrchestratorReplyState } from "../stores/orchestrator-reply-store";
import { orchestratorReplyLabel } from "./OrchestratorReplyIcon";
import { dropdownMenuKit } from "./menu-model";
import { PageTopbarMenu } from "./PageTopbarMenu";
import { DropdownMenuItem, DropdownMenuSeparator } from "./ui/dropdown-menu";
import { useShortcutKeys } from "./ui/tooltip";

const OPEN_SEARCH_LAYOUTS = {
	overTitle: {
		bar: "[&>div:first-child]:sr-only [&>.workspace-topbar-actions]:flex-1!",
		field: "contents [&>label]:w-full",
	},
	ownRow: {
		bar: "mb-11",
		field: "absolute inset-x-0 top-full px-3 py-1.5 [&>label]:w-full",
	},
};
const openSearchLayout = OPEN_SEARCH_LAYOUTS.ownRow;
const showsReplyOnMenuButton = false;
const guestLeavesFromMenu = true;

export function useNarrowBoardSearch(query: string, inputRef: RefObject<HTMLInputElement | null>) {
	const narrow = useIsMobile();
	const menuButtonRef = useRef<HTMLButtonElement>(null);
	const [open, setOpen] = useState(false);
	const pressing = useRef(false);
	// Closing the field moves the board, so a press outside it closes it only
	// once the click has landed.
	useEffect(() => {
		if (!narrow || !open) return;
		const press = () => { pressing.current = true; };
		const release = () => {
			pressing.current = false;
			setTimeout(() => {
				if (document.activeElement !== inputRef.current) setOpen(false);
			});
		};
		const listeners = new AbortController();
		const options = { capture: true, signal: listeners.signal };
		window.addEventListener("pointerdown", press, options);
		window.addEventListener("pointerup", release, options);
		window.addEventListener("pointercancel", release, options);
		return () => {
			pressing.current = false;
			listeners.abort();
		};
	}, [inputRef, narrow, open]);
	const searchShown = !narrow || open || query !== "";
	return {
		narrow,
		menuButtonRef,
		leavesFromMenu: narrow && guestLeavesFromMenu,
		searchShown,
		searchLayout: narrow && searchShown ? openSearchLayout : { bar: undefined, field: "contents" },
		openSearch: () => {
			flushSync(() => setOpen(true));
			inputRef.current?.focus();
			inputRef.current?.select();
		},
		searchEvents: {
			onFocus: () => setOpen(true),
			onBlur: () => {
				if (!pressing.current) setOpen(false);
			},
			onKeyDown: (event: KeyboardEvent) => {
				if (narrow && query === "" && event.key === "Escape") menuButtonRef.current?.focus();
			},
		},
	};
}

/** `actions` is absent where the board offers neither Orchestrator nor New task. */
export function BoardTopbarMenu({ actions, buttonRef, onLeave, onSearch }: {
	actions?: ProjectOrchestratorAction;
	buttonRef: Ref<HTMLButtonElement>;
	onLeave?: () => void;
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
			reply={showsReplyOnMenuButton && reply === "unread" ? reply : null}
			onCloseAutoFocus={(event) => {
				if (!searchChosen.current) return;
				searchChosen.current = false;
				event.preventDefault();
				onSearch();
			}}
		>
			{actions ? <ProjectRows actions={actions} reply={reply} /> : null}
			<DropdownMenuItem onSelect={() => { searchChosen.current = true; }}>{t("board.search")}<ShortcutHint id="find-in-chat" /></DropdownMenuItem>
			{onLeave ? <><DropdownMenuSeparator /><DropdownMenuItem onSelect={onLeave}>{t("share.leaveProject")}</DropdownMenuItem></> : null}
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
				{reply ? <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full", reply === "unread" ? "bg-primary" : "animate-status-pulse bg-muted-foreground motion-reduce:animate-none")} data-orchestrator-reply={reply} /> : null}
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
				<ShortcutHint id="new-session" />
			</DropdownMenuItem>
			<DropdownMenuSeparator />
		</>
	);
}

function ShortcutHint({ id }: { id: AppShortcutId }) {
	const keys = useShortcutKeys(id);
	return keys ? <dropdownMenuKit.Shortcut aria-hidden="true">{keys.join(isMacPlatform() ? "" : "+")}</dropdownMenuKit.Shortcut> : null;
}
