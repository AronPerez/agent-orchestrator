// @vitest-environment node
import { describe, expect, it } from "vitest";
import { affectedDecisionSessions } from "./decision-affected-sessions";
import type { DecisionMachine } from "./decision-session-target";

const wait = (sessionId: string) => ({ sessionId, reportId: "r", note: "Waiting", since: "2026-01-01" });
const machine = (...sessions: Array<{ id: string; waitingOn?: ReturnType<typeof wait>; isTerminated?: boolean }>): DecisionMachine => ({
	kind: "ready", host: "local", workspaces: [{ id: "project", sessions }],
});
const ids = (source: DecisionMachine) => affectedDecisionSessions(source, "a")?.map((session) => session.id);

describe("affectedDecisionSessions", () => {
	it("shows nothing when sessions cannot be read or the owner is absent", () => {
		expect(affectedDecisionSessions({ kind: "error" }, "a")).toBeUndefined();
		expect(ids(machine({ id: "b" }))).toBeUndefined();
	});
	it("includes the owner, direct and transitive waiters once", () => {
		expect(ids(machine({ id: "a" }))).toEqual(["a"]);
		expect(ids(machine({ id: "a" }, { id: "b", waitingOn: wait("a") }))).toEqual(["a", "b"]);
		expect(ids(machine({ id: "a" }, { id: "c", waitingOn: wait("b") }, { id: "b", waitingOn: wait("a") }))).toEqual(["a", "b", "c"]);
		expect(ids(machine({ id: "a" }, { id: "b", waitingOn: wait("a") }, { id: "c", waitingOn: wait("a") }))).toEqual(["a", "b", "c"]);
	});
	it("uses the first matching session when an id occurs in more than one workspace", () => {
		const duplicate = { id: "b", waitingOn: wait("a") };
		const source: DecisionMachine = { kind: "ready", host: "local", workspaces: [
			{ id: "first", sessions: [{ id: "a" }, { id: "b" }] },
			{ id: "second", sessions: [duplicate] },
		] };
		expect(ids(source)).toEqual(["a"]);
	});
	it("terminates for short and long loops", () => {
		expect(ids(machine({ id: "a", waitingOn: wait("b") }, { id: "b", waitingOn: wait("a") }))).toEqual(["a", "b"]);
		expect(ids(machine({ id: "a", waitingOn: wait("c") }, { id: "b", waitingOn: wait("a") }, { id: "c", waitingOn: wait("b") }))).toEqual(["a", "b", "c"]);
	});
	it("traverses from an ended owner without counting it", () => {
		expect(ids(machine({ id: "a", isTerminated: true }, { id: "b", waitingOn: wait("a") }))).toEqual(["b"]);
		expect(ids(machine({ id: "a", isTerminated: true }, { id: "b", waitingOn: wait("a") }, { id: "c", waitingOn: wait("b") }))).toEqual(["b", "c"]);
	});
	it("excludes ended waiters and their dependent branches", () => {
		expect(ids(machine({ id: "a" }, { id: "b", waitingOn: wait("a"), isTerminated: true }, { id: "c", waitingOn: wait("b") }))).toEqual(["a"]);
	});
});
