// @vitest-environment node
import { fleetProjectKey, fleetSessionKey } from "@aoagents/product-ui";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
	FLEET_CARD_HEIGHT,
	FLEET_CARD_WIDTH,
	FLEET_READABLE_ZOOM,
	FLEET_STACK_HEIGHT,
	fleetCanvasFootprints,
	fleetStackKey,
	layoutFleetCanvas,
	moveFleetCanvasBox,
	type FleetCanvasBox,
	type FleetCanvasItem,
	type FleetCanvasLayout,
	type FleetCanvasOptions,
	type FleetHeldStacks,
} from "./fleet-canvas-layout";
import { moveCard, readPositions, writePositions, type Point, type Positions } from "./fleet-positions";

const item = (key: string, parentKey?: string, extra: Partial<FleetCanvasItem> = {}): FleetCanvasItem => ({
	key,
	parentKey,
	...extra,
});
const children = (parentKey: string, prefix: string, count: number, extra: Partial<FleetCanvasItem> = {}) =>
	Array.from({ length: count }, (_, index) => item(`${prefix}${index + 1}`, parentKey, extra));
const boxOf = (layout: FleetCanvasLayout, key: string): FleetCanvasBox => {
	const box = layout.boxes.find((candidate) => candidate.key === key);
	if (!box) throw new Error(`no box for ${key}`);
	return box;
};
const centre = (box: FleetCanvasBox) => box.x + box.width / 2;
const keys = (layout: FleetCanvasLayout) => layout.boxes.map((box) => box.key);
type Rectangle = Pick<FleetCanvasBox, "x" | "y" | "width" | "height">;
const overlaps = (a: Rectangle, b: Rectangle) =>
	a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
const cornersOf = (path: string): { x: number; y: number }[] => {
	const points: { x: number; y: number }[] = [];
	for (const [, command, values] of path.matchAll(/([MVHQ])([^MVHQ]*)/g)) {
		const numbers = values!.trim().split(/\s+/).map(Number);
		const last = points.at(-1) ?? { x: 0, y: 0 };
		if (command === "M") points.push({ x: numbers[0]!, y: numbers[1]! });
		if (command === "V") points.push({ x: last.x, y: numbers[0]! });
		if (command === "H") points.push({ x: numbers[0]!, y: last.y });
		if (command === "Q") points.push({ x: numbers[0]!, y: numbers[1]! }, { x: numbers[2]!, y: numbers[3]! });
	}
	return points;
};
const crosses = (path: string, rectangle: Rectangle) => {
	const points = cornersOf(path);
	return points.slice(1).some((point, index) => {
		const from = points[index]!;
		const x = Math.min(from.x, point.x);
		const y = Math.min(from.y, point.y);
		return overlaps({ x, y, width: Math.abs(point.x - from.x) || 0.1, height: Math.abs(point.y - from.y) || 0.1 }, rectangle);
	});
};

