import { create } from "zustand";

// Which decision call is open over the page, opened from the bell. The shell
// draws the one overlay, so it outlives the bell: a page without a bell, such
// as Home after a redirect, does not close it or lose a note typed in it.
type DecisionOverlayState = {
	openId: string | undefined;
	/** Where focus goes when the overlay closes: the bell that opened it, while it is still on screen. */
	returnFocus: HTMLElement | null;
	open: (id: string, returnFocus: HTMLElement | null) => void;
	setOpenId: (id: string | undefined) => void;
};

export const useDecisionOverlayStore = create<DecisionOverlayState>((set) => ({
	openId: undefined,
	returnFocus: null,
	open: (id, returnFocus) => set({ openId: id, returnFocus }),
	setOpenId: (id) => set({ openId: id }),
}));
