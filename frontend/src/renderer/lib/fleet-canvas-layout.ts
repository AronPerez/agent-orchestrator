export const FLEET_CARD_WIDTH = 248;
export const FLEET_CARD_HEIGHT = 52;
export const FLEET_STACK_HEIGHT = 40;
export const FLEET_PILE_FROM = 5;

const SIBLING_GAP = 20;
const ROW_GAP = 44;
const TREE_GAP = 40;
const RAIL_INSET = 28;
const RAIL_OFFSET = 10;
const WRAP_CARDS = 5;
const BUS_RISE = ROW_GAP / 2;
const CORNER = 8;
const TIP_GAP = 2;
const TRAY_COLUMNS = 4;
const TRAY_GAP = 12;
const TRAY_PADDING = 12;
const TRAY_DROP = 30;
const TRAY_TIP_INSET = 24;
const TRAY_CORRIDOR = 24;

export type FleetCanvasItem = {
	key: string;
	parentKey?: string;
	// Unset for a card that must never pile: one that needs the person, or holds folded sessions.
	pileState?: string;
	below?: number;
};

export type FleetCanvasBox = {
	key: string;
	parentKey?: string;
	kind: "card" | "stack";
	level: number;
	x: number;
	y: number;
	width: number;
	height: number;
	pile?: FleetCanvasPile;
};

export type FleetCanvasPile = { state: string; memberKeys: string[]; open: boolean };

export type FleetCanvasConnector = {
	fromKey: string;
	toKey: string;
	path: string;
	tip: { x: number; y: number };
};

export type FleetCanvasTray = {
	stackKey: string;
	x: number;
	y: number;
	width: number;
	height: number;
	connector: Pick<FleetCanvasConnector, "path" | "tip">;
};

export type FleetCanvasLayout = {
	boxes: FleetCanvasBox[];
	connectors: FleetCanvasConnector[];
	trays: FleetCanvasTray[];
	width: number;
	height: number;
};

export type FleetCanvasDirection = "down" | "right";

export type FleetCanvasOptions = { pile?: boolean; openStacks?: ReadonlySet<string>; direction?: FleetCanvasDirection };

// Everything is worked out as if drawn top down (x across siblings, y down the levels); `turn` writes it for the direction.
type Axes = {
	turn: (x: number, y: number) => { x: number; y: number };
	deeperCommand: "V" | "H";
	acrossCommand: "H" | "V";
	wrap: number;
	card: (height: number, below: number) => Pick<LayoutNode, "across" | "deep" | "trail" | "port">;
};

const AXES: Record<FleetCanvasDirection, Axes> = {
	down: {
		turn: (x, y) => ({ x, y }),
		deeperCommand: "V",
		acrossCommand: "H",
		wrap: WRAP_CARDS * (FLEET_CARD_WIDTH + SIBLING_GAP),
		card: (height, below) => ({ across: FLEET_CARD_WIDTH, deep: height, trail: below, port: FLEET_CARD_WIDTH / 2 }),
	},
	right: {
		turn: (x, y) => ({ x: y, y: x }),
		deeperCommand: "H",
		acrossCommand: "V",
		wrap: WRAP_CARDS * (FLEET_CARD_HEIGHT + SIBLING_GAP),
		card: (height, below) => ({ across: height + below, deep: FLEET_CARD_WIDTH, trail: 0, port: height / 2 }),
	},
};

type LayoutNode = {
	key: string;
	parent?: LayoutNode;
	kind: "card" | "stack";
	level: number;
	height: number;
	across: number;
	deep: number;
	trail: number;
	port: number;
	pileState?: string;
	pile?: FleetCanvasPile;
	tray?: {
		members: LayoutNode[];
		columns: number;
		width: number;
		height: number;
		x: number;
		y: number;
		detour?: { busY: number; corridorX: number };
	};
	children: LayoutNode[];
	rows: LayoutNode[][];
	rowWidths: number[];
	rowHeights: number[];
	contentWidth: number;
	treeWidth: number;
	treeHeight: number;
	contentLeft: number;
	x: number;
	y: number;
};

export function fleetStackKey(parentKey: string, state: string): string {
	return JSON.stringify(["stack", parentKey, state]);
}

