import type { ReactNode, Ref } from "react";
import { useTranslation } from "react-i18next";
import { MoreVertical } from "@/components/app-icons";
import type { OrchestratorReplyState } from "../stores/orchestrator-reply-store";
import { orchestratorReplyLabel, ReplyBadge } from "./OrchestratorReplyIcon";
import { Button } from "./ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "./ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

export function PageTopbarMenu({ buttonRef, children, onCloseAutoFocus, reply = null }: {
	buttonRef?: Ref<HTMLButtonElement>;
	children: ReactNode;
	onCloseAutoFocus?: (event: Event) => void;
	/** The orchestrator reply this button stands in for, as a corner dot. */
	reply?: OrchestratorReplyState;
}) {
	const { t } = useTranslation();
	const label = orchestratorReplyLabel(t("files.moreFileActions"), reply, t);
	return (
		<DropdownMenu>
			<Tooltip>
				<TooltipTrigger asChild>
					<DropdownMenuTrigger asChild>
						<Button ref={buttonRef} type="button" size="icon-sm" variant="quiet" aria-label={label}>
							<span className="relative inline-flex">
								<MoreVertical aria-hidden="true" className="size-icon-sm" />
								{reply ? <ReplyBadge reply={reply} surface="topbar" /> : null}
							</span>
						</Button>
					</DropdownMenuTrigger>
				</TooltipTrigger>
				<TooltipContent data-board-topbar-menu-tooltip="" side="bottom">{label}</TooltipContent>
			</Tooltip>
			<DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
				{children}
			</DropdownMenuContent>
		</DropdownMenu>
	);
}
