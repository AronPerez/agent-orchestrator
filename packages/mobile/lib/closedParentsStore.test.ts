import { beforeEach, describe, expect, it, vi } from "vitest";

const items = vi.hoisted(() => new Map<string, string>());
const setItem = vi.hoisted(() => vi.fn(async (key: string, value: string) => { items.set(key, value); }));
vi.mock("@react-native-async-storage/async-storage", () => ({ default: {
	getItem: async (key: string) => items.get(key) ?? null,
	setItem,
	removeItem: async (key: string) => { items.delete(key); },
} }));

import { BOARD_MAX_BYTES } from "./boardSnapshot";
import {
	CLOSED_PARENTS_LIMIT, closedParentsKey, forgetClosedParent, forgetClosedParents, readClosedParents, rememberClosedParents,
} from "./closedParentsStore";
import type { HostedSession } from "./hostedRows";

const row = (id: string, over: object = {}) => ({ id, displayName: id, hostId: "a", hostName: "Studio", ...over }) as HostedSession;
const ids = async (hostId = "a") => (await readClosedParents(hostId)).map(({ id }) => id);

beforeEach(() => { items.clear(); setItem.mockClear(); });

describe("closed parents on the phone", () => {
	it("keeps the newest reading of each, per machine, without the goal and the machine's name", async () => {
		await rememberClosedParents("a", [row("one", { goal: "Private goal text" }), row("two")]);
		await rememberClosedParents("a", [row("one", { displayName: "Renamed" })]);
		await rememberClosedParents("b", [row("other")]);
		expect(await readClosedParents("a")).toEqual([{ id: "two", displayName: "two" }, { id: "one", displayName: "Renamed" }]);
		expect(await ids("b")).toEqual(["other"]);
		expect([...items.values()].join()).not.toMatch(/Private goal text|Studio/);
	});

	it("loses none of several changes asked for at once", async () => {
		await Promise.all([rememberClosedParents("a", [row("one")]), rememberClosedParents("a", [row("two")]), forgetClosedParent("a", "one"), rememberClosedParents("a", [row("three")])]);
		expect(await ids()).toEqual(["two", "three"]);
	});

	it("writes only what changed", async () => {
		await rememberClosedParents("a", [row("one")]);
		await rememberClosedParents("a", [row("one")]);
		await forgetClosedParent("a", "never stored");
		expect(setItem).toHaveBeenCalledOnce();
	});

	it("keeps the ones used last, and leaves what is stored when it would be too large", async () => {
		await rememberClosedParents("a", Array.from({ length: CLOSED_PARENTS_LIMIT + 2 }, (_, index) => row(`s${index}`)));
		const kept = await ids();
		expect([kept.length, kept[0], kept.at(-1)]).toEqual([CLOSED_PARENTS_LIMIT, "s2", `s${CLOSED_PARENTS_LIMIT + 1}`]);
		await rememberClosedParents("a", [row("huge", { summary: "x".repeat(BOARD_MAX_BYTES) })]);
		expect(await ids()).toEqual(kept);
	});

	it.each([["nothing", undefined], ["broken text", "{"], ["another shape", "{\"v\":2}"], ["rows without an id", "[{}]"]])("reads %s as none, and can store again", async (_what, text) => {
		if (text) items.set(closedParentsKey("a"), text);
		expect(await ids()).toEqual([]);
		await rememberClosedParents("a", [row("one")]);
		expect(await ids()).toEqual(["one"]);
	});

	it("goes with its machine, also when a change was still waiting", async () => {
		await rememberClosedParents("b", [row("other")]);
		void rememberClosedParents("a", [row("one")]);
		await forgetClosedParents("a");
		expect([...items.keys()]).toEqual([closedParentsKey("b")]);
	});
});
