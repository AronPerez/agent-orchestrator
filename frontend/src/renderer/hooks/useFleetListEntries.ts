import { useImperativeHandle, useLayoutEffect, useRef, useState, type KeyboardEvent, type MouseEvent, type Ref } from "react";
import type { FleetCanvasHandle } from "../components/FleetCanvas";

export type FleetListEvents = {
	onPick: (key: string) => void;
	onReach: (key: string) => void;
	onOpen: (key: string) => void;
	onDetach: (key: string, element: HTMLElement) => void;
};

type Entries = ReadonlyMap<string, HTMLElement>;

/** What Fleet's lists share: one tab stop, arrow keys between entries, and the handle the map has too. */
export function useFleetListEntries({ keys, viewKey, keyInNextRow, onHold, onPick, onReach, onOpen, onDetach, ref }: FleetListEvents & {
	/** Every entry, in the order it is drawn. */
	keys: readonly string[];
	/** Changes when the person changes which sessions are listed. */
	viewKey: string;
	/** For entries side by side: the one Up or Down goes to. Without it they follow one another. */
	keyInNextRow?: (entries: Entries, key: string, direction: 1 | -1) => string | undefined;
	/** An entry is about to be picked, or put back by closing the details: either may redraw the list at another width. */
	onHold?: (entry: HTMLElement) => void;
	ref?: Ref<FleetCanvasHandle>;
}) {
	const [focusedKey, setFocusedKey] = useState<string>();
	const entries = useRef(new Map<string, HTMLElement>());
	// Whether an entry has had the keyboard since the list was last redrawn. If so, only the person has scrolled it.
	const reached = useRef(false);
	useLayoutEffect(() => {
		reached.current = false;
	}, [viewKey]);
	const tabStopKey = focusedKey !== undefined && keys.includes(focusedKey) ? focusedKey : keys[0];
	const focusCard = (key?: string, closing = false) => {
		const entry = key ? entries.current.get(key) : undefined;
		entry?.focus();
		if (entry && closing) onHold?.(entry);
	};
	const focusTabStop = (kept: readonly string[] = []) => {
		const key = reached.current ? undefined : kept.find((candidate) => entries.current.has(candidate));
		if (key) {
			revealCard(key);
			focusCard(key);
		} else entries.current.get(tabStopKey ?? "")?.focus({ preventScroll: true });
	};
	const revealCard = (key: string) => {
		// As on the map, the keyboard returns to the session the details panel stepped to.
		setFocusedKey(key);
		entries.current.get(key)?.scrollIntoView?.({ block: "nearest" });
	};
	useImperativeHandle(ref, () => ({ revealCard, focusCard, focusTabStop }));
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>, key: string) => {
		const position = keys.indexOf(key);
		const next = keys[position + 1];
		const previous = keys[position - 1];
		let handled = true;
		switch (event.key) {
			case "ArrowRight": focusCard(next); break;
			case "ArrowLeft": focusCard(previous); break;
			case "ArrowDown": focusCard(keyInNextRow?.(entries.current, key, 1) ?? next); break;
			case "ArrowUp": focusCard(keyInNextRow?.(entries.current, key, -1) ?? previous); break;
			case "Home": focusCard(keys[0]); break;
			case "End": focusCard(keys.at(-1)); break;
			case "Enter": onOpen(key); break;
			default: handled = false;
		}
		if (handled) event.preventDefault();
	};
	return (key: string) => ({
		"data-fleet-session": key,
		onClick: (event: MouseEvent<HTMLElement>) => {
			onHold?.(event.currentTarget);
			onPick(key);
		},
		onFocus: () => {
			setFocusedKey(key);
			reached.current = true;
			onReach(key);
		},
		onKeyDown: (event: KeyboardEvent<HTMLElement>) => handleKeyDown(event, key),
		ref: (element: HTMLElement | null) => {
			if (!element) return;
			entries.current.set(key, element);
			return () => {
				onDetach(key, element);
				entries.current.delete(key);
			};
		},
		tabIndex: key === tabStopKey ? 0 : -1,
	});
}
