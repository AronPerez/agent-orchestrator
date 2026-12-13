export const FLEET_CARD_WIDTH = 248;
export const FLEET_CARD_HEIGHT = 52;
export const FLEET_STACK_HEIGHT = 40;
export const FLEET_PILE_FROM = 5;

const SIBLING_GAP = 20;
const ROW_GAP = 44;
const TREE_GAP = 40;
const RAIL_INSET = 28;
const RAIL_OFFSET = 10;
const WRAP_WIDTH = 5 * (FLEET_CARD_WIDTH + SIBLING_GAP);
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

export type FleetCanvasOptions = { pile?: boolean; openStacks?: ReadonlySet<string> };

type LayoutNode = {
	key: string;
	parent?: LayoutNode;
	kind: "card" | "stack";
	level: number;
	height: number;
	below: number;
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

function createNode(key: string, kind: LayoutNode["kind"], parent: LayoutNode | undefined): LayoutNode {
	return {
		key,
		parent,
		kind,
		level: parent ? parent.level + 1 : 1,
		height: kind === "stack" ? FLEET_STACK_HEIGHT : FLEET_CARD_HEIGHT,
		below: 0,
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
		width: columns * FLEET_CARD_WIDTH + (columns - 1) * TRAY_GAP + 2 * TRAY_PADDING,
		height: lines * FLEET_CARD_HEIGHT + (lines - 1) * TRAY_GAP + 2 * TRAY_PADDING,
		x: 0,
		y: 0,
	};
}

function pileChildren(parent: LayoutNode, openStacks: ReadonlySet<string>): LayoutNode[] {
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
		const stack = createNode(fleetStackKey(parent.key, state), "stack", parent);
		stack.pile = { state, memberKeys: members.map((member) => member.key), open: openStacks.has(stack.key) };
		if (stack.pile.open) stack.tray = openTray(stack, members);
		return [stack];
	});
}

function buildTrees(items: readonly FleetCanvasItem[], { pile = true, openStacks = new Set() }: FleetCanvasOptions): LayoutNode[] {
	const nodes = new Map<string, LayoutNode>();
	const roots: LayoutNode[] = [];
	for (const item of items) {
		const parent = item.parentKey === undefined ? undefined : nodes.get(item.parentKey);
		const node = createNode(item.key, "card", parent);
		node.below = item.below ?? 0;
		node.pileState = item.pileState;
		nodes.set(item.key, node);
		(parent ? parent.children : roots).push(node);
	}
	if (pile) for (const node of nodes.values()) node.children = pileChildren(node, openStacks);
	return roots;
}

const sum = (values: readonly number[]) => values.reduce((total, value) => total + value, 0);
const isRailed = (node: LayoutNode) => node.rows.length > 1;
const tallestTree = (line: readonly LayoutNode[]) => Math.max(...line.map((child) => child.treeHeight));
const traysOf = (line: readonly LayoutNode[]) => line.flatMap((child) => (child.tray ? [{ stack: child, tray: child.tray }] : []));
const corridorOf = (line: readonly LayoutNode[]) => (traysOf(line).length > 1 ? TRAY_CORRIDOR : 0);

