import type { ReactNode, Ref } from "react";
import { useTranslation } from "react-i18next";
import { MoreVertical } from "@/components/app-icons";
import { Button } from "./ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "./ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

export function PageTopbarMenu({ buttonRef, children, onCloseAutoFocus }: {
	buttonRef?: Ref<HTMLButtonElement>;
	children: ReactNode;
	onCloseAutoFocus?: (event: Event) => void;
}) {
	const { t } = useTranslation();
	const label = t("files.moreFileActions");
	return (
		<DropdownMenu>
			<Tooltip>
				<TooltipTrigger asChild>
					<DropdownMenuTrigger asChild>
						<Button ref={buttonRef} type="button" size="icon-sm" variant="quiet" aria-label={label}>
							<MoreVertical aria-hidden="true" className="size-icon-sm" />
						</Button>
					</DropdownMenuTrigger>
				</TooltipTrigger>
				<TooltipContent side="bottom">{label}</TooltipContent>
			</Tooltip>
			<DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
				{children}
			</DropdownMenuContent>
		</DropdownMenu>
	);
}