describe("layoutFleetCanvas", () => {
	it("puts children in one row under their parent, each centred on the other", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "c", 3)]);
		const root = boxOf(layout, "root");
		const [first, second, third] = ["c1", "c2", "c3"].map((key) => boxOf(layout, key));

		expect(keys(layout)).toEqual(["root", "c1", "c2", "c3"]);
		expect(layout.boxes.map((box) => box.level)).toEqual([1, 2, 2, 2]);
		expect(root).toMatchObject({ kind: "card", width: FLEET_CARD_WIDTH, height: FLEET_CARD_HEIGHT, y: 0 });
		expect([first!.y, second!.y, third!.y]).toEqual([96, 96, 96]);
		expect([first!.x, second!.x, third!.x]).toEqual([0, 268, 536]);
		expect(centre(root)).toBe(centre(second!));
		expect(layout).toMatchObject({ width: 784, height: 148 });
	});

	it("wraps a row wider than five cards and feeds the rows from a rail on their left", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "c", 7)]);
		const row = (key: string) => boxOf(layout, key).y;

		expect(["c1", "c2", "c3", "c4", "c5"].map(row)).toEqual([96, 96, 96, 96, 96]);
		expect(["c6", "c7"].map(row)).toEqual([192, 192]);
		expect(boxOf(layout, "c1").x).toBe(28);
		expect(boxOf(layout, "c6").x).toBe(28);
		expect(layout.width).toBe(1348);
		expect(centre(boxOf(layout, "root"))).toBe(674);
		expect(layout.connectors).toHaveLength(7);
	});

	it("piles five sessions in one state that have nothing under them into a stack", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "t", 5, { pileState: "done" })]);
		const stack = boxOf(layout, fleetStackKey("root", "done"));

		expect(keys(layout)).toEqual(["root", fleetStackKey("root", "done")]);
		expect(stack).toMatchObject({ kind: "stack", parentKey: "root", level: 2, width: FLEET_CARD_WIDTH, height: FLEET_STACK_HEIGHT });
		expect(stack.pile).toEqual({ state: "done", memberKeys: ["t1", "t2", "t3", "t4", "t5"], open: false });
		expect(layout.trays).toEqual([]);
		expect(layout.connectors.map((connector) => connector.toKey)).toEqual([fleetStackKey("root", "done")]);
	});

	it("leaves four alone", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "t", 4, { pileState: "done" })]);

		expect(keys(layout)).toEqual(["root", "t1", "t2", "t3", "t4"]);
	});

	it("never piles a session that has sessions under it", () => {
		const layout = layoutFleetCanvas([
			item("root"),
			...children("root", "t", 6, { pileState: "done" }),
			item("under", "t3"),
		]);
		const stack = boxOf(layout, fleetStackKey("root", "done"));

		expect(stack.pile?.memberKeys).toEqual(["t1", "t2", "t4", "t5", "t6"]);
		expect(boxOf(layout, "t3").kind).toBe("card");
		expect(boxOf(layout, "under").parentKey).toBe("t3");
	});

	it("never piles a session that was given no pile state", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "n", 6)]);

		expect(layout.boxes.every((box) => box.kind === "card")).toBe(true);
		expect(layout.boxes).toHaveLength(7);
	});

	it("piles each state on its own", () => {
		const layout = layoutFleetCanvas([
			item("root"),
			...children("root", "d", 5, { pileState: "done" }),
			...children("root", "w", 5, { pileState: "working" }),
		]);

		expect(keys(layout)).toEqual(["root", fleetStackKey("root", "done"), fleetStackKey("root", "working")]);
	});

	it("piles nothing when piling is off", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "t", 5, { pileState: "done" })], { pile: false });

		expect(keys(layout)).toEqual(["root", "t1", "t2", "t3", "t4", "t5"]);
	});

	it("puts a stack where its first session stood", () => {
		const layout = layoutFleetCanvas([
			item("root"),
			item("before", "root"),
			...children("root", "t", 5, { pileState: "done" }),
			item("after", "root"),
		]);
		const stackKey = fleetStackKey("root", "done");

		expect(keys(layout)).toEqual(["root", "before", stackKey, "after"]);
		expect(boxOf(layout, "before").x).toBeLessThan(boxOf(layout, stackKey).x);
		expect(boxOf(layout, stackKey).x).toBeLessThan(boxOf(layout, "after").x);
	});

	describe("a stack that sessions leave and join", () => {
		const stackKey = fleetStackKey("root", "working");
		const working = { pileState: "working" };
		/** Draws one state of the team after another, each knowing what the one before it held. */
		const watch = () => {
			let heldStacks: FleetHeldStacks | undefined;
			return (team: FleetCanvasItem[], options: FleetCanvasOptions = {}) => {
				const layout = layoutFleetCanvas([item("root"), ...team], { heldStacks, ...options });
				heldStacks = layout.heldStacks;
				expect(layoutFleetCanvas([item("root"), ...team], { heldStacks, ...options }).heldStacks, "settles at once").toBe(heldStacks);
				return keys(layout).slice(1);
			};
		};
		const team = (asking: string[] = [], more: FleetCanvasItem[] = []) => [
			item("w1", "root", asking.includes("w1") ? {} : working),
			item("apart", "root"),
			...["w2", "w3", "w4", "w5"].map((key) => item(key, "root", asking.includes(key) ? {} : working)),
			...more,
		];

		it("puts one that needs the person at the end, changes nothing else, and takes it back", () => {
			const draw = watch();
			expect(draw(team())).toEqual([stackKey, "apart"]);
			// The first of exactly five: the stack neither moves to its second session nor breaks up.
			expect(draw(team(["w1"]))).toEqual([stackKey, "apart", "w1"]);
			expect(draw(team())).toEqual([stackKey, "apart"]);
		});

		it("keeps those that left in the order they left, before what starts later", () => {
			const draw = watch();
			draw(team());
			expect(draw(team(["w4"]))).toEqual([stackKey, "apart", "w4"]);
			expect(draw(team(["w4", "w2"]))).toEqual([stackKey, "apart", "w4", "w2"]);
			const later = [item("later", "root")];
			expect(draw(team(["w4", "w2"], later))).toEqual([stackKey, "apart", "w4", "w2", "later"]);
			expect(draw(team(["w2"], later))).toEqual([stackKey, "apart", "w2", "later"]);
			expect(draw(team(["w4", "w2"], later))).toEqual([stackKey, "apart", "w2", "later", "w4"]);
		});

		it.each([
			["nothing when its team has two rows already", 2, 0],
			["nothing either when its team gets its second row", 1, 0],
		])("moves %s, when managers stand side by side", (_, beside, furthest) => {
			const fleet = (asking: boolean) => [
				item("lead"),
				item("garden", "lead", { team: true }),
				...children("garden", "review", beside, { pileState: "pending" }),
				...children("garden", "w", 5, working).map((session) => asking && session.key === "w1" ? { ...session, pileState: undefined } : session),
				item("kitchen", "lead", { team: true }),
				...children("kitchen", "k", 2, working),
			];
			const before = layoutFleetCanvas(fleet(false), { room: 1200 });
			const after = layoutFleetCanvas(fleet(true), { room: 1200, heldStacks: before.heldStacks });

			expect(after.boxes).toHaveLength(before.boxes.length + 1);
			const moved = before.boxes.map((box) => Math.hypot(boxOf(after, box.key).x - box.x, boxOf(after, box.key).y - box.y));
			expect(Math.max(...moved)).toBe(furthest);
		});

		it("breaks up in place when sessions end and fewer than five are left", () => {
			const draw = watch();
			draw(team());
			expect(draw(team().slice(1))).toEqual(["w2", "w3", "w4", "w5", "apart"]);
		});

		it("does not take in a loose session that is answered, though it takes in one that starts", () => {
			const draw = watch();
			const five = children("root", "w", 5, working);
			expect(draw([item("asked", "root"), ...five, item("apart", "root")])).toEqual(["asked", stackKey, "apart"]);
			const answered = item("asked", "root", working);
			expect(draw([answered, ...five, item("apart", "root")])).toEqual(["asked", stackKey, "apart"]);
			expect(draw([answered, ...five, item("apart", "root"), item("later", "root", working)])).toEqual(["asked", stackKey, "apart"]);
		});

		it("is not formed by a status change, only by a session that starts", () => {
			const draw = watch();
			const four = children("root", "w", 4, working);
			expect(draw([...four, item("asked", "root")])).toEqual(["w1", "w2", "w3", "w4", "asked"]);
			const answered = item("asked", "root", working);
			expect(draw([...four, answered])).toEqual(["w1", "w2", "w3", "w4", "asked"]);
			expect(draw([...four, answered, item("later", "root")])).toEqual(["w1", "w2", "w3", "w4", "asked", "later"]);
			expect(draw([...four, answered, item("later", "root", working)])).toEqual(["w1", "w2", "w3", "w4", "asked", "later"]);
			expect(draw([...four, answered, item("later", "root", working), item("fifth", "root", working)])).toEqual([stackKey, "asked", "later"]);
		});

		it("takes back every session that left, and none of them form another stack meanwhile", () => {
			const draw = watch();
			const all = (pileState: string) => [...children("root", "w", 5, { pileState }), item("apart", "root")];
			expect(draw(all("working"))).toEqual([stackKey, "apart"]);
			expect(draw(all("idle"))).toEqual(["apart", "w1", "w2", "w3", "w4", "w5"]);
			expect(draw(all("working"))).toEqual([stackKey, "apart"]);
		});

		describe("with a stack for each of two states", () => {
			const idleKey = fleetStackKey("root", "idle");
			const idle = { pileState: "idle" };
			const states: Record<string, Partial<FleetCanvasItem>> = { working, idle, done: { pileState: "done" }, asking: {} };
			/** Five working, `apart` on its own, and five idle, apart from the sessions given another state. */
			const crew = (changed: Record<string, string> = {}) => [
				...children("root", "w", 5, working),
				item("apart", "root"),
				...children("root", "i", 5, idle),
			].map((each) => ({ ...each, ...(changed[each.key] ? { pileState: undefined, ...states[changed[each.key]!] } : {}) }));
			const stacks = [stackKey, "apart", idleKey];
			const watchBoxes = () => {
				let heldStacks: FleetHeldStacks | undefined;
				return (changed?: Record<string, string>, open: string[] = []) => {
					const layout = layoutFleetCanvas([item("root"), ...crew(changed)], { heldStacks, openStacks: new Set(open) });
					heldStacks = layout.heldStacks;
					expect(layoutFleetCanvas([item("root"), ...crew(changed)], { heldStacks, openStacks: new Set(open) }).heldStacks, "settles at once").toBe(heldStacks);
					const members = (key: string) => layout.boxes.find((box) => box.key === key)?.pile?.memberKeys;
					return {
						keys: keys(layout).slice(1),
						places: layout.boxes.map(({ key, x, y }) => ({ key, x, y })),
						counts: [members(stackKey)?.length, members(idleKey)?.length],
						members,
					};
				};
			};

			it("changes only the counts when a session goes from one closed stack to the other, and back", () => {
				const draw = watchBoxes();
				const opened = draw();
				expect(opened).toMatchObject({ keys: stacks, counts: [5, 5] });
				const changed = draw({ w1: "idle" });
				expect(changed.counts).toEqual([4, 6]);
				expect(changed.places).toEqual(opened.places);
				const back = draw();
				expect(back.counts).toEqual([5, 5]);
				expect(back.places).toEqual(opened.places);
				expect(draw({ i1: "working" }).counts).toEqual([6, 4]);
			});

			it("belongs to the new stack from then on", () => {
				const draw = watchBoxes();
				draw();
				draw({ w1: "idle" });
				expect(draw({ w1: "asking" })).toMatchObject({ keys: [...stacks, "w1"], counts: [4, 5] });
				// Its card is in view now, so it goes back to the stack it left, not to the first one.
				expect(draw({ w1: "working" })).toMatchObject({ keys: [...stacks, "w1"], counts: [4, 5] });
				expect(draw({ w1: "idle" })).toMatchObject({ keys: stacks, counts: [4, 6] });
			});

			it("keeps a session in view when it leaves an open stack, whatever the other stack, and takes it back", () => {
				const draw = watchBoxes();
				const trays = (first: number) => [stackKey, ...["w1", "w2", "w3", "w4", "w5"].slice(first), "apart", idleKey];
				expect(draw({}, [stackKey]).keys.toSorted()).toEqual(trays(0).toSorted());
				const left = draw({ w1: "idle" }, [stackKey]);
				expect(left.counts).toEqual([4, 5]);
				expect(left.keys.toSorted()).toEqual([...trays(1), "w1"].toSorted());
				expect(draw({ w1: "idle" })).toMatchObject({ keys: [...stacks, "w1"], counts: [4, 5] });
				expect(draw()).toMatchObject({ keys: stacks, counts: [5, 5] });
			});

			it("puts one that joins an open stack last in its tray", () => {
				const draw = watchBoxes();
				draw({}, [idleKey]);
				expect(draw({ w1: "idle" }, [idleKey]).members(idleKey)).toEqual(["i1", "i2", "i3", "i4", "i5", "w1"]);
				expect(draw({ w1: "idle", w3: "idle" }, [idleKey]).members(idleKey)).toEqual(["i1", "i2", "i3", "i4", "i5", "w1", "w3"]);
				expect(draw({ w1: "idle", w2: "idle", w3: "idle" }, [idleKey]).members(idleKey)).toEqual(["i1", "i2", "i3", "i4", "i5", "w1", "w3", "w2"]);
			});

			it("stands below five until the last one has left, one by one", () => {
				const draw = watchBoxes();
				draw();
				const changed: Record<string, string> = {};
				for (const [index, key] of ["w1", "w2", "w3", "w4"].entries()) {
					changed[key] = "idle";
					expect(draw(changed)).toMatchObject({ keys: stacks, counts: [4 - index, 6 + index] });
				}
				expect(draw({ ...changed, w5: "idle" })).toMatchObject({ keys: ["apart", idleKey], counts: [undefined, 10] });
				// The stack is gone, so what works again has none to go to.
				expect(draw({ ...changed, w5: "idle", i1: "working" })).toMatchObject({ keys: ["apart", idleKey, "i1"], counts: [undefined, 9] });
			});

			it("puts one that needs the person, or whose state has no stack, at the end", () => {
				const draw = watchBoxes();
				const opened = draw();
				const changed = draw({ w1: "asking", i1: "done" });
				expect(changed).toMatchObject({ keys: [...stacks, "w1", "i1"], counts: [4, 4] });
				expect(changed.places.slice(0, opened.places.length).map(({ y }) => y)).toEqual(opened.places.map(({ y }) => y));
				// Both are in view, so neither goes into the other's stack.
				expect(draw({ w1: "idle", i1: "working" })).toMatchObject({ keys: [...stacks, "w1", "i1"], counts: [4, 4] });
				expect(draw()).toMatchObject({ keys: stacks, counts: [5, 5] });
			});

			it("stays below five after one that left it for the other stack, also when another ends", () => {
				const draw = watch();
				draw(crew());
				expect(draw(crew({ w1: "idle" }).filter(({ key }) => key !== "w2"))).toEqual(stacks);
			});
		});

		it("keeps the stack while one that left it stands where the person put it, and takes it back once that is undone", () => {
			const draw = watch();
			draw(team());
			const left = [stackKey, "apart", "w1"];
			expect(draw(team(["w1"]))).toEqual(left);
			// Moving one card saves the place of every card on its own.
			const positions = new Map([["root", { x: 0, y: 0 }], ["apart", { x: 600, y: 300 }], ["w1", { x: 900, y: 300 }]]);
			expect(draw(team(["w1"]), { positions })).toEqual(left);
			expect(draw(team(), { positions })).toEqual(left);
			expect(draw(team(["w1"]))).toEqual(left);
			expect(draw(team())).toEqual([stackKey, "apart"]);
		});

		describe("with workers that are still being set up", () => {
			const idleKey = fleetStackKey("root", "idle");
			const crew = (count: number) => children("root", "i", count, { pileState: "idle" });
			const starting = { pileState: "idle", starting: true };
			/** New workers, each given as working, starting or idle. */
			const fresh = (...states: Partial<FleetCanvasItem>[]) => states.map((state, index) => item(`n${index + 1}`, "root", state));
			const five = (state: Partial<FleetCanvasItem>) => fresh(state, state, state, state, state);

			it("stacks five that were all being set up when the map opened", () => {
				const draw = watch();
				expect(draw([...crew(7), ...five(starting)])).toEqual([idleKey]);
				expect(draw([...crew(7), ...five(working)])).toEqual([idleKey, stackKey]);
			});

			it("stacks five of which only the last was being set up", () => {
				const draw = watch();
				expect(draw([...crew(7), ...fresh(working, working, working, working, starting)])).toEqual([idleKey, "n1", "n2", "n3", "n4"]);
				expect(draw([...crew(7), ...five(working)])).toEqual([idleKey, stackKey]);
			});

			it("stacks five that start one by one while the map is open", () => {
				const draw = watch();
				draw(crew(7));
				for (const names of [[], ["n1"], ["n1", "n2"], ["n1", "n2", "n3"], ["n1", "n2", "n3", "n4"]]) {
					const before = names.map(() => working);
					expect(draw([...crew(7), ...fresh(...before, starting)])).toEqual([idleKey, ...names]);
					expect(draw([...crew(7), ...fresh(...before, working)])).toEqual([idleKey, ...(names.length === 4 ? [stackKey] : [...names, `n${names.length + 1}`])]);
				}
			});

			it("forms no stack with one, so nothing gathers and spreads again", () => {
				const draw = watch();
				const four = ["i1", "i2", "i3", "i4"];
				expect(draw(crew(4))).toEqual(four);
				expect(draw([...crew(4), ...fresh(starting)])).toEqual([...four, "n1"]);
				expect(draw([...crew(4), ...fresh(working)])).toEqual([...four, "n1"]);
			});

			it.each([
				["a stack", 7, [idleKey, "n1"]],
				["cards of their own", 3, ["i1", "i2", "i3", "n1"]],
			])("leaves one that worked, went idle and works again where it is, beside %s", (_, idle, drawn) => {
				const draw = watch();
				draw([...crew(idle), ...fresh(starting)]);
				for (const state of [working, { pileState: "idle" }, working]) expect(draw([...crew(idle), ...fresh(state)])).toEqual(drawn);
			});

			it("keeps the place of one whose start is tried again", () => {
				const draw = watch();
				const others = [...crew(7), ...children("root", "w", 4, working)];
				const drawn = [idleKey, "w1", "w2", "w3", "w4", "n1"];
				draw([...others, ...fresh({})]);
				for (const state of [starting, working]) expect(draw([...others, ...fresh(state)])).toEqual(drawn);
			});

			it("holds one that is ready and has nothing to do like any other", () => {
				const draw = watch();
				draw([...crew(7), ...five(starting)]);
				expect(draw([...crew(7), ...five({ pileState: "idle" })])).toEqual([idleKey]);
				expect(draw([...crew(7), ...five(working)])).toEqual([idleKey, "n1", "n2", "n3", "n4", "n5"]);
			});
		});

		it("holds nothing for a machine that has not answered", () => {
			const draw = watch();
			const saved = team().map((session) => ({ ...session, unread: true }));
			expect(draw(saved)).toEqual([stackKey, "apart"]);
			expect(draw(team(["w1"]))).toEqual(["w1", "apart", "w2", "w3", "w4", "w5"]);
		});

		it("is held through a time with stacks off", () => {
			const draw = watch();
			draw(team());
			expect(draw(team(["w1"]), { pile: false })).toEqual(["w1", "apart", "w2", "w3", "w4", "w5"]);
			expect(draw(team(["w1"]))).toEqual([stackKey, "apart", "w1"]);
		});
	});

	it("opens a stack into a tray under its row, with its sessions in rows of four", () => {
		const stackKey = fleetStackKey("root", "done");
		const layout = layoutFleetCanvas(
			[item("root"), item("before", "root"), ...children("root", "t", 6, { pileState: "done" })],
			{ openStacks: new Set([stackKey]) },
		);
		const [tray] = layout.trays;

		expect(keys(layout)).toEqual(["root", "before", stackKey, "t1", "t2", "t3", "t4", "t5", "t6"]);
		expect(boxOf(layout, stackKey).pile).toMatchObject({ open: true });
		expect(tray).toMatchObject({ stackKey, x: 0, y: 178, width: 1052, height: 140 });
		expect(boxOf(layout, "t1")).toMatchObject({ kind: "card", parentKey: stackKey, level: 3, x: 12, y: 190 });
		expect(boxOf(layout, "t4")).toMatchObject({ x: 792, y: 190 });
		expect(boxOf(layout, "t5")).toMatchObject({ x: 12, y: 254 });
		expect(layout).toMatchObject({ width: 1052, height: 318 });
	});

	it("keeps an open stack's siblings on its row and draws no line to the sessions in the tray", () => {
		const stackKey = fleetStackKey("root", "done");
		const layout = layoutFleetCanvas(
			[item("root"), item("before", "root"), ...children("root", "t", 6, { pileState: "done" })],
			{ openStacks: new Set([stackKey]) },
		);

		expect(boxOf(layout, "before")).toMatchObject({ x: 268, y: 96 });
		expect(boxOf(layout, stackKey)).toMatchObject({ x: 536, y: 96, width: FLEET_CARD_WIDTH, height: FLEET_STACK_HEIGHT });
		expect(layout.connectors.map((connector) => connector.toKey)).toEqual(["before", stackKey]);
	});

	it("draws one line from an open stack into its tray", () => {
		const stackKey = fleetStackKey("root", "done");
		const layout = layoutFleetCanvas(
			[item("root"), item("before", "root"), ...children("root", "t", 6, { pileState: "done" })],
			{ openStacks: new Set([stackKey]) },
		);
		const stack = boxOf(layout, stackKey);
		const { connector } = layout.trays[0]!;

		expect(connector.tip).toEqual({ x: centre(stack), y: 176 });
		expect(connector.path).toBe(`M ${centre(stack)} ${stack.y + stack.height} V 176`);
	});

	it("sets the trays of two open stacks on one row under each other", () => {
		const done = fleetStackKey("root", "done");
		const working = fleetStackKey("root", "working");
		const layout = layoutFleetCanvas(
			[item("root"), ...children("root", "d", 5, { pileState: "done" }), ...children("root", "w", 5, { pileState: "working" })],
			{ openStacks: new Set([done, working]) },
		);
		const [first, second] = layout.trays;

		expect([first!.stackKey, second!.stackKey]).toEqual([done, working]);
		expect(second!.y).toBe(first!.y + first!.height + 30);
		expect(boxOf(layout, done).y).toBe(boxOf(layout, working).y);
	});

	it("routes a later tray's line beside the trays above it, never through them", () => {
		const states = ["done", "idle", "working"];
		const layout = layoutFleetCanvas(
			[item("root"), ...states.flatMap((state) => children("root", `${state}-`, 6, { pileState: state }))],
			{ openStacks: new Set(states.map((state) => fleetStackKey("root", state))) },
		);

		expect(layout.trays).toHaveLength(3);
		for (const tray of layout.trays) {
			expect(tray.connector.path.endsWith(` V ${tray.y - 2}`)).toBe(true);
			expect(tray.connector.tip.x).toBeGreaterThan(tray.x);
			expect(tray.connector.tip.x).toBeLessThan(tray.x + tray.width);
			for (const other of layout.trays) {
				if (other !== tray) expect(crosses(tray.connector.path, other), `${tray.stackKey} through ${other.stackKey}`).toBe(false);
			}
			for (const box of layout.boxes) {
				expect(crosses(tray.connector.path, box), `${tray.stackKey} through ${box.key}`).toBe(false);
			}
			expect(Math.max(...cornersOf(tray.connector.path).map((point) => point.x))).toBeLessThanOrEqual(layout.width);
		}
	});

	it("keeps a tray clear of the sessions under the stack's siblings and of the tree that follows", () => {
		const stackKey = fleetStackKey("root", "done");
		const layout = layoutFleetCanvas(
			[
				item("root"),
				item("sibling", "root"),
				...children("sibling", "s", 3),
				...children("root", "t", 9, { pileState: "done" }),
				item("next"),
			],
			{ openStacks: new Set([stackKey]) },
		);
		const [tray] = layout.trays;
		const trayBox = { ...boxOf(layout, stackKey), ...tray! };

		for (const box of layout.boxes) {
			expect(overlaps(box, trayBox), `${box.key} and the tray`).toBe(box.parentKey === stackKey);
		}
		for (const [index, box] of layout.boxes.entries()) {
			for (const other of layout.boxes.slice(index + 1)) {
				expect(overlaps(box, other), `${box.key} overlaps ${other.key}`).toBe(false);
			}
		}
		expect(tray!.y + tray!.height).toBeLessThanOrEqual(layout.height);
	});

	it("sets each tree under the one before it, with no line between them", () => {
		const layout = layoutFleetCanvas([item("one"), ...children("one", "c", 3), item("two")]);

		expect(boxOf(layout, "two").y).toBe(188);
		expect(centre(boxOf(layout, "two"))).toBe(centre(boxOf(layout, "one")));
		expect(layout.connectors.some((connector) => connector.toKey === "two")).toBe(false);
	});

	it("keeps room under a card for its folded counts", () => {
		const layout = layoutFleetCanvas([item("folded", undefined, { below: 64 }), item("next")]);

		expect(boxOf(layout, "folded").height).toBe(FLEET_CARD_HEIGHT);
		expect(boxOf(layout, "next").y).toBe(156);
	});

	it("draws one connector per child, from the parent's bottom centre to just above the child", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "c", 3)]);
		const root = boxOf(layout, "root");

		expect(layout.connectors.map((connector) => [connector.fromKey, connector.toKey])).toEqual([
			["root", "c1"],
			["root", "c2"],
			["root", "c3"],
		]);
		for (const connector of layout.connectors) {
			const child = boxOf(layout, connector.toKey);
			expect(connector.tip).toEqual({ x: centre(child), y: child.y - 2 });
			expect(connector.path.startsWith(`M ${centre(root)} ${root.y + root.height} `)).toBe(true);
			expect(connector.path.endsWith(` V ${child.y - 2}`)).toBe(true);
		}
	});

	it("draws a session whose parent is not in the list as its own tree", () => {
		const layout = layoutFleetCanvas([item("orphan", "folded-away"), item("child", "orphan")]);

		expect(boxOf(layout, "orphan")).toMatchObject({ level: 1, parentKey: undefined, y: 0 });
		expect(boxOf(layout, "child")).toMatchObject({ level: 2, parentKey: "orphan" });
	});

	it("returns an empty drawing for no sessions", () => {
		expect(layoutFleetCanvas([])).toEqual({ boxes: [], connectors: [], trays: [], heldStacks: new Map(), width: 0, height: 0 });
	});

	it("rightward tree keeps card dimensions and trays clear", () => {
		const stackKey = fleetStackKey("root", "done");
		const items = [
			item("root"),
			item("folded", "root", { below: 44 }),
			item("manager", "root"),
			...children("manager", "m", 7),
			...children("root", "t", 5, { pileState: "done" }),
			...children("root", "w", 5, { pileState: "working" }),
			item("second"),
			item("alone", "second"),
		];
		const openStacks = new Set([stackKey, fleetStackKey("root", "working")]);
		const down = layoutFleetCanvas(items, { openStacks });
		const right = layoutFleetCanvas(items, { openStacks, direction: "right" });
		const middle = (box: Rectangle) => box.y + box.height / 2;
		const taken = right.boxes.map((box) => (box.key === "folded" ? { ...box, height: box.height + 44 } : box));

		expect(new Set(keys(right))).toEqual(new Set(keys(down)));
		for (const box of right.boxes) {
			expect([box.width, box.height]).toEqual([FLEET_CARD_WIDTH, box.kind === "stack" ? FLEET_STACK_HEIGHT : FLEET_CARD_HEIGHT]);
			if (box.parentKey) expect(box.x).toBeGreaterThanOrEqual(boxOf(right, box.parentKey).x + FLEET_CARD_WIDTH);
		}
		for (const [index, box] of taken.entries()) {
			expect(box.x + box.width).toBeLessThanOrEqual(right.width);
			expect(box.y).toBeGreaterThanOrEqual(0);
			expect(box.y + box.height).toBeLessThanOrEqual(right.height);
			for (const other of taken.slice(index + 1)) expect(overlaps(box, other), `${box.key} overlaps ${other.key}`).toBe(false);
		}
		expect(boxOf(right, "second").x).toBe(boxOf(right, "root").x);
		expect(boxOf(right, "second").y).toBeGreaterThan(boxOf(right, "root").y);
		for (const connector of right.connectors) {
			const [parent, child] = [boxOf(right, connector.fromKey), boxOf(right, connector.toKey)];
			expect(connector.tip).toEqual({ x: child.x - 2, y: middle(child) });
			expect(connector.path.startsWith(`M ${parent.x + parent.width} ${middle(parent)} `)).toBe(true);
			expect(connector.path.endsWith(` H ${child.x - 2}`)).toBe(true);
			for (const box of taken) {
				if (box.key !== parent.key && box.key !== child.key) {
					expect(crosses(connector.path, box), `${connector.toKey} line through ${box.key}`).toBe(false);
				}
			}
		}
		expect(right.trays).toHaveLength(2);
		for (const tray of right.trays) {
			const stack = boxOf(right, tray.stackKey);
			expect(tray.x).toBeGreaterThanOrEqual(stack.x + stack.width);
			expect(tray).toMatchObject({ width: 2 * FLEET_CARD_WIDTH + 36, height: 4 * FLEET_CARD_HEIGHT + 60 });
			expect(tray.x + tray.width).toBeLessThanOrEqual(right.width);
			expect(tray.y + tray.height).toBeLessThanOrEqual(right.height);
			expect(tray.connector.tip.x).toBe(tray.x - 2);
			expect(tray.connector.tip.y).toBeGreaterThan(tray.y);
			expect(tray.connector.tip.y).toBeLessThan(tray.y + tray.height);
			expect(tray.connector.path.startsWith(`M ${stack.x + stack.width} ${middle(stack)} `)).toBe(true);
			expect(tray.connector.path.endsWith(` H ${tray.x - 2}`)).toBe(true);
			for (const box of taken) {
				expect(overlaps(box, tray), `${box.key} and the tray of ${tray.stackKey}`).toBe(box.parentKey === tray.stackKey);
				if (box.key !== stack.key) expect(crosses(tray.connector.path, box), `tray line through ${box.key}`).toBe(false);
			}
			for (const other of right.trays) {
				if (other !== tray) expect(overlaps(tray, other) || crosses(tray.connector.path, other)).toBe(false);
			}
		}
	});

	it("turns rows into columns left to right, five cards to a column", () => {
		const layout = layoutFleetCanvas([item("root"), ...children("root", "c", 7)], { direction: "right" });
		const at = (key: string) => [boxOf(layout, key).x, boxOf(layout, key).y];

		expect(["c1", "c2", "c5", "c6", "c7"].map(at)).toEqual([[292, 28], [292, 100], [292, 316], [584, 28], [584, 100]]);
		expect(at("root")).toEqual([0, 158]);
		expect(layout).toMatchObject({ width: 832, height: 368 });
		expect(layout.connectors).toHaveLength(7);
	});

	it("never lets two boxes overlap in a wide and deep fleet", () => {
		const items: FleetCanvasItem[] = [];
		for (const machine of ["m1", "m2", "m3"]) {
			items.push(item(machine));
			for (const project of [`${machine}-p1`, `${machine}-p2`]) {
				items.push(item(project, machine));
				for (const orchestrator of [`${project}-o1`, `${project}-o2`, `${project}-o3`]) {
					items.push(item(orchestrator, project));
					const workers = children(orchestrator, `${orchestrator}-w`, orchestrator.endsWith("o1") ? 12 : 3);
					items.push(...workers);
					items.push(item(`${workers[0]!.key}-sub`, workers[0]!.key));
				}
			}
		}
		const layout = layoutFleetCanvas(items);

		expect(layout.boxes).toHaveLength(items.length);
		for (const [index, box] of layout.boxes.entries()) {
			expect(box.x).toBeGreaterThanOrEqual(0);
			expect(box.y).toBeGreaterThanOrEqual(0);
			expect(box.x + box.width).toBeLessThanOrEqual(layout.width);
			expect(box.y + box.height).toBeLessThanOrEqual(layout.height);
			for (const other of layout.boxes.slice(index + 1)) {
				expect(overlaps(box, other), `${box.key} overlaps ${other.key}`).toBe(false);
			}
		}
	});
});