function createNode(axes: Axes, key: string, kind: LayoutNode["kind"], parent: LayoutNode | undefined, below = 0): LayoutNode {
	const height = kind === "stack" ? FLEET_STACK_HEIGHT : FLEET_CARD_HEIGHT;
	return {
		key,
		parent,
		kind,
		level: parent ? parent.level + 1 : 1,
		height,
		...axes.card(height, below),
		children: [],
		rows: [],
		rowWidths: [],
		rowHeights: [],
		contentWidth: 0,
		treeWidth: 0,
		treeHeight: 0,
		contentLeft: 0,
		x: 0,
		y: 0,
	};
}

const pileStateOf = (node: LayoutNode) => (node.children.length === 0 ? node.pileState : undefined);

function openTray(stack: LayoutNode, members: LayoutNode[]): LayoutNode["tray"] {
	const columns = Math.min(TRAY_COLUMNS, members.length);
	const lines = Math.ceil(members.length / columns);
	for (const member of members) {
		member.parent = stack;
		member.level = stack.level + 1;
	}
	return {
		members,
		columns,
		width: columns * members[0]!.across + (columns - 1) * TRAY_GAP + 2 * TRAY_PADDING,
		height: lines * members[0]!.deep + (lines - 1) * TRAY_GAP + 2 * TRAY_PADDING,
		x: 0,
		y: 0,
	};
}

function pileChildren(axes: Axes, parent: LayoutNode, openStacks: ReadonlySet<string>): LayoutNode[] {
	const membersByState = new Map<string, LayoutNode[]>();
	for (const child of parent.children) {
		const state = pileStateOf(child);
		if (state !== undefined) membersByState.set(state, [...(membersByState.get(state) ?? []), child]);
	}
	return parent.children.flatMap((child) => {
		const state = pileStateOf(child);
		const members = state === undefined ? [] : membersByState.get(state)!;
		if (state === undefined || members.length < FLEET_PILE_FROM) return [child];
		if (members[0] !== child) return [];
		const stack = createNode(axes, fleetStackKey(parent.key, state), "stack", parent);
		stack.pile = { state, memberKeys: members.map((member) => member.key), open: openStacks.has(stack.key) };
		if (stack.pile.open) stack.tray = openTray(stack, members);
		return [stack];
	});
}

function buildTrees(axes: Axes, items: readonly FleetCanvasItem[], { pile = true, openStacks = new Set() }: FleetCanvasOptions): LayoutNode[] {
	const nodes = new Map<string, LayoutNode>();
	const roots: LayoutNode[] = [];
	for (const item of items) {
		const parent = item.parentKey === undefined ? undefined : nodes.get(item.parentKey);
		const node = createNode(axes, item.key, "card", parent, item.below);
		node.pileState = item.pileState;
		nodes.set(item.key, node);
		(parent ? parent.children : roots).push(node);
	}
	if (pile) for (const node of nodes.values()) node.children = pileChildren(axes, node, openStacks);
	return roots;
}

const sum = (values: readonly number[]) => values.reduce((total, value) => total + value, 0);
const isRailed = (node: LayoutNode) => node.rows.length > 1;
const tallestTree = (line: readonly LayoutNode[]) => Math.max(...line.map((child) => child.treeHeight));
const traysOf = (line: readonly LayoutNode[]) => line.flatMap((child) => (child.tray ? [{ stack: child, tray: child.tray }] : []));
const corridorOf = (line: readonly LayoutNode[]) => (traysOf(line).length > 1 ? TRAY_CORRIDOR : 0);

