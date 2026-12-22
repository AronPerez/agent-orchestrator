import type { MouseEvent } from "react";

export function onFirstClick(act?: () => void) {
	return (event: MouseEvent) => {
		if (event.detail > 1) event.preventDefault();
		else act?.();
	};
}
