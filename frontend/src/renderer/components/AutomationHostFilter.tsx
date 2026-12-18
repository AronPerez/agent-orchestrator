import type { RefObject } from "react";
import { flushSync } from "react-dom";
import type { TFunction } from "i18next";
import { Laptop } from "@/components/app-icons";
import { FilterChip } from "./PageToolbar";
import { Button } from "./ui/button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuLabel,
	DropdownMenuRadioGroup,
	DropdownMenuRadioItem,
	DropdownMenuTrigger,
} from "./ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

type HostOption = { id: string; name: string };

type AutomationHostFilterProps = {
	t: TFunction;
	hostFilter: string;
	hostOption?: HostOption;
	hostFilterRef: RefObject<HTMLButtonElement | null>;
	setHostFilter: (value: string) => void;
};

export function AutomationHostFilter({ t, hostOptions, hostFilter, hostOption, hostFilterRef, setHostFilter }: AutomationHostFilterProps & { hostOptions: HostOption[] }) {
	return (
		hostOptions.length > 1 ? (
			<DropdownMenu>
				<Tooltip>
					<TooltipTrigger asChild>
						<DropdownMenuTrigger asChild>
							<Button ref={hostFilterRef} type="button" size="icon-sm" variant="quiet" aria-label={hostFilter ? `${t("automations.host.filterLabel")}: ${hostOption?.name ?? hostFilter}` : t("automations.host.filterLabel")} data-active={hostFilter ? "true" : undefined}>
								<Laptop aria-hidden="true" className="size-icon-sm" />
							</Button>
						</DropdownMenuTrigger>
					</TooltipTrigger>
					<TooltipContent side="bottom">{t("automations.host.filterLabel")}</TooltipContent>
				</Tooltip>
				<DropdownMenuContent align="end" className="max-h-96 min-w-52 overflow-y-auto" data-browser-native-overlay="true">
					<DropdownMenuLabel>{t("automations.host.filter")}</DropdownMenuLabel>
					<DropdownMenuRadioGroup value={hostFilter} onValueChange={setHostFilter}>
						<DropdownMenuRadioItem value="">{t("automations.host.all")}</DropdownMenuRadioItem>
						{hostOptions.map((option) => <DropdownMenuRadioItem key={option.id} value={option.id}><span className="truncate">{option.name}</span></DropdownMenuRadioItem>)}
					</DropdownMenuRadioGroup>
				</DropdownMenuContent>
			</DropdownMenu>
		) : null
	);
}

export function AutomationHostFilterChip({ t, hostFilter, hostOption, hostFilterRef, setHostFilter }: AutomationHostFilterProps) {
	return (
		hostFilter ? (
			<FilterChip
				label={t("automations.host.filter")}
				value={hostOption?.name ?? hostFilter}
				removeLabel={t("automations.filter.remove", { filter: `${t("automations.host.filter")}: ${hostOption?.name ?? hostFilter}` })}
				onRemove={() => {
					// The chip leaves with the filter; focus goes to the control that set it.
					flushSync(() => setHostFilter(""));
					hostFilterRef.current?.focus();
				}}
			/>
		) : null
	);
}
