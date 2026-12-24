import type { DecisionCall } from "./decision-inbox";

type NoteKind = "answer" | "dismiss" | "overrule";
type Draft = { facts: string; notes: Partial<Record<NoteKind, string>> };
type Surface = "page" | "bell";

function key(call: DecisionCall, surface: Surface) {
	return `decision-notes:${JSON.stringify([surface, call.hostId, call.id])}`;
}

function facts(call: DecisionCall) {
	return JSON.stringify([call.state, call.standingEntryId, call.title, call.context, call.options, call.links, call.reference, call.recommendWhy, call.result, call.choice, call.option, call.note, call.decided, call.retired, ...(call.chosenOptions ? [call.chosenOptions] : [])]);
}

export function readDecisionNotes(call: DecisionCall, surface: Surface): Draft["notes"] {
	try {
		const stored = sessionStorage.getItem(key(call, surface));
		if (!stored) return {};
		const draft = JSON.parse(stored) as Draft;
		if (draft.facts === facts(call) && draft.notes && typeof draft.notes === "object" && !Array.isArray(draft.notes) &&
			Object.entries(draft.notes).every(([kind, note]) => ["answer", "dismiss", "overrule"].includes(kind) && typeof note === "string" && note.length <= 1000)) return draft.notes;
		sessionStorage.removeItem(key(call, surface));
	} catch { /* Storage is optional. */ }
	return {};
}

export function writeDecisionNote(call: DecisionCall, surface: Surface, kind: NoteKind, note: string) {
	try {
		const notes = readDecisionNotes(call, surface);
		if (note) notes[kind] = note;
		else delete notes[kind];
		if (Object.keys(notes).length) sessionStorage.setItem(key(call, surface), JSON.stringify({ facts: facts(call), notes }));
		else sessionStorage.removeItem(key(call, surface));
	} catch { /* Storage is optional. */ }
}

export function clearDecisionNotes(call: DecisionCall, surface: Surface) {
	try { sessionStorage.removeItem(key(call, surface)); } catch { /* Storage is optional. */ }
}
