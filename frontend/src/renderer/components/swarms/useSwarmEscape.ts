import { useEffect, useRef } from "react";
import { useUiStore } from "../../stores/ui-store";

/** Escape on a swarms screen, unless a field, menu, dialog or Settings has it. */
export function useSwarmEscape(onEscape: () => void) {
	const latest = useRef(onEscape);
	latest.current = onEscape;
	useEffect(() => {
		const listen = (event: KeyboardEvent) => {
			if (event.key !== "Escape" || event.defaultPrevented) return;
			if (useUiStore.getState().settingsModal !== null) return;
			const target = event.target instanceof Element ? event.target : null;
			if (target?.closest("input, textarea, [contenteditable], [role=dialog], [role=menu], [role=listbox]")) return;
			latest.current();
		};
		window.addEventListener("keydown", listen);
		return () => window.removeEventListener("keydown", listen);
	}, []);
}
