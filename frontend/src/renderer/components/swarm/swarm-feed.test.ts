import { describe, expect, it } from "vitest";
import { isConversationOf, swarmConversations, type SwarmUpdate } from "./swarm-feed";
import { feedEntry, feedSwarm } from "./swarm-feed-service.fixtures";

const party = (sessionId: string) => ({ sessionId, name: sessionId });

describe("swarmConversations", () => {
	it("puts every update of a large feed in exactly one conversation, in order", () => {
		const workers = Array.from({ length: 13 }, (_, index) => ({ sessionId: `n${index}`, name: `Worker ${index}`, agent: "codex", state: "working" as const }));
		const parties = [...workers.map((worker) => worker.sessionId), "orch", "orch-before", "asker", "deleted"];
		const kinds = ["assignment", "message", "report", "question", "newer-kind"] as const;
		const updates = Array.from({ length: 600 }, (_, index) => {
			const to = index % 7 === 0 ? undefined : party(parties[(index * 5 + 1) % parties.length]!);
			return feedEntry(index, { kind: kinds[index % kinds.length] as never, from: party(parties[index % parties.length]!), to }) as SwarmUpdate;
		});
		const conversations = swarmConversations(feedSwarm({ workers, askedBySessionId: "asker" }), updates);

		const held = conversations.flatMap((conversation) => conversation.updates);
		expect(held).toHaveLength(updates.length);
		expect(new Set(held)).toEqual(new Set(updates));
		for (const { updates: said } of conversations) expect(said).toEqual(updates.filter((update) => said.includes(update)));
		expect(new Set(conversations.map(({ key }) => key)).size).toBe(conversations.length);
		const newest = conversations.map(({ updates: said }) => updates.indexOf(said.at(-1)!));
		expect(newest).toEqual(newest.toSorted((a, b) => b - a));
	});

	it("takes the sessions that held the goal as one orchestrator", () => {
		const updates = [feedEntry(1, { from: party("orch-before") }), feedEntry(2), feedEntry(3, { from: party("w1"), to: party("orch-before") })];
		const conversations = swarmConversations(feedSwarm(), updates);
		expect(conversations).toHaveLength(1);
		expect(isConversationOf(conversations[0]!, "w1")).toBe(true);
		expect(isConversationOf(conversations[0]!, "w2")).toBe(false);
	});

	it("waits for the person only while one of its questions does", () => {
		const question = (minute: number, state: string) => feedEntry(minute, { kind: "question", from: party("w1"), to: undefined, state });
		const waiting = (...updates: SwarmUpdate[]) => swarmConversations(feedSwarm(), updates).map((conversation) => conversation.waiting);
		expect(waiting(question(1, "pending"), question(2, "resolved"))).toEqual([true]);
		expect(waiting(question(1, "withdrawn"), question(2, "resolved"))).toEqual([false]);
	});
});
