import type { useNavigate } from "@tanstack/react-router";
import type { KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { swarmEntryKey, type SwarmEntry, type SwarmList, useSwarmSessions } from "../../hooks/useSwarms";
import { ChevronRight } from "../app-icons";
import { useSwarmStatuses } from "../swarm/useSwarmRecords";
import { Pressable } from "../ui/pressable";
import { swarmGoalText, swarmLead, swarmRowTime, swarmStanding, type SwarmStanding } from "./swarm-history";
import { isSwarmShown, useSwarmListStore, type SwarmOrigin } from "./swarm-list-store";
import { swarmQuestionText } from "./swarm-question";
import { SwarmStandingLabel } from "./SwarmStandingLabel";

// The rows of a swarm, as See all and Home list them.

export type SwarmRowData = { entry: SwarmEntry; standing: SwarmStanding; project: string; question?: string };

/** A list's swarms as rows: what waits for the person, what runs and what ended. */
export function useSwarmRows(list: Pick<SwarmList, "open" | "ended">) {
	const { sessionsOf, projectName } = useSwarmSessions();
	const rowOf = (entry: SwarmEntry, standing: SwarmStanding, question?: string): SwarmRowData => ({ entry, standing, question, project: projectName(entry.swarm, entry.hostId) });
	const answering = list.open.filter((entry) => !entry.offline);
	const statuses = useSwarmStatuses(answering, sessionsOf);
	const openRows: SwarmRowData[] = list.open.map((entry) => {
		const status = statuses[answering.indexOf(entry)];
		const standing = swarmStanding(entry.swarm, status?.state, entry.offline);
		const asked = status?.questions[0];
		const question =
			standing !== "needsYou"
				? undefined
				: asked
					? swarmQuestionText(asked, sessionsOf(entry.hostId).get(asked.sessionId)?.provider)
					: status?.calls[0]?.title;
		return rowOf(entry, standing, question);
	});
	return {
		waiting: openRows.filter((row) => row.standing === "needsYou"),
		running: openRows.filter((row) => row.standing !== "needsYou"),
		past: list.ended.map((entry) => rowOf(entry, swarmStanding(entry.swarm, undefined, entry.offline))),
	};
}

declare module "@tanstack/history" {
	interface HistoryState {
		/** How this visit to a swarm's page was opened, which its way back follows. */
		swarmOpened?: { from: SwarmOrigin; search?: string; scrollTop: number };
	}
}

/** Opens a swarm's page, noting where it was opened from for the way back. The one on screen stays as it is. */
export function openSwarmRecord(navigate: ReturnType<typeof useNavigate>, { swarm, hostId }: SwarmEntry, from: SwarmOrigin, scrollTop = 0) {
	if (isSwarmShown(swarm.id, hostId)) return;
	useSwarmListStore.setState({ openedKey: swarmEntryKey(swarm.id, hostId), openedFrom: from, returning: false, scrollTop });
	// On the visit's own history entry: a swarm opened since does not change it.
	const swarmOpened = { from, search: useSwarmListStore.getState().openedSearch, scrollTop };
	void navigate({ to: "/swarms/$swarmId", params: { swarmId: swarm.id }, search: hostId ? { host: hostId } : {}, state: { swarmOpened } });
}

export function focusSwarmRow(container: HTMLElement, key: string) {
	[...container.querySelectorAll<HTMLElement>("[data-swarm]")].find((node) => node.dataset.swarm === key)?.focus({ preventScroll: true });
}

export function moveBetweenSwarmRows(event: KeyboardEvent<HTMLElement>) {
	const rows = [...event.currentTarget.querySelectorAll<HTMLElement>("[data-swarm]")];
	const at = rows.indexOf(event.target as HTMLElement);
	if (at < 0) return;
	const to = event.key === "ArrowDown" ? at + 1 : event.key === "ArrowUp" ? at - 1 : event.key === "Home" ? 0 : event.key === "End" ? rows.length - 1 : undefined;
	if (to === undefined) return;
	event.preventDefault();
	rows[Math.max(0, Math.min(rows.length - 1, to))]?.focus();
}

export function SwarmRow({ row, onOpen }: { row: SwarmRowData; onOpen: (entry: SwarmEntry) => void }) {
	const { t, i18n } = useTranslation();
	const { swarm, hostId } = row.entry;
	const meta = [row.project, swarmRowTime(swarm.requestedAt, new Date(), i18n.language, t), swarmLead(swarm, row.question, t)].filter(Boolean).join(" · ");
	return (
		<Pressable
			className="flex w-full items-center gap-x-3 rounded-(--radius-control) px-2 py-2.5 text-start hover:bg-interactive-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring @max-[40rem]:flex-wrap @max-[40rem]:px-1.5 @max-[40rem]:py-3"
			data-swarm={swarmEntryKey(swarm.id, hostId)}
			onClick={() => onOpen(row.entry)}
		>
			{/* Narrow, the goal takes the first line, and what follows it shares the second with the state. */}
			<span className="min-w-0 flex-1 @max-[40rem]:contents">
				<span className="line-clamp-2 text-sm font-medium break-words text-foreground @max-[40rem]:basis-full">{swarmGoalText(swarm)}</span>
				<span className="mt-0.75 block min-w-0 truncate text-xs text-muted-foreground @max-[40rem]:flex-1">{meta}</span>
			</span>
			<span className="shrink-0">
				<SwarmStandingLabel standing={row.standing} />
			</span>
			<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground @max-[40rem]:hidden" />
		</Pressable>
	);
}
