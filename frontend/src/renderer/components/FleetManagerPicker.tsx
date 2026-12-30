import type { FleetSessionRole } from "@aoagents/product-ui";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Bot, Check, Users, Workflow } from "@/components/app-icons";
import { boardSearchTokens } from "../lib/board-search";
import { CommandDialog, CommandEmpty, CommandInput, CommandItem, CommandList } from "./ui/command";

export type FleetManagerChoice = {
	id: string;
	title: string;
	role: FleetSessionRole;
	/** Its role and status, and its ID when another choice has the same title. */
	detail: string;
};

const ROLE_ICON = { orchestrator: Workflow, manager: Users, worker: Bot };

/** Picks who a session reports to: the command palette's list, with the present manager marked. */
export function FleetManagerPicker({ title, comingAlong, choices, currentId, onChoose, onClose, returnFocus }: {
	title: string;
	/** How many sessions below this one move with it. */
	comingAlong: number;
	choices: readonly FleetManagerChoice[];
	currentId?: string;
	onChoose: (id: string) => void;
	onClose: () => void;
	returnFocus: () => void;
}) {
	const { t } = useTranslation();
	const [query, setQuery] = useState("");
	const words = boardSearchTokens(query);
	const shown = choices.filter(({ id, title: name, detail }) => {
		const text = `${name}\n${id}\n${detail}`.toLowerCase();
		return words.every((word) => text.includes(word));
	});
	const about = comingAlong ? `${title} · ${t("fleet.comeAlong", { count: comingAlong })}` : title;
	return (
		<CommandDialog
			commandProps={{ shouldFilter: false, defaultValue: currentId, label: t("fleet.search") }}
			contentProps={{
				onCloseAutoFocus: (event) => {
					event.preventDefault();
					returnFocus();
				},
			}}
			description={about}
			onOpenChange={(open) => { if (!open) onClose(); }}
			open
			title={t("fleet.changeManager")}
		>
			<div aria-hidden="true" className="px-4 pt-3">
				<p className="text-sm font-medium">{t("fleet.changeManager")}</p>
				<p className="text-xs text-muted-foreground">{about}</p>
			</div>
			<CommandInput autoFocus onValueChange={setQuery} placeholder={t("fleet.search")} value={query} />
			<CommandList>
				<CommandEmpty>{t("fleet.searchEmptyTitle")}</CommandEmpty>
				{shown.map(({ id, title: name, role, detail }) => {
					const Icon = ROLE_ICON[role];
					return (
						<CommandItem key={id} onSelect={() => onChoose(id)} value={id}>
							<Icon aria-hidden="true" />
							<span className="flex min-w-0 flex-1 flex-col">
								<span className="truncate">{name}</span>
								<span className="truncate text-xs text-muted-foreground">{detail}</span>
							</span>
							{id === currentId ? (
								<>
									<span className="text-xs text-muted-foreground">{t("fleet.currentManager")}</span>
									<Check aria-hidden="true" />
								</>
							) : null}
						</CommandItem>
					);
				})}
			</CommandList>
		</CommandDialog>
	);
}
