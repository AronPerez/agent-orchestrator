import type { RouterHistory } from "@tanstack/react-router";
import { createContext, useContext } from "react";

/**
 * How a link inside a decision's view opens what it names: a session, a file,
 * another decision. On a page it goes straight there. Over the page, the
 * overlay asks about unsent text, then the link goes, and the overlay closes
 * once it has arrived: also when the link names the page already underneath. `open`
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

/**
 * Runs `open`, then `left` once the navigation it started is in history. The page
 * underneath may refuse a navigation to ask about its own unsent work; a refused
 * one never commits, so `left` never runs. A link to where the router already is
 * pushes nothing and cannot be refused, so `left` runs at once. Returns a cancel
 * for a navigation still waiting to be let through.
 */
export function afterLinkCommits(history: RouterHistory, open: () => boolean | void, left: () => void): () => void {
	const { push, replace } = history;
	let target: string | undefined;
	const cancel = history.subscribe(() => {
		if (target === undefined || history.location.href !== target) return;
		cancel();
		left();
	});
	// The router pushes before `open` returns; that is how the link's address is known.
	history.push = (path, ...rest) => { target = path; push(path, ...rest); };
	history.replace = (path, ...rest) => { target = path; replace(path, ...rest); };
	let opened: boolean | void;
	try {
		opened = open();
	} finally {
		history.push = push;
		history.replace = replace;
	}
	if (opened === false) cancel();
	else if (target === undefined) {
		cancel();
		left();
	}
	return cancel;
}