describe("managers side by side, top down", () => {
	const team = (key: string, workers: number, parentKey = "lead") => [item(key, parentKey, { team: true }), ...children(key, `${key}-`, workers)];
	const above = [item("machine"), item("project", "machine"), item("lead", "project")];
	const sample = [...above, ...team("a", 4), ...team("b", 4)];
	// The map's width at 100%, inside its margins, in a 1280 window with the sidebar open, and in a narrow one.
	const WIDE = 1014;
	const NARROW = 615;
	const at = (layout: FleetCanvasLayout, key: string) => [boxOf(layout, key).x, boxOf(layout, key).y];
	const expectNoOverlap = (layout: FleetCanvasLayout) => {
		for (const [index, box] of layout.boxes.entries()) {
			for (const other of layout.boxes.slice(index + 1)) expect(overlaps(box, other), `${box.key} overlaps ${other.key}`).toBe(false);
			for (const connector of layout.connectors) {
				if (box.key !== connector.fromKey && box.key !== connector.toKey) {
					expect(crosses(connector.path, box), `${connector.toKey} line through ${box.key}`).toBe(false);
				}
			}
		}
	};

	it("puts two managers next to each other with their workers two by two, readable at 1280", () => {
		const layout = layoutFleetCanvas(sample, { room: WIDE });
		const y = (key: string) => boxOf(layout, key).y;

		expect(y("a")).toBe(y("b"));
		expect(boxOf(layout, "b").x).toBeGreaterThan(boxOf(layout, "a-2").x);
		for (const key of ["a", "b"]) {
			expect([y(`${key}-1`), y(`${key}-3`)]).toEqual([y(`${key}-2`), y(`${key}-4`)]);
			expect(y(`${key}-3`)).toBeGreaterThan(y(`${key}-1`));
			expect(boxOf(layout, `${key}-3`).x).toBe(boxOf(layout, `${key}-1`).x);
		}
		expect(layout.width * FLEET_READABLE_ZOOM).toBeLessThanOrEqual(WIDE);
		expectNoOverlap(layout);
	});

	it("keeps them side by side in a narrow window, each with its workers in one column", () => {
		const layout = layoutFleetCanvas(sample, { room: NARROW });

		expect(boxOf(layout, "a").y).toBe(boxOf(layout, "b").y);
		for (const key of ["a", "b"]) {
			const workers = [1, 2, 3, 4].map((index) => boxOf(layout, `${key}-${index}`));
			expect(new Set(workers.map((box) => box.x)).size).toBe(1);
			expect(workers.map((box) => box.y)).toEqual([...workers.map((box) => box.y)].sort((left, right) => left - right));
			for (const box of workers) {
				const connector = layout.connectors.find(({ toKey }) => toKey === box.key)!;
				expect(connector).toMatchObject({ heading: "right", tip: { x: box.x - 2, y: box.y + box.height / 2 } });
			}
		}
		expect(layout.width).toBeLessThanOrEqual(NARROW);
		expect(layout.height).toBeLessThanOrEqual(630);
		expectNoOverlap(layout);
	});

	it.each([[WIDE], [NARROW], [1300], [undefined]])("wraps five managers and the lead's own workers in order, in a room of %s", (room) => {
		const items = [
			...above, item("w1", "lead"), ...team("a", 4), ...team("b", 3), item("w2", "lead"), ...team("c", 5), ...team("d", 1), item("w3", "lead"), ...team("e", 2),
		];
		const layout = layoutFleetCanvas(items, { room });
		const row = layout.boxes.filter((box) => box.parentKey === "lead");

		expect(row.map((box) => box.key)).toEqual(["w1", "a", "b", "w2", "c", "d", "w3", "e"]);
		for (const [index, box] of row.slice(1).entries()) {
			const before = row[index]!;
			expect(box.y > before.y || (box.y === before.y && box.x > before.x), `${box.key} follows ${before.key}`).toBe(true);
		}
		if (room) expect(layout.width * FLEET_READABLE_ZOOM).toBeLessThanOrEqual(room);
		expect(new Set(row.map((box) => box.y)).size).toBeGreaterThan(1);
		expectNoOverlap(layout);
	});

	const columnsOf = (layout: FleetCanvasLayout, key: string) => new Set([1, 2, 3, 4].map((index) => boxOf(layout, `${key}-${index}`).x)).size;

	// Teams, and what may come beside them on every level above: a worker of the lead's, a session without a manager, a project.
	const own = children("lead", "own-", 1);
	const loose = children("project", "loose-", 1);
	const other = [item("other", "machine"), item("other-lead", "other")];
	const steps = { own, loose, other, third: team("c", 4), helper: [item("helper", "b-1")] };
	/** A worker with a session of its own counts as a manager. */
	const leading = (items: readonly FleetCanvasItem[], ...keys: string[]) =>
		items.map((each) => (keys.includes(each.key) ? { ...each, pileState: undefined, team: true } : each));
	const withStep = (items: FleetCanvasItem[], step: keyof typeof steps) =>
		[...(step === "helper" ? leading(items, "b-1") : items), ...steps[step]];

	it.each([[980, 1], [1011, 1], [1012, 2], [WIDE, 2], [1050, 2], [1068, 2], [1079, 2], [1080, 2], [1103, 2], [1104, 2], [1119, 2], [1284, 2]])(
		"keeps the teams' columns and places in a room of %s whatever starts beside them on any level",
		(room, columns) => {
			for (const order of [["own", "third", "loose", "helper", "other"], ["other", "loose", "own", "third", "helper"], ["helper", "loose", "own", "other", "third"]] as const) {
				let items = sample;
				let before = layoutFleetCanvas(items, { room });
				for (const step of order) {
					items = withStep(items, step);
					const layout = layoutFleetCanvas(items, { room });
					expect([columnsOf(layout, "a"), columnsOf(layout, "b")], step).toEqual([columns, columns]);
					for (const { key, x, y } of before.boxes.filter((box) => /^[ab]/.test(box.key))) {
						expect(Math.abs(boxOf(layout, key).x - x), `${key} after ${step}`).toBeLessThanOrEqual(28);
						// A helper makes room under its worker, in that team only.
						if (step !== "helper" || key.startsWith("a")) expect(boxOf(layout, key).y, `${key} after ${step}`).toBe(y);
					}
					expect(layout.width * FLEET_READABLE_ZOOM, step).toBeLessThanOrEqual(room);
					expectNoOverlap(layout);
					before = layout;
				}
			}
		},
	);

	it("keeps the columns of a manager that is alone when one of its workers starts a helper", () => {
		const one = [...above, ...team("b", 4)];
		const columns = () => [layoutFleetCanvas(one, { room: 1284 }), layoutFleetCanvas(withStep(one, "helper"), { room: 1284 })];
		expect(columns().map((layout) => columnsOf(layout, "b"))).toEqual([2, 2]);
	});

	it.each([[NARROW], [WIDE], [1284]])("keeps a worker with a stack of helpers inside its team's width, in a room of %s", (room) => {
		const layout = layoutFleetCanvas([...leading(sample, "b-1"), ...children("b-1", "idle-", 5, { pileState: "done" })], { room });
		expect([columnsOf(layout, "a"), boxOf(layout, "b").y]).toEqual([room === NARROW ? 1 : 2, boxOf(layout, "a").y]);
		expect(layout.width).toBe(layoutFleetCanvas(sample, { room }).width);
		expectNoOverlap(layout);
	});

	it.each([1, 2, 3])("changes no other team's columns when %s of a manager's three workers start helpers", (helped) => {
		const workers = ["c-1", "c-2", "c-3"].slice(0, helped);
		const second = [...other, ...leading(team("c", 3, "other-lead"), ...workers), ...workers.map((key) => item(`${key}-helper`, key))];
		const layout = layoutFleetCanvas([...sample, ...second], { room: WIDE });
		expect([columnsOf(layout, "a"), columnsOf(layout, "b")]).toEqual([2, 2]);
		expect(layout.width * FLEET_READABLE_ZOOM).toBeLessThanOrEqual(WIDE);
		expectNoOverlap(layout);
	});

	it.each([[WIDE, 1], [1174, 2], [1414, 2]])("keeps managers under one manager side by side whatever workers it starts and whichever team is closed, in a room of %s", (room, columns) => {
		const tiers = (own: number) => [...above, item("top", "lead", { team: true, leadsManagers: true }), ...team("a", 4, "top"), ...team("b", 4, "top"), ...children("top", "top-", own)];
		for (const own of [0, 1, 2, 3, 8]) {
			const layout = layoutFleetCanvas(tiers(own), { room });
			expect([columnsOf(layout, "a"), columnsOf(layout, "b"), boxOf(layout, "b").y], `${own}`).toEqual([columns, columns, boxOf(layout, "a").y]);
			expect(layout.width * FLEET_READABLE_ZOOM).toBeLessThanOrEqual(room);
			expectNoOverlap(layout);
		}
		const closed = layoutFleetCanvas(tiers(2).filter(({ parentKey }) => parentKey !== "a"), { room });
		expect([columnsOf(closed, "b"), boxOf(closed, "b").y]).toEqual([columns, boxOf(closed, "a").y]);
	});

	it("keeps managers under one manager side by side when a worker beside it starts a helper", () => {
		const tiers = [...above, item("top", "lead", { team: true, leadsManagers: true }), ...team("a", 4, "top"), ...team("b", 4, "top"), item("own-1", "lead")];
		const helped = [...leading(tiers, "own-1"), item("helper", "own-1")];
		for (const items of [tiers, helped]) {
			const layout = layoutFleetCanvas(items, { room: 1284 });
			expect([columnsOf(layout, "a"), columnsOf(layout, "b"), boxOf(layout, "b").y]).toEqual([2, 2, boxOf(layout, "a").y]);
		}
	});

	it("keeps a deep team inside its manager's width", () => {
		const helpers = [...withStep(sample, "helper"), item("helper-2", "b-1"), item("helper-3", "b-1", { team: true }), item("deep", "helper-3")];
		const layout = layoutFleetCanvas(helpers, { room: WIDE });
		expect([columnsOf(layout, "a"), boxOf(layout, "b").y]).toEqual([2, boxOf(layout, "a").y]);
		expect(layout.width).toBe(1068);
		expectNoOverlap(layout);
	});

	describe("the strips beside the rows above the teams", () => {
		const shapes = [[], own, [...own, ...loose], [...own, ...loose, ...other]];

		it.each([[WIDE, [1068, 1088, 1092, 1104]], [1084, [1068, 1088, 1116, 1144]], [1284, [1068, 1088, 1116, 1144]]])("are slim only where a team would be cut off, in a room of %s", (room, widths) => {
			const layouts = shapes.map((more) => layoutFleetCanvas([...sample, ...more], { room }));
			expect(layouts.map(({ width }) => width)).toEqual(widths);
			for (const { width } of layouts) expect(width * FLEET_READABLE_ZOOM).toBeLessThanOrEqual(room);
		});

		it.each([WIDE, 1084, 1284, NARROW])("leave the computer, the project and the lead in one straight line, in a room of %s", (room) => {
			for (const more of shapes) {
				const layout = layoutFleetCanvas([...sample, ...more], { room });
				expect(new Set(["machine", "project", "lead"].map((key) => boxOf(layout, key).x)).size).toBe(1);
				expectNoOverlap(layout);
			}
		});
	});

	it.each([
		["five sessions without a manager", children("other", "s-", 5)],
		["a lead with five workers and a session beside it", [item("lead-2", "other"), ...children("lead-2", "s-", 5), item("s-6", "other")]],
	])("cuts no team off when a second project has %s", (_, more) => {
		for (const room of [1012, WIDE, 1084, 1174, 1414]) {
			const layout = layoutFleetCanvas([...sample, ...own, item("other", "machine"), ...more], { room });
			expect([columnsOf(layout, "a"), columnsOf(layout, "b")], `${room}`).toEqual([2, 2]);
			expect(layout.width * FLEET_READABLE_ZOOM, `${room}`).toBeLessThanOrEqual(room);
			expectNoOverlap(layout);
		}
	});

	it("leaves rows of five in a fleet without teams, whatever the room is", () => {
		const items = [...above, ...children("lead", "w-", 7)];
		expect(layoutFleetCanvas(items, { room: NARROW })).toEqual(layoutFleetCanvas(items));
	});

	it("never cuts off teams with two columns, sets a card on another, or changes a team for another's helper, in 400 random fleets", () => {
		const columnsUnder = (boxes: readonly FleetCanvasBox[], key: string) => new Set(boxes.filter((box) => box.parentKey === key).map(({ x }) => x)).size;
		// Mulberry32 with a fixed seed: the same fleets in every run.
		let seed = 631;
		const random = () => {
			seed = (seed + 0x6d2b79f5) | 0;
			let mixed = Math.imul(seed ^ (seed >>> 15), 1 | seed);
			mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
			return ((mixed ^ (mixed >>> 14)) >>> 0) / 2 ** 32;
		};
		const upTo = (most: number) => Math.floor(random() * (most + 1));
		const some = (parentKey: string, prefix: string, count: number) =>
			children(parentKey, prefix, count).map((child) => (random() < 0.4 ? { ...child, pileState: "working" } : child));
		const manager = (key: string) => {
			const workers = some(key, `${key}-`, 1 + upTo(7));
			const subTeams = workers.slice(0, random() < 0.6 ? 0 : 1 + upTo(1)).map((worker) => {
				Object.assign(worker, { pileState: undefined, team: true });
				return some(worker.key, `${worker.key}-`, 1 + upTo(2));
			});
			const leadsManagers = subTeams.length > 1 && (2 * subTeams.length > workers.length || subTeams.every((helpers) => helpers.length > 1));
			return [item(key, "lead" + key[1], { team: true, leadsManagers }), ...workers, ...subTeams.flat()];
		};
		const project = (index: number) => [
			item(`p${index}`, "machine"),
			item(`lead${index}`, `p${index}`),
			...Array.from({ length: upTo(4) }, (_, each) => manager(`m${index}${each}`)).flat(),
			...some(`lead${index}`, `own${index}-`, upTo(7)),
			...some(`p${index}`, `loose${index}-`, upTo(7)),
		];
		const faults: string[] = [];
		for (let run = 0; run < 400; run++) {
			const items = [item("machine"), ...Array.from({ length: 1 + upTo(2) }, (_, index) => project(index)).flat()];
			const room = run % 2 ? 980 + upTo(100) : 560 + upTo(1140);
			const { boxes, width } = layoutFleetCanvas(items, { room });
			const teams = new Set(items.filter((each) => each.team && each.parentKey?.startsWith("lead")).map(({ key }) => key));
			const isPaired = [...teams].some((key) => columnsUnder(boxes, key) === 2);
			if (isPaired && width * FLEET_READABLE_ZOOM > room) faults.push(`fleet ${run} is ${width} wide in a room of ${room}`);
			boxes.forEach((box, index) => {
				const other = boxes.slice(index + 1).find((later) => overlaps(box, later));
				if (other) faults.push(`fleet ${run}: ${box.key} on ${other.key}, in a room of ${room}`);
			});
			const workers = items.filter((each) => !each.team && each.parentKey && teams.has(each.parentKey));
			const helped = workers[upTo(workers.length - 1)];
			if (!helped) continue;
			const after = layoutFleetCanvas([...leading(items, helped.key), item("new", helped.key)], { room });
			for (const key of teams) {
				if (key !== helped.parentKey && columnsUnder(boxes, key) !== columnsUnder(after.boxes, key)) faults.push(`fleet ${run}: a helper under ${helped.key} changes ${key}, in a room of ${room}`);
			}
		}
		expect(faults).toEqual([]);
	});

	describe("one manager", () => {
		const besideWorkers = (count: number) => [...above, ...team("a", 4), ...children("lead", "own-", count)];

		it.each([[1, WIDE], [2, WIDE], [4, WIDE], [1, NARROW], [2, NARROW], [4, NARROW]])("keeps its workers two by two beside %s workers of the lead's own, in a room of %s", (count, room) => {
			const layout = layoutFleetCanvas(besideWorkers(count), { room });
			expect(columnsOf(layout, "a")).toBe(2);
			expect(layout.width).toBeLessThanOrEqual(room);
			expectNoOverlap(layout);
		});

		it("sets them in one column where even one team does not fit", () => {
			const layout = layoutFleetCanvas(besideWorkers(2), { room: 480 });
			expect(columnsOf(layout, "a")).toBe(1);
			expect(layout.width).toBeLessThanOrEqual(480);
			expectNoOverlap(layout);
		});

		it("does so in each of two projects", () => {
			const projects = [...besideWorkers(1), item("other", "machine"), item("other-lead", "other"), ...team("b", 4, "other-lead")];
			const layout = layoutFleetCanvas(projects, { room: NARROW });
			expect([columnsOf(layout, "a"), columnsOf(layout, "b")]).toEqual([2, 2]);
			expectNoOverlap(layout);
		});
	});

	it("draws no line through a card in My layout when the window gets narrow after its places were saved", () => {
		const wide = layoutFleetCanvas(sample, { room: WIDE });
		const positions = new Map(wide.boxes.map(({ key, x, y }) => [key, { x, y }]));
		const narrow = layoutFleetCanvas(sample, { room: NARROW, positions });
		for (const { key } of sample) expect(at(narrow, key), key).toEqual(at(wide, key));
		expectNoOverlap(narrow);
		// One moved by hand is drawn by the same rule while it moves.
		expectNoOverlap(moveFleetCanvasBox(narrow, "a-2", { x: boxOf(narrow, "a-2").x, y: boxOf(narrow, "a-2").y + 4 }));
	});

	it("does not rearrange the other teams when one is closed", () => {
		const five = (closed?: string) => [...above, ...["a", "b", "c", "d", "e"].flatMap((key) => key === closed ? [item(key, "lead", { team: true, below: 26 })] : team(key, 4))];
		const columnsOf = (layout: FleetCanvasLayout) => new Set([1, 2, 3, 4].map((index) => boxOf(layout, `b-${index}`).x)).size;

		for (const room of [WIDE, NARROW, 1300]) {
			expect(columnsOf(layoutFleetCanvas(five("a"), { room }))).toBe(columnsOf(layoutFleetCanvas(five(), { room })));
		}
	});

	describe("a team with a stack", () => {
		const stackKey = fleetStackKey("a", "working");
		/** One to five of its workers leave the stack because they need the person. */
		const fleet = (asking: number, beside: string[], loose = 0) => [
			...above,
			item("a", "lead", { team: true }),
			...children("a", "s", 5, { pileState: "working" }).map((each, index) => index < asking ? { ...each, pileState: undefined } : each),
			...children("a", "loose", loose),
			...beside.flatMap((key) => team(key, 1)),
		];

		it.each([[["b", "c"]], [["b", "c", "d"]]])("moves nothing when workers leave the stack it is alone with, beside %s", (beside) => {
			const before = layoutFleetCanvas(fleet(0, beside), { room: 1200 });
			for (const asking of [1, 2, 3, 4]) {
				const after = layoutFleetCanvas(fleet(asking, beside), { room: 1200, heldStacks: before.heldStacks });
				expect(after.boxes).toHaveLength(before.boxes.length + asking);
				const sameRow = before.boxes.filter((box) => boxOf(after, box.key).y === box.y);
				for (const box of before.boxes) expect(boxOf(after, box.key).x, box.key).toBe(box.x);
				// Only its own second row makes room, below it.
				if (asking === 1) expect(sameRow).toHaveLength(before.boxes.length);
				expectNoOverlap(after);
			}
		});

		it("stands in the left column from the start, and leaves a team without one as narrow as its workers", () => {
			const layout = layoutFleetCanvas(fleet(0, ["b"]), { room: 1200 });
			const asked = layoutFleetCanvas(fleet(1, ["b"]), { room: 1200, heldStacks: layout.heldStacks });
			expect(boxOf(layout, stackKey).x).toBeLessThan(boxOf(layout, "a").x);
			expect(boxOf(asked, "s1").x).toBeGreaterThan(boxOf(asked, stackKey).x);
			expect(boxOf(layout, "b").x).toBe(boxOf(layout, "b-1").x);
		});

		it("keeps its open tray's size while workers leave it, and sizes it anew once it is closed and opened", () => {
			const openStacks = new Set([stackKey]);
			let layout = layoutFleetCanvas(fleet(0, ["b", "c"]), { room: 1200, openStacks });
			const size = ({ trays: [tray] }: FleetCanvasLayout) => [tray!.width, tray!.height];
			const opened = size(layout);
			// Those that left stand two by two after the stack. Their rows push the teams below down, and nothing else moves.
			for (const [asking, down] of [[1, 12], [2, 80], [3, 0], [4, 80]] as const) {
				const team = fleet(asking, ["b", "c"]);
				const next = layoutFleetCanvas(team, { room: 1200, openStacks, heldStacks: layout.heldStacks });
				expect(size(next)).toEqual(opened);
				for (const key of ["machine", "project", "lead", "a", stackKey, "b", "b-1", "c", "c-1"]) {
					const before = boxOf(layout, key);
					expect(boxOf(next, key), key).toMatchObject({ x: before.x, y: before.y + (/^[bc]/.test(key) ? down : 0) });
				}
				const settled = layoutFleetCanvas(team, { room: 1200, openStacks, heldStacks: next.heldStacks });
				expect(settled.heldStacks, "nothing new to hold").toBe(next.heldStacks);
				expectNoOverlap(next);
				layout = next;
			}
			const closed = layoutFleetCanvas(fleet(4, ["b", "c"]), { room: 1200, heldStacks: layout.heldStacks });
			const again = layoutFleetCanvas(fleet(4, ["b", "c"]), { room: 1200, openStacks, heldStacks: closed.heldStacks });
			expect(size(again)[0]).toBeLessThan(opened[0]!);
			expect(size(again)[1]).toBeLessThan(opened[1]!);
		});

		it("grows by one card in a narrow window, and moves no team sideways", () => {
			const before = layoutFleetCanvas(fleet(0, ["b", "c"]), { room: NARROW });
			const after = layoutFleetCanvas(fleet(1, ["b", "c"]), { room: NARROW, heldStacks: before.heldStacks });
			for (const box of before.boxes) {
				expect(boxOf(after, box.key).x, box.key).toBe(box.x);
				expect(boxOf(after, box.key).y - box.y).toBeGreaterThanOrEqual(0);
				expect(boxOf(after, box.key).y - box.y).toBeLessThanOrEqual(64);
			}
		});
	});

	it("keeps a pile's tray clear of the team it opens in and the team beside it", () => {
		const items = [...above, item("a", "lead", { team: true }), item("a-0", "a"), ...children("a", "a-", 6, { pileState: "done" }), ...team("b", 4)];
		for (const room of [WIDE, NARROW]) {
			const layout = layoutFleetCanvas(items, { room, openStacks: new Set([fleetStackKey("a", "done")]) });
			const [tray] = layout.trays;
			expectNoOverlap(layout);
			for (const box of layout.boxes) expect(overlaps(box, tray!), `${box.key} and the tray`).toBe(box.parentKey === tray!.stackKey);
		}
	});

	it("sets a team shown alone two by two in a narrow window too", () => {
		const layout = layoutFleetCanvas([...above, ...team("a", 4)], { room: NARROW });
		expect(boxOf(layout, "a-1").y).toBe(boxOf(layout, "a-2").y);
		expect(layout.width).toBeLessThanOrEqual(NARROW);
	});

	it("leaves a lead's own workers in rows of five, and Left to right as it was", () => {
		const alone = [...above, ...children("lead", "c", 7)];
		expect(layoutFleetCanvas(alone, { room: NARROW })).toEqual(layoutFleetCanvas(alone));

		const plain = sample.map(({ team: _, ...rest }) => rest);
		expect(layoutFleetCanvas(sample, { direction: "right", room: NARROW })).toEqual(layoutFleetCanvas(plain, { direction: "right" }));
	});

	it("keeps lines off the other cards once a card in a one-column team is moved by hand", () => {
		const drawn = layoutFleetCanvas(sample, { room: NARROW });
		const { x, y } = boxOf(drawn, "b-4");
		const layout = layoutFleetCanvas(sample, { room: NARROW, positions: moveCard(drawn.boxes, "b-4", { x, y: y + 24 }) });

		for (const box of drawn.boxes) expect(at(layout, box.key)).toEqual(box.key === "b-4" ? [x, y + 24] : at(drawn, box.key));
		expectNoOverlap(layout);
		expectNoOverlap(moveFleetCanvasBox(layout, "b-4", { x, y: y + 60 }));
	});
});

