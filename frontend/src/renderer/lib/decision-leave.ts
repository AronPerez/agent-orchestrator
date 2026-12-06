import { createContext, useContext } from "react";

/**
 * How a link inside a decision's view opens what it names: a session, a file,
 * another decision. On a page it goes straight there. Over the page, the
 * overlay leaves first (asking about unsent text), then the link goes,
 * even when it names the page already underneath.
 */
export type DecisionLeave = (go: () => void) => void;

const DecisionLeaveContext = createContext<DecisionLeave>((go) => go());

export const DecisionLeaveProvider = DecisionLeaveContext.Provider;

export function useDecisionLeave(): DecisionLeave {
	return useContext(DecisionLeaveContext);
}
