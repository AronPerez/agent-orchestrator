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
 * underneath may refuse a navigation to ask about its own unsent work. A refusal
 * is silent, so the wait also ends at the next navigation anyone attempts: the
 * link's was then refused or replaced, and a later arrival at the same address is
 * not it. A link to where the router already is pushes nothing and cannot be
 * refused, so `left` runs at once. Returns a cancel for a wait still open.
 */
export function afterLinkCommits(history: RouterHistory, open: () => boolean | void, left: () => void): () => void {
	const { push, replace, back, forward, go } = history;
	let target: string | undefined;
	let unsubscribe = () => {};
	const cancel = () => {
		unsubscribe();
		Object.assign(history, { push, replace, back, forward, go });
		unsubscribe = () => {};
	};
	// The router pushes before `open` returns, so the first attempt is the link's own and names its
	// address. Any attempt after it ends the wait.
	const attempt = (path: string) => {
		if (target === undefined) target = path;
		else cancel();
	};
	history.push = (path, ...rest) => { attempt(path); push(path, ...rest); };
	history.replace = (path, ...rest) => { attempt(path); replace(path, ...rest); };
	history.back = (...args) => { cancel(); back(...args); };
	history.forward = (...args) => { cancel(); forward(...args); };
	history.go = (...args) => { cancel(); go(...args); };
	unsubscribe = history.subscribe(({ action }) => {
		// The window's own Back and Forward are not the link arriving.
		if ((action.type !== "PUSH" && action.type !== "REPLACE") || history.location.href !== target) return;
		cancel();
		left();
	});
	let opened: boolean | void;
	try {
		opened = open();
	} catch (error) {
		cancel();
		throw error;
	}
	if (opened === false) cancel();
	else if (target === undefined) {
		cancel();
		left();
	}
	return cancel;
}
