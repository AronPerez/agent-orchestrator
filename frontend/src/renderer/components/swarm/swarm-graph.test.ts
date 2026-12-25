import { describe, expect, it } from "vitest";
import { GRAPH_MAX_WORKERS, graphLayout, hubEdge, peerEdge } from "./swarm-graph";

/** Where a path of M, V, H and C commands starts and ends. */
function ends(path: string) {
	let at = { x: 0, y: 0 };
	let start = at;
	for (const [, command, rest] of path.matchAll(/([MVHC])([^MVHC]*)/g)) {
		const values = rest!.trim().split(/\s+/).map(Number);
		if (command === "V") at = { x: at.x, y: values[0]! };
		else if (command === "H") at = { x: values[0]!, y: at.y };
		else at = { x: values.at(-2)!, y: values.at(-1)! };
		if (command === "M") start = at;
	}
	return { start, end: at };
}

const apart = (a: { x: number; y: number }, b: { x: number; y: number }) => Math.hypot(a.x - b.x, a.y - b.y);

/** The narrowest right panel, the panel of a 390 px window, the usual panel and the full window. */
const WIDTHS = [256, 330, 366, 900];
const COUNTS = Array.from({ length: GRAPH_MAX_WORKERS }, (_, index) => index + 1);

describe("replay graph", () => {
	it.each(WIDTHS)("keeps both directions of a line apart at %i px", (width) => {
		for (const count of COUNTS) {
			const layout = graphLayout(count, width, width > 600);
			for (let worker = 0; worker < count; worker++) {
				const out = ends(hubEdge(layout, worker, false));
				const back = ends(hubEdge(layout, worker, true));
				expect(apart(out.start, back.end)).toBeGreaterThanOrEqual(4);
				expect(apart(out.end, back.start)).toBeGreaterThanOrEqual(4);
				for (let other = worker + 1; other < count; other++) {
					const there = ends(peerEdge(layout, worker, other));
					const here = ends(peerEdge(layout, other, worker));
					expect(apart(there.start, here.end)).toBeGreaterThanOrEqual(4);
					expect(apart(there.end, here.start)).toBeGreaterThanOrEqual(4);
				}
			}
		}
	});

	it.each(WIDTHS)("takes a worker's line to another round the orchestrator at %i px", (width) => {
		// Three workers: one stands over the orchestrator, two below it to the sides.
		const layout = graphLayout(3, width, width > 600);
		for (const [from, to] of [[0, 1], [1, 0], [0, 2], [2, 0]] as const) {
			const points = peerEdge(layout, from, to).match(/-?[\d.]+/g)!.map(Number);
			const [x0, y0, x1, y1, x2, y2, x3, y3] = points as [number, number, number, number, number, number, number, number];
			for (let step = 0; step <= 40; step++) {
				const at = step / 40;
				const bezier = (a: number, b: number, c: number, d: number) => (1 - at) ** 3 * a + 3 * (1 - at) ** 2 * at * b + 3 * (1 - at) * at ** 2 * c + at ** 3 * d;
				const inside = Math.abs(bezier(x0, x1, x2, x3) - layout.hub.x) < layout.hubWidth / 2 && Math.abs(bezier(y0, y1, y2, y3) - layout.hub.y) < 22;
				expect(inside, `${from} to ${to}`).toBe(false);
			}
		}
	});

	it.each(WIDTHS)("keeps every box inside %i px and off the others", (width) => {
		for (const count of COUNTS) {
			const { nodes, nodeWidth, hub, hubWidth, height } = graphLayout(count, width, width > 600);
			const boxes = [{ ...hub, width: hubWidth }, ...nodes.map((node) => ({ ...node, width: nodeWidth }))];
			boxes.forEach((box, index) => {
				expect(box.x - box.width / 2).toBeGreaterThanOrEqual(0);
				expect(box.x + box.width / 2).toBeLessThanOrEqual(width);
				expect(box.y - 22).toBeGreaterThanOrEqual(0);
				expect(box.y + 22).toBeLessThanOrEqual(height);
				for (const other of boxes.slice(index + 1)) {
					const overlapping = Math.abs(box.x - other.x) < (box.width + other.width) / 2 && Math.abs(box.y - other.y) < 44;
					expect(overlapping, `${count} workers at ${width}`).toBe(false);
				}
			});
		}
	});
});
