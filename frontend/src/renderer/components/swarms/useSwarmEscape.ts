import { useEffect, useRef } from "react";

/** Escape on a swarms screen, unless a field, menu or dialog has it. */
export function useSwarmEscape(onEscape: () => void) {
	const latest = useRef(onEscape);
	latest.current = onEscape;
	useEffect(() => {
		const listen = (event: KeyboardEvent) => {
			if (event.key !== "Escape" || event.defaultPrevented) return;
			const target = event.target instanceof Element ? event.target : null;
			if (target?.closest("input, textarea, [contenteditable], [role=dialog], [role=menu], [role=listbox]")) return;
			latest.current();
		};
		window.addEventListener("keydown", listen);
		return () => window.removeEventListener("keydown", listen);
	}, []);
}
