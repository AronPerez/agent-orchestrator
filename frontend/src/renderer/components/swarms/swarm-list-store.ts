import { create } from "zustand";
import type { SwarmFilter } from "../../hooks/useSwarms";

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
};

const START: SwarmListState = { filter: "all", search: "", allPast: false, allWaiting: false, scrollTop: 0, openedKey: undefined };

export const useSwarmListStore = create<SwarmListState>(() => START);

export const resetSwarmList = () => useSwarmListStore.setState(START, true);
