import type { MouseEvent } from "react";

/**
 * A click handler that ignores the second and later clicks of a multi-click.
 * What a click opens can put another button under the pointer, and the rest of
 * a double click is not meant for that one. A click made with the keyboard
 * carries no count and always acts. Without `act` it guards a submit button.
 */
export function onFirstClick(act?: () => void) {
	return (event: MouseEvent) => {
		if (event.detail > 1) event.preventDefault();
		else act?.();
	};
}
