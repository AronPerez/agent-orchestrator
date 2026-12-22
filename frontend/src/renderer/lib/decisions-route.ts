import { DECISION_LANES, type DecisionLane } from "./decision-board";

export type DecisionsSearch = { view?: "needs" | "auto" | "list"; state?: DecisionLane; call?: string; q?: string; project?: string; stream?: string; tab?: string };

export const DECISIONS_CALL_MAX = 200;
export const DECISIONS_QUERY_MAX = 500;
/** A project id, or a machine id and a session id; far below this in practice. */
export const DECISIONS_SCOPE_MAX = 400;

// A call id is one opaque path-safe segment, e.g. dec_6f1c…; nothing that could
// change the detail request's path or carry its own query.
const CALL_ID = /^[A-Za-z0-9_-]+$/;

/** True for a value that can name a decision call in a route or link. */
export function isDecisionCallId(value: string): boolean {
	return value.length > 0 && value.length <= DECISIONS_CALL_MAX && CALL_ID.test(value);
}

function boundedText(value: unknown, max: number): string | undefined {
	if (typeof value === "number" && Number.isFinite(value)) value = String(value);
	if (typeof value !== "string") return undefined;
	const text = value.trim();
	return text && text.length <= max ? text : undefined;
}

/**
 * The router hands search params over already decoded (numbers and booleans
 * parsed). Keep only bounded strings; anything else is dropped rather than
 * reported, since a stale or hand-edited link must still open the list.
 */
export function validateDecisionsSearch(search: Record<string, unknown>): DecisionsSearch {
	const result: DecisionsSearch = {};
	if (search.view === "needs" || search.view === "auto") result.view = search.view;
	if (search.view === "list") {
		result.view = "list";
		const state = DECISION_LANES.find((lane) => lane === search.state);
		if (state) result.state = state;
	}
	const call = typeof search.call === "string" ? boundedText(search.call, DECISIONS_CALL_MAX) : undefined;
	if (call && isDecisionCallId(call)) result.call = call;
	const tab = typeof search.tab === "string" ? boundedText(search.tab, DECISIONS_CALL_MAX) : undefined;
	if (tab && isDecisionCallId(tab)) result.tab = tab;
	const q = boundedText(search.q, DECISIONS_QUERY_MAX);
	if (q) result.q = q;
	// The scope is only ever compared with keys in the collection, never sent to the
	// daemon, so any bounded text is safe. A stream means nothing without its project.
	const project = boundedText(search.project, DECISIONS_SCOPE_MAX);
	if (project) {
		result.project = project;
		const stream = boundedText(search.stream, DECISIONS_SCOPE_MAX);
		if (stream) result.stream = stream;
	}
	return result;
}

/** The sidebar badge text: hidden at zero, capped at 99+. */
export function formatDecisionCount(count: number): string | undefined {
	if (!Number.isFinite(count) || count <= 0) return undefined;
	return count > 99 ? "99+" : String(Math.floor(count));
}