function measure(node: LayoutNode): void {
	node.children.forEach(measure);
	let row: LayoutNode[] = [];
	let rowWidth = 0;
	for (const child of node.children) {
		const widthWithChild = rowWidth + (row.length ? SIBLING_GAP : 0) + child.treeWidth;
		if (row.length && widthWithChild > WRAP_WIDTH) {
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
	node.treeWidth = Math.max(FLEET_CARD_WIDTH, node.contentWidth);
	node.treeHeight = node.height + node.below + sum(node.rowHeights.map((height) => ROW_GAP + height));
}

function place(node: LayoutNode, left: number, top: number): void {
	node.x = left + (node.treeWidth - FLEET_CARD_WIDTH) / 2;
	node.y = top;
	node.contentLeft = left + (node.treeWidth - node.contentWidth) / 2;
	let rowTop = top + node.height + node.below;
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
		const centred = stack.x + FLEET_CARD_WIDTH / 2 - tray.width / 2;
		tray.x = Math.max(spanLeft, Math.min(centred, spanRight - tray.width));
		tray.y = top;
		tray.members.forEach((member, index) => {
			member.x = tray.x + TRAY_PADDING + (index % tray.columns) * (FLEET_CARD_WIDTH + TRAY_GAP);
			member.y = tray.y + TRAY_PADDING + Math.floor(index / tray.columns) * (FLEET_CARD_HEIGHT + TRAY_GAP);
		});
		top += tray.height;
	}
	const corridorX = Math.max(0, ...trays.map(({ tray }) => tray.x + tray.width)) + TRAY_CORRIDOR / 2;
	for (const { tray } of trays.slice(1)) tray.detour = { busY: bottom + TRAY_DROP / 2, corridorX };
}

function dropInto(fromX: number, busY: number, tip: { x: number; y: number }): string {
	const distance = tip.x - fromX;
	if (Math.abs(distance) < 1) return `V ${tip.y}`;
	const radius = Math.min(CORNER, Math.abs(distance) / 2);
	const turn = Math.sign(distance) * radius;
	return `V ${busY - radius} Q ${fromX} ${busY} ${fromX + turn} ${busY} H ${tip.x - turn} Q ${tip.x} ${busY} ${tip.x} ${busY + radius} V ${tip.y}`;
}

function alongRail(fromX: number, firstBusY: number, railX: number): string {
	return `V ${firstBusY - CORNER} Q ${fromX} ${firstBusY} ${fromX - CORNER} ${firstBusY} H ${railX + CORNER} Q ${railX} ${firstBusY} ${railX} ${firstBusY + CORNER}`;
}

function connect(parent: LayoutNode, child: LayoutNode): FleetCanvasConnector {
	const fromX = parent.x + FLEET_CARD_WIDTH / 2;
	const tip = { x: child.x + FLEET_CARD_WIDTH / 2, y: child.y - TIP_GAP };
	const firstBusY = parent.rows[0]![0]!.y - BUS_RISE;
	const busY = child.y - BUS_RISE;
	const railX = parent.contentLeft + RAIL_OFFSET;
	const route = busY === firstBusY ? dropInto(fromX, busY, tip) : `${alongRail(fromX, firstBusY, railX)} ${dropInto(railX, busY, tip)}`;
	return { fromKey: parent.key, toKey: child.key, tip, path: `M ${fromX} ${parent.y + parent.height} ${route}` };
}

function connectTray(stack: LayoutNode, tray: NonNullable<LayoutNode["tray"]>): FleetCanvasTray["connector"] {
	const fromX = stack.x + FLEET_CARD_WIDTH / 2;
	const start = `M ${fromX} ${stack.y + stack.height}`;
	const turnY = tray.y - TRAY_DROP / 2;
	if (!tray.detour) {
		const tip = {
			x: Math.max(tray.x + TRAY_TIP_INSET, Math.min(fromX, tray.x + tray.width - TRAY_TIP_INSET)),
			y: tray.y - TIP_GAP,
		};
		return { tip, path: `${start} ${dropInto(fromX, turnY, tip)}` };
	}
	const { busY, corridorX } = tray.detour;
	const tip = { x: tray.x + tray.width - TRAY_TIP_INSET, y: tray.y - TIP_GAP };
	const downCorridor = dropInto(fromX, busY, { x: corridorX, y: turnY - CORNER });
	const intoTray = `Q ${corridorX} ${turnY} ${corridorX - CORNER} ${turnY} H ${tip.x + CORNER} Q ${tip.x} ${turnY} ${tip.x} ${turnY + CORNER} V ${tip.y}`;
	return { tip, path: `${start} ${downCorridor} ${intoTray}` };
}

function collect(node: LayoutNode, layout: FleetCanvasLayout): void {
	layout.boxes.push({
		key: node.key,
		parentKey: node.parent?.key,
		kind: node.kind,
		level: node.level,
		x: node.x,
		y: node.y,
		width: FLEET_CARD_WIDTH,
		height: node.height,
		...(node.pile ? { pile: node.pile } : {}),
	});
	if (node.tray) {
		const { x, y, width, height } = node.tray;
		layout.trays.push({ stackKey: node.key, x, y, width, height, connector: connectTray(node, node.tray) });
		for (const member of node.tray.members) collect(member, layout);
	}
	for (const child of node.children) {
		layout.connectors.push(connect(node, child));
		collect(child, layout);
	}
}

export function layoutFleetCanvas(items: readonly FleetCanvasItem[], options: FleetCanvasOptions = {}): FleetCanvasLayout {
	const trees = buildTrees(items, options);
	trees.forEach(measure);
	const width = Math.max(0, ...trees.map((tree) => tree.treeWidth));
	const layout: FleetCanvasLayout = { boxes: [], connectors: [], trays: [], width, height: 0 };
	for (const tree of trees) {
		place(tree, (layout.width - tree.treeWidth) / 2, layout.height ? layout.height + TREE_GAP : 0);
		layout.height = tree.y + tree.treeHeight;
		collect(tree, layout);
	}
	return layout;
}
