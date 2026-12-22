import { useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { FolderTree, ListChecks } from "@/components/app-icons";
import { useTranslation } from "react-i18next";
import { useNarrowBoardSearch } from "./BoardTopbarMenu";
import { PageTopbar, PageTopbarTitle } from "./PageTopbar";
import { PageTopbarMenu } from "./PageTopbarMenu";
import { ToolbarSearch } from "./PageToolbar";
import { Button } from "./ui/button";
import { DropdownMenuItem } from "./ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

export function TopbarIconButton({ label, onClick, children }: { label: string; onClick: () => void; children: ReactNode }) {
	return (
		<Tooltip>
			<TooltipTrigger asChild>
				<Button type="button" size="icon-sm" variant="quiet" aria-label={label} onClick={onClick}>{children}</Button>
			</TooltipTrigger>
			<TooltipContent side="bottom">{label}</TooltipContent>
		</Tooltip>
	);
}

export function DecisionsTopbar({ query, onQueryChange, inputRef, scope, scopeAvailable }: {
	query: string;
	onQueryChange: (query: string) => void;
	inputRef: RefObject<HTMLInputElement | null>;
	scope?: { label: string; onSelect: () => void };
	scopeAvailable: boolean;
}) {
	const { t } = useTranslation();
	const { narrow, menuButtonRef, searchShown, searchLayout, openSearch, searchEvents } = useNarrowBoardSearch(query, inputRef);
	const searchChosen = useRef(false);
	const [scopeFits, setScopeFits] = useState(false);
	useLayoutEffect(() => {
		const header = menuButtonRef.current?.closest("header");
		if (!narrow || !header || typeof ResizeObserver === "undefined") return;
		const measure = () => setScopeFits(header.getBoundingClientRect().width >= 672);
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(header);
		return () => observer.disconnect();
	}, [menuButtonRef, narrow]);
	return <PageTopbar
		className={searchLayout.bar}
		lead={<PageTopbarTitle as="h1" icon={<ListChecks className="size-icon-sm" aria-hidden="true" />}>{t("decisions.title")}</PageTopbarTitle>}
		actions={<>
			{!narrow && scope ? <TopbarIconButton label={scope.label} onClick={scope.onSelect}><FolderTree aria-hidden="true" className="size-icon-sm" /></TopbarIconButton> : null}
			{searchShown ? <div className={searchLayout.field} {...searchEvents} onKeyDown={(event) => {
				searchEvents.onKeyDown(event);
				if (narrow && event.key === "Escape") event.preventDefault();
			}}><ToolbarSearch label={t("decisions.search")} query={query} onQueryChange={onQueryChange} inputRef={inputRef} persistent={narrow} /></div> : null}
			{narrow ? <PageTopbarMenu buttonRef={menuButtonRef} onCloseAutoFocus={(event) => {
				if (!searchChosen.current) return;
				searchChosen.current = false;
				event.preventDefault();
				openSearch();
			}}>
				{scope && scopeAvailable && scopeFits ? <DropdownMenuItem onSelect={scope.onSelect}>{scope.label}</DropdownMenuItem> : null}
				<DropdownMenuItem onSelect={() => { searchChosen.current = true; }}>{t("decisions.search")}</DropdownMenuItem>
			</PageTopbarMenu> : null}
		</>}
	/>;
}
