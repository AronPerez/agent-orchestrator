/** A line of parts joined by dots that wraps after a dot, never before one. */
export const breakAfterDots = (text: string): string => text.replaceAll(" · ", "\u00a0· ");

/** The same, and no part is broken either: a count stays with its word. */
export const keepPartsWhole = (text: string): string =>
	breakAfterDots(text.split(" · ").map((part) => part.replaceAll(" ", "\u00a0")).join(" · "));
