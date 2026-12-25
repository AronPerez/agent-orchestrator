import { renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { openPRTab, resetPRTabs, usePRTabs } from "../../lib/pr-tabs";
import { peekSessionSearchReveal, resetSessionSearchReveals } from "../../lib/session-search-reveal";
import { useUiStore } from "../../stores/ui-store";
import { useOpenSwarmPanelOnFirstWorker, viewSwarmResult } from "./openSwarm";
import type { Swarm, SwarmWorker } from "./swarm-record";
import { useSwarmStore } from "./swarm-request";

const read = vi.hoisted(() => vi.fn());
vi.mock("../../lib/host-clients", async (original) => ({ ...(await original<object>()), clientForSessionHost: () => ({ GET: read }) }));

const worker: SwarmWorker = { sessionId: "w1", name: "Keyboard review", agent: "claude-code", state: "working" };
const swarm = (workers: SwarmWorker[] = []) => ({ clientMessageId: "ao-task-1", workers }) as Swarm;

const view = () => useUiStore.getState().inspectorSessions.chat;
const awaited = () => useSwarmStore.getState().awaited.chat;
const chat = (record: Swarm | undefined = swarm(), showing = false) =>
	renderHook(({ record, showing }) => useOpenSwarmPanelOnFirstWorker(record, "chat", showing), { initialProps: { record, showing } });

beforeEach(() => {
	resetPRTabs();
	useUiStore.setState({ inspectorSessions: {} });
	// As at the press of Start swarm in this window.
	useSwarmStore.setState({ awaited: { chat: "ao-task-1" } });
});

describe("the panel opening by itself", () => {
	it("opens when the first worker shows, not on the record alone, and only once", () => {
		const { rerender } = chat(undefined);
		rerender({ record: swarm(), showing: false });
		expect(view()?.view).not.toBe("swarm");

		rerender({ record: swarm([worker]), showing: false });
		expect(view()).toMatchObject({ view: "swarm", isOpen: true });

		useUiStore.getState().setInspectorOpen("chat", false);
		rerender({ record: swarm([worker, { ...worker, sessionId: "w2" }]), showing: false });
		expect(view()?.isOpen).toBe(false);
	});

	it("never opens a swarm this window did not start, as after a restart", () => {
		useSwarmStore.setState({ awaited: {} });
		chat(swarm([worker]));

		expect(view()).toBeUndefined();
	});

	it("gives it up once the person leaves the chat", () => {
		chat().unmount();
		expect(awaited()).toBeUndefined();

		chat(swarm([worker]));
		expect(view()).toBeUndefined();
	});

	it("gives it up once the person has the panel open, so closing it holds", () => {
		const { rerender } = chat(swarm(), true);
		expect(awaited()).toBeUndefined();

		rerender({ record: swarm([worker]), showing: false });
		expect(view()).toBeUndefined();
	});

	it("brings forward a panel docked beside the chat instead of opening the sidebar", () => {
		openPRTab("chat", "panel:swarm");
		const tabs = renderHook(() => usePRTabs("chat"));

		chat(swarm([worker]));

		expect(tabs.result.current.active).toBe("panel:swarm");
		expect(view()).toBeUndefined();
	});
});

describe("View result in the chat that got the goal", () => {
	const done = {
		id: "sw1", recipientSessionId: "chat", sentToSessionId: "chat", turnId: "turn-goal", state: "done",
		requestedAt: "2026-01-02T00:00:00Z", endedAt: "2026-01-02T02:00:00Z", result: "Both titles wrap now.",
	} as Swarm;
	const message = (id: string, turnId: string, createdAt: string, text = "Looking.") => ({ id, turnId, createdAt, text, role: "assistant" });
	const page = (messages: object[], oldestSequence: number, hasMoreBefore = true) => ({ data: { messages, oldestSequence, hasMoreBefore } });

	beforeEach(() => {
		read.mockReset();
		resetSessionSearchReveals();
	});

	it("reads further back until it finds the answer", async () => {
		read.mockResolvedValueOnce(page([message("later", "turn-9", "2026-01-03T00:00:00Z")], 50));
		read.mockResolvedValueOnce(page([message("answer", "turn-goal", "2026-01-02T01:00:00Z", done.result)], 10));

		await viewSwarmResult(done, "chat");

		expect(read.mock.calls.map(([, options]) => options.params.query)).toEqual([{ limit: 200 }, { limit: 200, beforeSequence: 50 }]);
		expect(peekSessionSearchReveal("chat")).toMatchObject({ messageId: "answer" });
	});

	it("goes to the goal's last reply, given in a later turn", async () => {
		read.mockResolvedValue(page([
			message("first", "turn-goal", "2026-01-02T00:00:10Z"),
			message("answer", "turn-wake", "2026-01-02T01:00:00Z", done.result),
		], 1, false));

		await viewSwarmResult(done, "chat");

		expect(peekSessionSearchReveal("chat")).toMatchObject({ messageId: "answer" });
	});

	it("passes over the person's own questions, answered in between and after", async () => {
		read.mockResolvedValue(page([
			message("first", "turn-goal", "2026-01-02T00:00:10Z"),
			message("asked-between", "turn-ask", "2026-01-02T00:30:00Z", "It is in the header."),
			message("answer", "turn-wake", "2026-01-02T01:00:00Z", done.result),
			message("asked-after", "turn-ask-2", "2026-01-02T01:30:00Z", "Yes, both pages."),
		], 1, false));

		await viewSwarmResult(done, "chat");

		expect(peekSessionSearchReveal("chat")).toMatchObject({ messageId: "answer" });
	});

	it("opens the panel once the chat is older than the goal and has no answer", async () => {
		read.mockResolvedValue(page([message("earlier", "turn-0", "2026-01-01T00:00:00Z")], 50));

		await viewSwarmResult(done, "chat");

		expect(read).toHaveBeenCalledTimes(1);
		expect(peekSessionSearchReveal("chat")).toBeUndefined();
		expect(view()).toMatchObject({ view: "swarm", isOpen: true });
	});

	it("opens the panel when the chat cannot be read", async () => {
		read.mockRejectedValue(new TypeError("Failed to fetch"));

		await viewSwarmResult(done, "chat");

		expect(view()).toMatchObject({ view: "swarm", isOpen: true });
	});
});