function measure(axes: Axes, node: LayoutNode): void {
	node.children.forEach((child) => measure(axes, child));
	let row: LayoutNode[] = [];
	let rowWidth = 0;
	for (const child of node.children) {
		const widthWithChild = rowWidth + (row.length ? SIBLING_GAP : 0) + child.treeWidth;
		if (row.length && widthWithChild > axes.wrap) {
			node.rows.push(row);
			row = [child];
			rowWidth = child.treeWidth;
		} else {
			row.push(child);
			rowWidth = widthWithChild;
		}
	}
	if (row.length) node.rows.push(row);
	node.rowWidths = node.rows.map((line) => sum(line.map((child) => child.treeWidth)) + SIBLING_GAP * (line.length - 1));
	node.rowHeights = node.rows.map((line) => tallestTree(line) + sum(traysOf(line).map(({ tray }) => TRAY_DROP + tray.height)));
	const trayWidths = node.rows.flatMap((line) => traysOf(line).map(({ tray }) => tray.width + corridorOf(line)));
	node.contentWidth = Math.max(0, ...node.rowWidths, ...trayWidths) + (isRailed(node) ? RAIL_INSET : 0);
	node.treeWidth = Math.max(node.across, node.contentWidth);
	node.treeHeight = node.deep + node.trail + sum(node.rowHeights.map((height) => ROW_GAP + height));
}

function place(node: LayoutNode, left: number, top: number): void {
	node.x = left + (node.treeWidth - node.across) / 2;
	node.y = top;
	node.contentLeft = left + (node.treeWidth - node.contentWidth) / 2;
	let rowTop = top + node.deep + node.trail;
	node.rows.forEach((line, index) => {
		rowTop += ROW_GAP;
		let childLeft = isRailed(node) ? node.contentLeft + RAIL_INSET : left + (node.treeWidth - node.rowWidths[index]!) / 2;
		for (const child of line) {
			place(child, childLeft, rowTop);
			childLeft += child.treeWidth + SIBLING_GAP;
		}
		placeTrays(node, line, rowTop + tallestTree(line));
		rowTop += node.rowHeights[index]!;
	});
}

function placeTrays(parent: LayoutNode, line: readonly LayoutNode[], bottom: number): void {
	const spanLeft = parent.contentLeft + (isRailed(parent) ? RAIL_INSET : 0);
	const spanRight = parent.contentLeft + parent.contentWidth - corridorOf(line);
	const trays = traysOf(line);
	let top = bottom;
	for (const { stack, tray } of trays) {
		top += TRAY_DROP;
		const centred = stack.x + stack.port - tray.width / 2;
		tray.x = Math.max(spanLeft, Math.min(centred, spanRight - tray.width));
		tray.y = top;
		tray.members.forEach((member, index) => {
			member.x = tray.x + TRAY_PADDING + (index % tray.columns) * (member.across + TRAY_GAP);
			member.y = tray.y + TRAY_PADDING + Math.floor(index / tray.columns) * (member.deep + TRAY_GAP);
		});
		top += tray.height;
	}
	const corridorX = Math.max(0, ...trays.map(({ tray }) => tray.x + tray.width)) + TRAY_CORRIDOR / 2;
	for (const { tray } of trays.slice(1)) tray.detour = { busY: bottom + TRAY_DROP / 2, corridorX };
}

function pointOf(axes: Axes, x: number, y: number): string {
	const point = axes.turn(x, y);
	return `${point.x} ${point.y}`;
}

function dropInto(axes: Axes, fromX: number, busY: number, tip: { x: number; y: number }): string {
	const distance = tip.x - fromX;
	const end = `${axes.deeperCommand} ${tip.y}`;
	if (Math.abs(distance) < 1) return end;
	const radius = Math.min(CORNER, Math.abs(distance) / 2);
	const turn = Math.sign(distance) * radius;
	return `${axes.deeperCommand} ${busY - radius} Q ${pointOf(axes, fromX, busY)} ${pointOf(axes, fromX + turn, busY)} ${axes.acrossCommand} ${tip.x - turn} Q ${pointOf(axes, tip.x, busY)} ${pointOf(axes, tip.x, busY + radius)} ${end}`;
}

function alongRail(axes: Axes, fromX: number, firstBusY: number, railX: number): string {
	return `${axes.deeperCommand} ${firstBusY - CORNER} Q ${pointOf(axes, fromX, firstBusY)} ${pointOf(axes, fromX - CORNER, firstBusY)} ${axes.acrossCommand} ${railX + CORNER} Q ${pointOf(axes, railX, firstBusY)} ${pointOf(axes, railX, firstBusY + CORNER)}`;
}

