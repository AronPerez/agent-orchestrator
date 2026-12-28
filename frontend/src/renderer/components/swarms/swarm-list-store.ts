import { create } from "zustand";
import { swarmEntryKey, type SwarmFilter } from "../../hooks/useSwarms";
import type { HostId } from "../../lib/hosts";

/** Where a swarm's page was opened from, which its way back names. */
export type SwarmOrigin = "list" | "home" | "search";

// How the list of swarms was left, so coming back from a swarm's page returns
// to the same rows. Kept for this window only.

type SwarmListState = {
	filter: SwarmFilter;
	search: string;
	/** "Show all" was pressed for the ended swarms, or for the waiting ones. */
	allPast: boolean;
	allWaiting: boolean;
	scrollTop: number;
	/** The row opened last, which takes the keyboard again on the way back. */
	openedKey?: string;
	openedFrom: SwarmOrigin;
	/** The page's own way back was taken, so Home gives its row the keyboard. */
	returning: boolean;
	/** The words that found the swarm in Search, and those the palette is to open with. */
	openedSearch?: string;
	paletteQuery?: string;
	/** The swarm whose page is on screen. */
	shownKey?: string;
};

const START: SwarmListState = { filter: "all", search: "", allPast: false, allWaiting: false, scrollTop: 0, openedKey: undefined, openedFrom: "list", returning: false, openedSearch: undefined, paletteQuery: undefined, shownKey: undefined };

export const useSwarmListStore = create<SwarmListState>(() => START);

export const resetSwarmList = () => useSwarmListStore.setState(START, true);

/** Opening the swarm already on screen would put a second history entry over its page. */
export const isSwarmShown = (swarmId: string, hostId?: HostId) => useSwarmListStore.getState().shownKey === swarmEntryKey(swarmId, hostId);
