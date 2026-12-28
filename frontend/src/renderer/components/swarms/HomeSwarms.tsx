import { useNavigate } from "@tanstack/react-router";
import { useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { swarmEntryKey, useSwarmList, useSwarmSessions, type SwarmEntry } from "../../hooks/useSwarms";
import { ChevronRight } from "../app-icons";
import { Button } from "../ui/button";
import { useSwarmListStore } from "./swarm-list-store";
import { focusSwarmRow, moveBetweenSwarmRows, openSwarmRecord, SwarmRow, useSwarmRows } from "./SwarmRows";

const HOME_SWARMS = 3;

/**
 * Home's swarms under its projects: what waits for the person, then what runs,
 * then what ended. Nothing shows where none are recorded or the service keeps
 * no list.
 */
export function HomeSwarms() {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const { projectName } = useSwarmSessions();
	const list = useSwarmList({ filter: "all", search: "", everything: false, projectName });
	const { waiting, running, past } = useSwarmRows(list);
	const rows = [...waiting, ...running, ...past].slice(0, HOME_SWARMS);
	const section = useRef<HTMLElement>(null);
	const shown = rows.length > 0;

	// Back from a swarm's page, the keyboard returns to its row.
	useLayoutEffect(() => {
		const { returning, openedFrom, openedKey } = useSwarmListStore.getState();
		if (!shown || !returning || openedFrom !== "home" || !openedKey || !section.current) return;
		focusSwarmRow(section.current, openedKey);
		useSwarmListStore.setState({ returning: false, openedKey: undefined });
	}, [shown]);

	if (!shown) return null;
	const open = (entry: SwarmEntry) => openSwarmRecord(navigate, entry, "home");
	const showAllWaiting = () => {
		// A filter or search left on the list would hide some of them.
		useSwarmListStore.setState({ filter: "all", search: "", allWaiting: true });
		void navigate({ to: "/swarms" });
	};
	return (
		<section aria-label={t("swarms.title")} className="@container mt-6.5 max-sm:mt-3" onKeyDown={moveBetweenSwarmRows} ref={section}>
			<div className="mb-1.5 flex items-center justify-between gap-3 ps-2">
				<h2 className="text-sm font-medium text-foreground">{t("swarms.title")}</h2>
				<Button onClick={() => void navigate({ to: "/swarms" })} size="sm" variant="quiet">
					{t("swarms.seeAll")}
					<ChevronRight aria-hidden="true" className="size-icon-sm" />
				</Button>
			</div>
			{rows.map((row) => (
				<SwarmRow key={swarmEntryKey(row.entry.swarm.id, row.entry.hostId)} onOpen={open} row={row} />
			))}
			{waiting.length > HOME_SWARMS ? (
				<Button onClick={showAllWaiting} size="sm" variant="quiet">
					{t("swarms.showAllWaiting", { total: waiting.length })}
				</Button>
			) : null}
		</section>
	);
}
