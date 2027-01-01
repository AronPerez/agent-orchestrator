import { create } from "zustand";
import { apiErrorCode, apiErrorDetails, apiErrorMessage } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { setSwarmSuggestedFor, setSwarmWorkers, useSwarmStore, type SwarmWorker } from "./swarm-request";

// Asking the service for workers for a box's goal. A box is known by its draft's
// id and has at most one run going. What must outlive the window, the rows and
// what they were suggested for, is in swarm-request.

/** A run by itself starts once nothing was typed for this long. */
export const SUGGEST_AFTER_MS = 1500;

type Run = { goal: string; controller: AbortController };
export type SuggestionFailure = { goal: string; harness?: "codex" | "claude-code"; code?: string; message: string };

type SuggestionState = {
	/** The box's text, as typed. */
	texts: Record<string, string>;
	/** A turn-on whose one run by itself is still to come. */
	armed: Record<string, true>;
	running: Record<string, Run>;
	ended: Record<string, true>;
	failures: Record<string, SuggestionFailure>;
	/** How many rows the last run brought, to say so once. */
	landed: Record<string, number>;
};

export const useSuggestionStore = create<SuggestionState>(() => ({ texts: {}, armed: {}, running: {}, ended: {}, failures: {}, landed: {} }));

function set<K extends keyof SuggestionState>(field: K, draftId: string, value: SuggestionState[K][string] | undefined) {
	if (useSuggestionStore.getState()[field][draftId] === value) return;
	const next = { ...useSuggestionStore.getState()[field] };
	if (value === undefined) delete next[draftId];
	else next[draftId] = value;
	useSuggestionStore.setState({ [field]: next } as Partial<SuggestionState>);
}

/** The goal a run would read: none for an empty box or one of the chat's own commands. */
export function suggestionGoal(text: string): string {
	const goal = text.trim();
	return /^\/(clear|model|compact)(\s|$)/.test(goal) ? "" : goal;
}

/** What rows are suggested for: the project asked, on its host, and the goal. */
export const suggestedKey = (hostId: string | undefined, projectId: string, goal: string) => JSON.stringify([hostId ?? "", projectId, goal]);

/** The request is closed, which ends the run; its answer is never used. */
function abort(draftId: string) {
	const run = useSuggestionStore.getState().running[draftId];
	if (!run) return false;
	set("running", draftId, undefined);
	run.controller.abort();
	return true;
}

/** Ends a run and forgets how the last one went. A turn-on still to run stays. */
export function dropSuggestionRun(draftId: string) {
	abort(draftId);
	for (const field of ["ended", "failures", "landed"] as const) set(field, draftId, undefined);
}

/** Turning Swarm off, sending, or leaving the box. */
export function endSuggestions(draftId: string) {
	dropSuggestionRun(draftId);
	disarmSuggestions(draftId);
}

/** A turn-on of Swarm, which may run once by itself. */
export function armSuggestions(draftId: string) {
	endSuggestions(draftId);
	set("armed", draftId, true);
}

export function disarmSuggestions(draftId: string) {
	set("armed", draftId, undefined);
}

export function dismissSuggestionFailure(draftId: string) {
	set("failures", draftId, undefined);
}

export function stopSuggesting(draftId: string) {
	if (abort(draftId)) set("ended", draftId, true);
}

/** The box's text changed. A changed goal ends a run and puts its failure away. */
export function noteSwarmGoal(draftId: string, text: string) {
	const { texts, running, failures } = useSuggestionStore.getState();
	if (texts[draftId] === text) return;
	const goal = suggestionGoal(text);
	if (running[draftId] && running[draftId].goal !== goal) stopSuggesting(draftId);
	if (suggestionGoal(texts[draftId] ?? "") !== goal) set("ended", draftId, undefined);
	if (failures[draftId] && failures[draftId].goal !== goal) set("failures", draftId, undefined);
	set("texts", draftId, text);
}

/**
 * New suggestions take the places of the untouched ones. Rows added or edited by
 * hand stay, and so does the row being written in.
 */
function mergeSuggestions(rows: SwarmWorker[], suggestions: SwarmWorker[], editing: number): SwarmWorker[] {
	let used = 0;
	const kept = rows.flatMap((row, index) => {
		if (!row.suggested || index === editing) return [row];
		return used < suggestions.length ? [suggestions[used++]!] : [];
	});
	return [...kept, ...suggestions.slice(used)];
}

export async function suggestWorkers(draftId: string, { hostId, projectId, editingRow, onLanding }: {
	hostId?: string;
	projectId: string;
	/** Asked as the answer lands: the row being written in, or -1. */
	editingRow: () => number;
	/** Called just before the answer changes the rows. */
	onLanding: () => void;
}) {
	const goal = suggestionGoal(useSuggestionStore.getState().texts[draftId] ?? "");
	if (!goal) return;
	endSuggestions(draftId);
	const run: Run = { goal, controller: new AbortController() };
	set("running", draftId, run);
	const current = () => useSuggestionStore.getState().running[draftId] === run;
	// Unset for a reply that names no worker: there is nothing to say about it.
	let failure: SuggestionFailure | undefined;
	try {
		const { data, error } = await clientForSessionHost(hostId).POST("/api/v1/projects/{id}/worker-suggestions", {
			params: { path: { id: projectId } },
			body: { goal },
			signal: run.controller.signal,
		});
		if (!current()) return;
		if (data) {
			const suggestions = (data.workers ?? []).map(({ agent, task }): SwarmWorker => ({ agent, task, suggested: true }));
			if (suggestions.length > 0) {
				const rows = useSwarmStore.getState().workers[draftId] ?? [];
				onLanding();
				setSwarmWorkers(draftId, mergeSuggestions(rows, suggestions, editingRow()));
				setSwarmSuggestedFor(draftId, suggestedKey(hostId, projectId, goal));
				set("running", draftId, undefined);
				set("landed", draftId, suggestions.length);
				return;
			}
		} else {
			const harness = apiErrorDetails(error)?.harness === "codex" ? "codex" : "claude-code";
			failure = { goal, harness, code: apiErrorCode(error), message: apiErrorMessage(error) };
		}
	} catch (error) {
		if (!current()) return;
		failure = { goal, message: apiErrorMessage(error) };
	}
	set("running", draftId, undefined);
	set("ended", draftId, true);
	// A newer request took this one's place: nothing to say.
	if (failure && failure.code !== "WORKER_SUGGESTIONS_SUPERSEDED") set("failures", draftId, failure);
}
