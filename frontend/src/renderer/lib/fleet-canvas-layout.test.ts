// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
	FLEET_CARD_HEIGHT,
	FLEET_CARD_WIDTH,
	FLEET_STACK_HEIGHT,
	fleetStackKey,
	layoutFleetCanvas,
	type FleetCanvasBox,
	type FleetCanvasItem,
	type FleetCanvasLayout,
} from "./fleet-canvas-layout";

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
		expect(layoutFleetCanvas([])).toEqual({ boxes: [], connectors: [], trays: [], width: 0, height: 0 });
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