describe("a person's own arrangement", () => {
	const session = (id: string, machineId = "local") => fleetSessionKey("storefront", machineId, id);
	const [manager, key, sibling] = ["release", "store-214", "store-216"].map((id) => session(id)) as [string, string, string];
	const items = [item(manager), item(key, manager), item(sibling, manager)];
	const saved: Positions = new Map([[manager, { x: 220, y: 0 }], [key, { x: 40, y: 80 }], [sibling, { x: 400, y: 80 }]]);
	const pointsOf = (layout: FleetCanvasLayout) => new Map(layout.boxes.map(({ key, x, y }): [string, Point] => [key, { x, y }]));
	const expectClear = (layout: FleetCanvasLayout) => {
		for (const [index, box] of layout.boxes.entries()) {
			for (const other of layout.boxes.slice(index + 1)) expect(overlaps(box, other), `${box.key} overlaps ${other.key}`).toBe(false);
			for (const tray of layout.trays) expect(overlaps(box, tray), `${box.key} and a tray`).toBe(box.parentKey === tray.stackKey);
		}
	};
	const expectJoined = (layout: FleetCanvasLayout) => {
		for (const connector of layout.connectors) {
			const [from, to] = [boxOf(layout, connector.fromKey), boxOf(layout, connector.toKey)];
			const points = cornersOf(connector.path);
			const touches = (point: Point, box: Rectangle, by: number) =>
				point.x >= box.x - by && point.x <= box.x + box.width + by && point.y >= box.y - by && point.y <= box.y + box.height + by;
			expect(touches(points[0]!, from, 0), `${connector.toKey} leaves its parent`).toBe(true);
			expect(points.at(-1)).toEqual(connector.tip);
			expect(touches(connector.tip, to, 2), `${connector.toKey} is reached`).toBe(true);
		}
	};

	it("nudge, undo and arrival preserve unrelated coordinates", () => {
		const before = layoutFleetCanvas(items, { positions: saved });
		expect(pointsOf(before)).toEqual(new Map(saved));

		const moved = moveCard(before.boxes, key, { x: 52, y: 80 });
		expect(moved?.get(key)).toEqual({ x: 52, y: 80 });
		expect(moved?.get(sibling)).toEqual({ x: 400, y: 80 });
		expect(moveCard(before.boxes, key, { x: 400, y: 80 })).toBeUndefined();

		const newcomers = [item(session("store-400"), manager), item(session("store-214", "build-box"), manager)];
		const joined = layoutFleetCanvas([items[0]!, ...newcomers, ...items.slice(1)], { positions: moved });
		const afterJoin = pointsOf(joined);
		expect(afterJoin.get(key)).toEqual({ x: 52, y: 80 });
		expect(afterJoin.get(sibling)).toEqual({ x: 400, y: 80 });
		expect(afterJoin.get(manager)).toEqual({ x: 220, y: 0 });
		expect(afterJoin.get(session("store-214", "build-box"))).not.toEqual(afterJoin.get(key));
		expectClear(joined);
		expectJoined(joined);

		const afterUndo = moveCard(joined.boxes, key, { x: 40, y: 80 })!;
		expect(afterUndo.get(key)).toEqual({ x: 40, y: 80 });
		expect(afterUndo.get(sibling)).toEqual({ x: 400, y: 80 });

		const crowded = layoutFleetCanvas([...items, item("blocker", manager)], { positions: new Map([...moved!, ["blocker", { x: -210, y: 80 }]]) });
		expect(moveCard(crowded.boxes, key, { x: 40, y: 80 })).toBeUndefined();
		const blockedUndo = pointsOf(crowded);
		expect(blockedUndo.get(key)).toEqual({ x: 52, y: 80 });
	});

	it("rejects a drop on the counts under a folded card, and keeps newcomers off them", () => {
		const layout = layoutFleetCanvas([items[0]!, { ...items[1]!, below: 44 }, items[2]!], { positions: saved });

		expect(boxOf(layout, key).below).toBe(44);
		expect(moveCard(layout.boxes, sibling, { x: 40, y: 150 })).toBeUndefined();
		expect(moveCard(layout.boxes, sibling, { x: 40, y: 190 })).toBeDefined();
	});

	it("leaves a stack and its tray where they are, and lets a worker out of the tray", () => {
		const stackKey = fleetStackKey(manager, "working");
		const workers = children(manager, "w", 6, { pileState: "working" });
		const everyone = [items[0]!, ...workers, items[1]!];
		const openStacks = new Set([stackKey]);
		const drawn = layoutFleetCanvas(everyone, { openStacks });
		const footprints = fleetCanvasFootprints(drawn);
		const tray = drawn.trays[0]!;

		expect(moveCard(footprints, key, { x: tray.x + 4, y: tray.y + 4 })).toBeUndefined();
		const start = boxOf(drawn, key);
		const moved = moveCard(footprints, key, { x: start.x + 60, y: start.y - 24 })!;
		expect([...moved.keys()].sort()).toEqual([manager, key, stackKey].sort());

		const placed = layoutFleetCanvas(everyone, { openStacks, positions: moved });
		expect(pointsOf(placed).get(stackKey)).toEqual(pointsOf(drawn).get(stackKey));
		expect(placed.trays[0]).toMatchObject({ x: tray.x, y: tray.y, width: tray.width, height: tray.height });
		expectClear(placed);
		expectJoined(placed);

		const out = moveCard(footprints, "w2", { x: tray.x, y: tray.y + tray.height + 40 })!;
		const taken = layoutFleetCanvas(everyone, { openStacks, positions: out });
		expect(boxOf(taken, "w2")).toMatchObject({ parentKey: manager, x: tray.x, y: tray.y + tray.height + 40 });
		expect(boxOf(taken, stackKey).pile?.memberKeys).toEqual(["w1", "w3", "w4", "w5", "w6"]);
		expect(pointsOf(taken).get(stackKey)).toEqual(pointsOf(drawn).get(stackKey));
		expectClear(taken);
	});

	it("does not pile a placed card when a fifth sibling joins", () => {
		const four = [item(manager), ...children(manager, "w", 4, { pileState: "working" })];
		const drawn = layoutFleetCanvas(four);
		const moved = moveCard(drawn.boxes, "w1", { x: boxOf(drawn, "w1").x, y: boxOf(drawn, "w1").y + 12 })!;
		const joined = layoutFleetCanvas([...four, item("w5", manager, { pileState: "working" })], { positions: moved });

		expect(joined.boxes.every((box) => box.kind === "card")).toBe(true);
		for (const [placedKey, point] of moved) expect(pointsOf(joined).get(placedKey)).toEqual(point);
		expectClear(joined);
	});

	it.each(["down", "right"] as const)("keeps every line on its cards after a move from a wrapped %s drawing, and off the others", (direction) => {
		const many = [item("root"), ...children("root", "c", 12), item("leaf", "c3")];
		const drawn = layoutFleetCanvas(many, { direction });
		const last = boxOf(drawn, "c12");
		const layout = layoutFleetCanvas(many, { positions: moveCard(drawn.boxes, "c12", { x: last.x + 12, y: last.y + 12 }) });

		expect(boxOf(layout, "c12")).toMatchObject({ x: last.x + 12, y: last.y + 12, parentKey: "root" });
		expect(layout.connectors).toHaveLength(13);
		expectJoined(layout);
		for (const connector of layout.connectors) {
			expect(connector.heading).toBe(direction);
			for (const box of layout.boxes) {
				if (box.key !== connector.fromKey && box.key !== connector.toKey) {
					expect(crosses(connector.path, box), `${connector.toKey} line through ${box.key}`).toBe(false);
				}
			}
		}
		expect(layout.width).toBeGreaterThanOrEqual(last.x + 12 + FLEET_CARD_WIDTH);
	});

	it("draws lines and bounds around a card moved above and left of its parent", () => {
		const layout = layoutFleetCanvas(items, { positions: new Map([...saved, [key, { x: -300, y: -200 }]]) });

		expectJoined(layout);
		expect(layout.origin).toEqual({ x: -300, y: -200 });
		expect([layout.width, layout.height]).toEqual([948, 332]);
		expect(layout.connectors.find((connector) => connector.toKey === key)?.heading).toBe("up");
	});

	it("carries a card and its lines under the pointer without moving anything else", () => {
		const layout = layoutFleetCanvas(items, { positions: saved });
		const carried = moveFleetCanvasBox(layout, key, { x: 390, y: 84 });

		expect(pointsOf(carried)).toEqual(new Map([...saved, [key, { x: 390, y: 84 }]]));
		expectJoined(carried);
		expect(carried.connectors.find((connector) => connector.toKey === sibling)).toEqual(layout.connectors.find((connector) => connector.toKey === sibling));
	});

	it("keeps the newest of two saved cards that share a place, and clears the other", () => {
		const layout = layoutFleetCanvas(items, { positions: new Map([[key, { x: 40, y: 80 }], [manager, { x: 220, y: 0 }], [sibling, { x: 60, y: 90 }]]) });

		expect(pointsOf(layout).get(sibling)).toEqual({ x: 60, y: 90 });
		expectClear(layout);
	});

	describe("storage", () => {
		const globalScope = "global";
		const scope = fleetProjectKey("storefront", "local");
		const otherMachineScope = fleetProjectKey("storefront", "build-box");
		let entries: Map<string, string>;
		beforeEach(() => {
			entries = new Map();
			vi.stubGlobal("window", { localStorage: {
				getItem: (name: string) => entries.get(name) ?? null,
				setItem: (name: string, value: string) => { entries.set(name, value); },
			} });
		});
		afterEach(() => vi.unstubAllGlobals());

		it("keeps each map's positions apart", () => {
			expect(writePositions(globalScope, saved)).toBe(true);
			const beforeTemporaryMove = readPositions(globalScope);
			expect(beforeTemporaryMove).toEqual(saved);

			expect(writePositions(scope, new Map([[key, { x: 1.5, y: -2 }], [fleetStackKey(manager, "working"), { x: 5, y: 5 }]]))).toBe(true);
			expect(readPositions(scope)).toEqual(new Map([[key, { x: 1.5, y: -2 }]]));
			expect(readPositions(globalScope)).toEqual(beforeTemporaryMove);
			expect(readPositions(otherMachineScope).size).toBe(0);
		});

		it("keeps every card of a large map, and never reports a partial save as saved", () => {
			const large = new Map(Array.from({ length: 2_500 }, (_, index) => [fleetSessionKey("storefront", "local", `store-${index}`), { x: index * 268, y: 80 }]));
			expect(writePositions(scope, large)).toBe(true);
			expect(readPositions(scope)).toEqual(large);

			expect(writePositions(scope, new Map([...large, [key, { x: Number.POSITIVE_INFINITY, y: 80 }]]))).toBe(false);
			expect(readPositions(scope)).toEqual(large);
		});

		it("ignores what it cannot read and says when it cannot save", () => {
			writePositions(scope, saved);
			const [name] = [...entries.keys()];
			for (const malformed of ["not json", "null", "[]", "{}", '"text"', "[1,2]"]) {
				entries.set(name!, malformed);
				expect(readPositions(scope).size, malformed).toBe(0);
			}
			entries.set(name!, `[["bad",{"x":null,"y":2}],["far",{"x":1e999,"y":2}],["text",{"x":"1","y":2}],[3,{"x":1,"y":2}],["good",{"x":1,"y":2}],null]`);
			expect(readPositions(scope)).toEqual(new Map([["good", { x: 1, y: 2 }]]));

			vi.stubGlobal("window", { localStorage: { getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("full"); } } });
			expect(writePositions(scope, saved)).toBe(false);
			expect(readPositions(scope).size).toBe(0);
		});
	});
});
