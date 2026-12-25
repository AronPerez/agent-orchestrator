/** Where the orchestrator and the workers of the replay graph stand, and the lines between them. */

export type GraphPoint = { x: number; y: number };
export type GraphLayout = {
	height: number;
	nodeWidth: number;
	hubWidth: number;
	hub: GraphPoint;
	nodes: GraphPoint[];
};

/** Above this many workers the graph gives way to a list. */
export const GRAPH_MAX_WORKERS = 8;
export const GRAPH_NODE_HEIGHT = 44;
const EDGE = GRAPH_NODE_HEIGHT / 2;

/** The orchestrator in the middle, workers in two columns around it. */
export function graphLayout(workers: number, width: number, wide: boolean): GraphLayout {
	const many = workers > 4;
	const nodeWidth = Math.min(Math.floor(width * 0.39), wide ? 186 : 150);
	const height = many ? (wide ? 400 : 348) : workers > 2 ? 280 : 226;
	const middle = workers <= 2 ? 40 : height / 2;
	const reach = wide ? [79, 68] : [68, 68];
	const rows = many ? [24, middle - reach[0]!, middle + reach[1]!, height - 24] : workers > 2 ? [30, height - 30] : [height - 34];
	const nodes = Array.from({ length: workers }, (_, worker) => {
		// Three workers: one above the orchestrator, two below.
		const slot = workers === 3 ? worker + 1 : worker;
		const centered = workers === 1 || (workers === 3 && worker === 0);
		const x = centered ? width / 2 : slot % 2 ? width - nodeWidth / 2 - 1 : nodeWidth / 2 + 1;
		return { x, y: rows[Math.floor(slot / 2)]! };
	});
	return { height, nodeWidth, hubWidth: Math.max(128, nodeWidth), hub: { x: width / 2, y: middle }, nodes };
}

/**
 * The line from the orchestrator to a worker, or back. The two directions run
 * beside each other, never on top of one another, down to the narrowest panel.
 */
export function hubEdge(layout: GraphLayout, worker: number, toHub: boolean): string {
	const { hub, nodes, nodeWidth } = layout;
	const node = nodes[worker]!;
	const side = Math.sign(node.x - hub.x);
	const rise = Math.sign(node.y - hub.y);
	if (side === 0) {
		const x = hub.x + (toHub ? -6 : 6);
		const [from, to] = [hub.y + rise * EDGE, node.y - rise * EDGE];
		return toHub ? `M${x} ${to} V${from}` : `M${x} ${from} V${to}`;
	}
	const many = nodes.length > 4;
	const outer = Math.abs(node.y - hub.y) > 100;
	const lanes = many ? 4 : 2;
	const gutter = hub.x - nodeWidth - 1;
	const step = Math.max(4, Math.min(many ? 12 : 18, (gutter - 8) / (lanes - 0.5)));
	// Outer rows take the lanes nearest the middle, so no line crosses another.
	const lane = (many && !outer ? 2 : 0) + (toHub ? 0 : 1);
	const hubX = hub.x + side * step * (lane + 0.5);
	const hubY = hub.y + rise * EDGE;
	const nodeX = node.x - (side * nodeWidth) / 2;
	const nodeY = node.y + (lane % 2 ? -1 : 1) * rise * 5;
	const corner = `${hubX} ${nodeY}`;
	return toHub
		? `M${nodeX} ${nodeY} C${corner} ${corner} ${hubX} ${hubY}`
		: `M${hubX} ${hubY} C${corner} ${corner} ${nodeX} ${nodeY}`;
}

/** The line from one worker to another. */
export function peerEdge(layout: GraphLayout, from: number, to: number): string {
	const { hub, nodes, nodeWidth } = layout;
	const a = nodes[from]!;
	const b = nodes[to]!;
	const half = nodeWidth / 2;
	// Each direction keeps its own side of the middle of the box.
	const off = from < to ? -6 : 6;
	if (a.x === b.x) {
		const between = nodes.some((node) => node.x === a.x && (node.y - a.y) * (node.y - b.y) < 0);
		const down = Math.sign(b.y - a.y);
		if (!between) return `M${a.x + off} ${a.y + down * EDGE} V${b.y - down * EDGE}`;
		const inward = Math.sign(hub.x - a.x) || 1;
		const x = a.x + inward * half;
		const bend = x + inward * (18 + off);
		return `M${x} ${a.y + off} C${bend} ${a.y + off} ${bend} ${b.y + off} ${x} ${b.y + off}`;
	}
	// A box in the middle over one at a side, too narrow to have space between
	// them: out of the side of the upper one, round a corner, into the lower.
	if (Math.abs(a.x - b.x) < nodeWidth) {
		const [upper, lower] = a.y < b.y ? [a, b] : [b, a];
		const side = Math.sign(lower.x - upper.x);
		const x = lower.x - side * off;
		const y = upper.y + off;
		const corner = `${x} ${y}`;
		const [start, end] = [`${upper.x + side * half} ${y}`, `${x} ${lower.y - EDGE}`];
		return upper === a ? `M${start} C${corner} ${corner} ${end}` : `M${end} C${corner} ${corner} ${start}`;
	}
	const along = Math.sign(b.x - a.x);
	const ax = a.x + along * half;
	const bx = b.x - along * half;
	const ay = a.y + off;
	const by = b.y + off;
	if (a.y === b.y) return `M${ax} ${ay} H${bx}`;
	const middle = (ax + bx) / 2;
	return `M${ax} ${ay} C${middle} ${ay} ${middle} ${by} ${bx} ${by}`;
}