function connect(axes: Axes, parent: LayoutNode, child: LayoutNode): FleetCanvasConnector {
	const fromX = parent.x + parent.port;
	const tip = { x: child.x + child.port, y: child.y - TIP_GAP };
	const firstBusY = parent.rows[0]![0]!.y - BUS_RISE;
	const busY = child.y - BUS_RISE;
	const railX = parent.contentLeft + RAIL_OFFSET;
	const route = busY === firstBusY ? dropInto(axes, fromX, busY, tip) : `${alongRail(axes, fromX, firstBusY, railX)} ${dropInto(axes, railX, busY, tip)}`;
	return { fromKey: parent.key, toKey: child.key, tip: axes.turn(tip.x, tip.y), path: `M ${pointOf(axes, fromX, parent.y + parent.deep)} ${route}` };
}

function connectTray(axes: Axes, stack: LayoutNode, tray: NonNullable<LayoutNode["tray"]>): FleetCanvasTray["connector"] {
	const fromX = stack.x + stack.port;
	const start = `M ${pointOf(axes, fromX, stack.y + stack.deep)}`;
	const turnY = tray.y - TRAY_DROP / 2;
	if (!tray.detour) {
		const tip = {
			x: Math.max(tray.x + TRAY_TIP_INSET, Math.min(fromX, tray.x + tray.width - TRAY_TIP_INSET)),
			y: tray.y - TIP_GAP,
		};
		return { tip: axes.turn(tip.x, tip.y), path: `${start} ${dropInto(axes, fromX, turnY, tip)}` };
	}
	const { busY, corridorX } = tray.detour;
	const tip = { x: tray.x + tray.width - TRAY_TIP_INSET, y: tray.y - TIP_GAP };
	const downCorridor = dropInto(axes, fromX, busY, { x: corridorX, y: turnY - CORNER });
	const intoTray = `Q ${pointOf(axes, corridorX, turnY)} ${pointOf(axes, corridorX - CORNER, turnY)} ${axes.acrossCommand} ${tip.x + CORNER} Q ${pointOf(axes, tip.x, turnY)} ${pointOf(axes, tip.x, turnY + CORNER)} ${axes.deeperCommand} ${tip.y}`;
	return { tip: axes.turn(tip.x, tip.y), path: `${start} ${downCorridor} ${intoTray}` };
}

function collect(axes: Axes, node: LayoutNode, layout: FleetCanvasLayout): void {
	layout.boxes.push({
		key: node.key,
		parentKey: node.parent?.key,
		kind: node.kind,
		level: node.level,
		...axes.turn(node.x, node.y),
		width: FLEET_CARD_WIDTH,
		height: node.height,
		...(node.pile ? { pile: node.pile } : {}),
	});
	if (node.tray) {
		const { x, y, width, height } = node.tray;
		const size = axes.turn(width, height);
		layout.trays.push({ stackKey: node.key, ...axes.turn(x, y), width: size.x, height: size.y, connector: connectTray(axes, node, node.tray) });
		for (const member of node.tray.members) collect(axes, member, layout);
	}
	for (const child of node.children) {
		layout.connectors.push(connect(axes, node, child));
		collect(axes, child, layout);
	}
}

export function layoutFleetCanvas(items: readonly FleetCanvasItem[], options: FleetCanvasOptions = {}): FleetCanvasLayout {
	const direction = options.direction ?? "down";
	const axes = AXES[direction];
	const trees = buildTrees(axes, items, options);
	trees.forEach((tree) => measure(axes, tree));
	const layout: FleetCanvasLayout = { boxes: [], connectors: [], trays: [], width: 0, height: 0 };
	const down = direction === "down";
	const widest = Math.max(0, ...trees.map((tree) => tree.treeWidth));
	// Trees sit under one another on screen either way, so they never read as deeper levels.
	let end = 0;
	for (const tree of trees) {
		const start = end ? end + TREE_GAP : 0;
		place(tree, down ? (widest - tree.treeWidth) / 2 : start, down ? start : 0);
		end = start + (down ? tree.treeHeight : tree.treeWidth);
		collect(axes, tree, layout);
	}
	const size = axes.turn(down ? widest : end, down ? end : Math.max(0, ...trees.map((tree) => tree.treeHeight)));
	layout.width = size.x;
	layout.height = size.y;
	return layout;
}
