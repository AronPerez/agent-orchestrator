import { createContext, useContext } from "react";

/**
 * How a link inside a decision's view opens what it names: a session, a file,
 * another decision. On a page it goes straight there. Over the page, the
 * overlay asks about unsent text, then the link goes, and the overlay closes
 * once it has: also when the link names the page already underneath. `open`
 * returns false when it opened nothing (a file whose session is gone); the
 * overlay and its text then stay.
 */
export type DecisionLeave = (open: () => boolean | void) => void;

const DecisionLeaveContext = createContext<DecisionLeave>((open) => {
	open();
});

export const DecisionLeaveProvider = DecisionLeaveContext.Provider;

export function useDecisionLeave(): DecisionLeave {
	return useContext(DecisionLeaveContext);
}
