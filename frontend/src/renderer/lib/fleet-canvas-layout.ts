import type { Point, Positions } from "./fleet-positions";

export const FLEET_CARD_WIDTH = 248;
export const FLEET_CARD_HEIGHT = 52;
export const FLEET_STACK_HEIGHT = 40;
export const FLEET_PILE_FROM = 5;
// Captions, the smallest text on a card, are 12px, and DESIGN.md lets nothing a person reads go below 11px.
export const FLEET_READABLE_ZOOM = 11 / 12;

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
const CLEARANCE = 6;
const TEAM_GAP = 12;
const MIN_RUN = 16;

export type FleetCanvasItem = {
	key: string;
	parentKey?: string;
	// Unset for a card that must never pile: one that needs the person, or holds folded sessions.
	pileState?: string;
	/** Its machine has not answered yet, so what is known of it may be old and holds no place. */
	unread?: boolean;
	/** Still being set up, so it has not worked yet. Its first work counts as its arrival. */
	starting?: boolean;
	below?: number;
	/** A manager: top down, teams stand side by side with their workers two by two. */
	team?: boolean;
	/** Leads two sessions or more, whether or not they are folded away. */
	leadsSeveral?: boolean;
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
	below?: number;
	pile?: FleetCanvasPile;
};

export type FleetCanvasPile = { state: string; memberKeys: string[]; open: boolean };

export type FleetCanvasHeading = "down" | "right" | "up" | "left";

export type FleetCanvasConnector = {
	fromKey: string;
	toKey: string;
	path: string;
	tip: { x: number; y: number };
	heading: FleetCanvasHeading;
	/** Reaches its card from the rail at its left, as in a team set in one column. */
	intoSide?: boolean;
};

export type FleetCanvasTray = {
	stackKey: string;
	x: number;
	y: number;
	width: number;
	height: number;
	connector: FleetCanvasRoute;
};

/** What was drawn under each card, so that a changed status moves only the session that leaves a stack or goes back. */
export type FleetHeldStacks = ReadonlyMap<string, HeldTeam>;
type HeldTeam = {
	/** Cards and stacks, as they were first drawn. */
	order: readonly string[];
	/**
	 * The stacks each session has belonged to, in the order they joined; the last is the one it may be in now.
	 * None for a card that stood loose when its state changed: it stays loose.
	 */
	homes: ReadonlyMap<string, readonly string[]>;
	/** The most sessions each open tray has held since it was opened. It keeps that size, so one leaving moves no team. */
	trays: ReadonlyMap<string, number>;
};

type FleetCanvasRoute = Pick<FleetCanvasConnector, "path" | "tip" | "heading">;

export type FleetCanvasLayout = {
	boxes: FleetCanvasBox[];
	connectors: FleetCanvasConnector[];
	trays: FleetCanvasTray[];
	/** To hand to the next layout; the same object while nothing in it changed. */
	heldStacks: FleetHeldStacks;
	origin?: Point;
	width: number;
	height: number;
};

export type FleetCanvasDirection = "down" | "right";

export type FleetCanvasOptions = {
	pile?: boolean;
	openStacks?: ReadonlySet<string>;
	heldStacks?: FleetHeldStacks;
	direction?: FleetCanvasDirection;
	positions?: Positions;
	/** The width there is for the drawing at 100%. Unset while it is not known. */
	room?: number;
};

// Everything is worked out as if drawn top down (x across siblings, y down the levels); `turn` writes it for the direction.
type Axes = {
	direction: FleetCanvasDirection;
	turn: (x: number, y: number) => { x: number; y: number };
	deeperCommand: "V" | "H";
	acrossCommand: "H" | "V";
	wrap: number;
	card: (height: number, below: number) => Pick<LayoutNode, "across" | "deep" | "trail" | "port">;
};

const AXES: Record<FleetCanvasDirection, Axes> = {
	down: {
		direction: "down",
		turn: (x, y) => ({ x, y }),
		deeperCommand: "V",
		acrossCommand: "H",
		wrap: WRAP_CARDS * (FLEET_CARD_WIDTH + SIBLING_GAP),
		card: (height, below) => ({ across: FLEET_CARD_WIDTH, deep: height, trail: below, port: FLEET_CARD_WIDTH / 2 }),
	},
	right: {
		direction: "right",
		turn: (x, y) => ({ x: y, y: x }),
		deeperCommand: "H",
		acrossCommand: "V",
		wrap: WRAP_CARDS * (FLEET_CARD_HEIGHT + SIBLING_GAP),
		card: (height, below) => ({ across: height + below, deep: FLEET_CARD_WIDTH, trail: 0, port: height / 2 }),
	},
};

/** How the children of one card are set in rows, and where the rail that feeds the later rows runs. */
type Rows = { wrap: number; gap: number; rowGap: number; inset: number; rail: number; column?: boolean; steady?: boolean; straight?: boolean };

const TEAM_PAIRS: Rows = { wrap: 2 * FLEET_CARD_WIDTH + TEAM_GAP, gap: TEAM_GAP, rowGap: 28, inset: 20, rail: 8 };
// A stack is one card however many are in it. Its team keeps the room for two columns and the rail, and fills it from
// the left, so a worker that leaves the stack moves no other team.
const STACK_PAIRS: Rows = { ...TEAM_PAIRS, steady: true };
// One worker to a row, each reached from the rail at its side.
const TEAM_COLUMN: Rows = { wrap: 0, gap: TEAM_GAP, rowGap: TEAM_GAP, inset: 24, rail: 8, column: true };
// What every card outside the teams feeds its rows from where the usual room for a rail would cut a team off.
const SLIM_STRIP = { inset: 12, rail: 4 };
const ONE_TEAM = TEAM_PAIRS.inset + TEAM_PAIRS.wrap;
const TWO_TEAMS = 2 * ONE_TEAM + TEAM_GAP;

type LayoutNode = {
	key: string;
	parent?: LayoutNode;
	kind: "card" | "stack";
	level: number;
	height: number;
	below: number;
	across: number;
	deep: number;
	trail: number;
	port: number;
	pileState?: string;
	/** Put somewhere by the person. */
	placed?: boolean;
	unread?: boolean;
	starting?: boolean;
	team?: boolean;
	leadsSeveral?: boolean;
	setIn: Rows;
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

export const isFleetStackKey = (key: string): boolean => key.startsWith('["stack",');

function createNode(axes: Axes, key: string, kind: LayoutNode["kind"], parent: LayoutNode | undefined, below = 0): LayoutNode {
	const height = kind === "stack" ? FLEET_STACK_HEIGHT : FLEET_CARD_HEIGHT;
	return {
		key,
		parent,
		kind,
		level: parent ? parent.level + 1 : 1,
		height,
		below,
		...axes.card(height, below),
		setIn: { wrap: axes.wrap, gap: SIBLING_GAP, rowGap: ROW_GAP, inset: RAIL_INSET, rail: RAIL_OFFSET },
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

function openTray(stack: LayoutNode, members: LayoutNode[], size: number): LayoutNode["tray"] {
	const columns = Math.min(TRAY_COLUMNS, size);
	const lines = Math.ceil(size / columns);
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

function createStack(axes: Axes, parent: LayoutNode, stackKey: string, members: LayoutNode[], traySize?: number): LayoutNode {
	const stack = createNode(axes, stackKey, "stack", parent);
	stack.pile = { state: members[0]!.pileState!, memberKeys: members.map((member) => member.key), open: traySize !== undefined };
	if (traySize !== undefined) stack.tray = openTray(stack, members, traySize);
	return stack;
}

/** The stack for a session's state, whether or not it is drawn. */
const ownStackKey = (parent: LayoutNode, child: LayoutNode): string | undefined => {
	const state = pileStateOf(child);
	return state === undefined ? undefined : fleetStackKey(parent.key, state);
};

/**
 * What stood under a card before, and then what is new. A stack keeps its place whichever of its sessions leave it,
 * and a session that left stands at the end, as a new one does, until it goes back in.
 */
function holdOrder(parent: LayoutNode, units: ReadonlyMap<string, LayoutNode>, { order, homes }: HeldTeam): string[] {
	const childrenByKey = new Map(parent.children.map((child) => [child.key, child]));
	const placed = order.flatMap((key) => {
		const child = childrenByKey.get(key);
		if (child && !units.has(key)) {
			const stackKey = ownStackKey(parent, child)!;
			return order.includes(stackKey) ? [] : [stackKey];
		}
		if (!isFleetStackKey(key) || units.has(key)) return [key];
		const spread = parent.children.filter((candidate) => homes.get(candidate.key)?.at(-1) === key && ownStackKey(parent, candidate) === key);
		return spread.length ? spread.map((candidate) => candidate.key) : [key];
	});
	return [...new Set([...placed, ...units.keys()])];
}

const sameTeam = (one: HeldTeam, other: HeldTeam) =>
	JSON.stringify([one.order, [...one.homes], [...one.trays]]) === JSON.stringify([other.order, [...other.homes], [...other.trays]]);

const NO_TEAM: HeldTeam = { order: [], homes: new Map(), trays: new Map() };

/** Belongs to no stack yet. One that was given its place before keeps it, also when its start is tried again. */
const isArriving = (child: LayoutNode, held: HeldTeam) => Boolean(child.starting) && !held.homes.has(child.key);

/**
 * Which stack each session under a card may be in, and the sessions of each stack that is drawn. A card in view is never
 * taken into another stack; a session inside a closed one is not in view, so it goes to the stack of its new state.
 */
function sortIntoStacks(parent: LayoutNode, held: HeldTeam, openStacks: ReadonlySet<string>) {
	const childrenByKey = new Map(parent.children.map((child) => [child.key, child]));
	const drawnStacks = new Set<string>();
	for (const key of childrenByKey.keys()) {
		const home = held.homes.get(key)?.at(-1);
		if (home && held.order.includes(home) && !held.order.includes(key)) drawnStacks.add(home);
	}
	const homes = new Map(held.homes);
	for (const child of parent.children) {
		const stackKey = ownStackKey(parent, child);
		const stacks = homes.get(child.key);
		if (!stacks) {
			homes.set(child.key, stackKey ? [stackKey] : []);
			continue;
		}
		const home = stacks.at(-1);
		const isInClosedStack = home !== undefined && drawnStacks.has(home) && !openStacks.has(home) && !held.order.includes(child.key);
		if (!isInClosedStack || !stackKey || stackKey === home || !drawnStacks.has(stackKey)) continue;
		// Set anew, so that it comes last in the other stack's tray.
		homes.delete(child.key);
		homes.set(child.key, [...stacks.filter((left) => left !== stackKey), stackKey]);
	}
	const membersByStack = new Map<string, LayoutNode[]>();
	// A stack someone left stays drawn below five, or the first to leave would spread the others.
	const leftStacks = new Set<string>();
	for (const [key, stacks] of homes) {
		const child = childrenByKey.get(key);
		if (!child) continue;
		const home = stacks.at(-1);
		// A card moved by hand is in no stack, but one it left still stands.
		const isMember = !child.placed && home !== undefined && home === ownStackKey(parent, child);
		if (isMember) membersByStack.set(home, [...(membersByStack.get(home) ?? []), child]);
		const left = isMember ? stacks.slice(0, -1) : stacks;
		left.filter((stackKey) => held.order.includes(stackKey)).forEach((stackKey) => leftStacks.add(stackKey));
	}
	for (const [stackKey, members] of membersByStack) {
		// One still arriving forms no stack: it would gather the others, and spread them again when it starts to work.
		const settled = members.filter((member) => !isArriving(member, held));
		if (settled.length < FLEET_PILE_FROM && !leftStacks.has(stackKey)) membersByStack.delete(stackKey);
	}
	return { homes, membersByStack };
}

/** Draws the stacks under a card, and returns what to hold for the next layout. */
function pileChildren(axes: Axes, parent: LayoutNode, openStacks: ReadonlySet<string>, held: HeldTeam): HeldTeam {
	const { homes, membersByStack } = sortIntoStacks(parent, held, openStacks);
	const trays = new Map<string, number>();
	for (const [stackKey, members] of membersByStack) {
		if (openStacks.has(stackKey)) trays.set(stackKey, Math.max(members.length, held.trays.get(stackKey) ?? 0));
	}
	const units = new Map<string, LayoutNode>();
	for (const child of parent.children) {
		const stackKey = ownStackKey(parent, child) ?? "";
		const members = membersByStack.get(stackKey);
		if (!members?.includes(child)) units.set(child.key, child);
		else if (!units.has(stackKey)) units.set(stackKey, createStack(axes, parent, stackKey, members, trays.get(stackKey)));
	}
	const order = holdOrder(parent, units, { ...held, homes });
	for (const child of parent.children) {
		const home = homes.get(child.key)?.at(-1);
		if (isArriving(child, held)) homes.delete(child.key);
		else if (home && home !== ownStackKey(parent, child) && !order.includes(home)) homes.set(child.key, []);
	}
	const isUnread = parent.children.some((child) => child.unread);
	parent.children = order.flatMap((key) => units.get(key) ?? []);
	const next = { order, homes, trays };
	return isUnread || sameTeam(held, next) ? held : next;
}

function buildTrees(axes: Axes, items: readonly FleetCanvasItem[], { pile = true, openStacks = new Set(), heldStacks = new Map(), positions }: FleetCanvasOptions): { trees: LayoutNode[]; heldStacks: FleetHeldStacks } {
	const nodes = new Map<string, LayoutNode>();
	const roots: LayoutNode[] = [];
	for (const item of items) {
		const parent = item.parentKey === undefined ? undefined : nodes.get(item.parentKey);
		const node = createNode(axes, item.key, "card", parent, item.below);
		node.placed = positions?.has(item.key);
		node.pileState = item.pileState;
		node.unread = item.unread;
		node.starting = item.starting;
		node.team = item.team;
		node.leadsSeveral = item.leadsSeveral;
		nodes.set(item.key, node);
		(parent ? parent.children : roots).push(node);
	}
	let nextHeld = heldStacks;
	if (pile) for (const node of nodes.values()) {
		const held = heldStacks.get(node.key) ?? NO_TEAM;
		const team = pileChildren(axes, node, openStacks, held);
		if (team !== held) nextHeld = new Map(nextHeld).set(node.key, team);
	}
	return { trees: roots, heldStacks: nextHeld };
}

const sum = (values: readonly number[]) => values.reduce((total, value) => total + value, 0);
const isRailed = (node: LayoutNode) => node.rows.length > 1 || (node.setIn.column === true && node.rows.length > 0);
/** The room the rail takes on the left of a card's rows. */
const insetOf = (node: LayoutNode) => (isRailed(node) || node.setIn.steady ? node.setIn.inset : 0);
const busRise = (parent: LayoutNode, line: readonly LayoutNode[]) => (line === parent.rows[0] ? BUS_RISE : parent.setIn.rowGap / 2);
const holdsTeam = (node: LayoutNode): boolean => node.team === true || node.children.some(holdsTeam);
const teamsUnder = (node: LayoutNode) => node.children.filter((child) => child.team).length;
/** Workers with one helper each do not make their manager one of these, and its own workers change nothing about it. */
const leadsManagers = (node: LayoutNode) => node.children.filter((child) => child.leadsSeveral).length > 1;

/** Teams stand side by side as far as the room goes. A folded team still counts, so closing one never resets the others. */
function measureTeams(axes: Axes, trees: readonly LayoutNode[], room?: number): void {
	// Teams under a manager of managers are fitted by themselves, at its level, so a new one there changes no other team.
	const above = new Map<LayoutNode, number | undefined>();
	const teams: { node: LayoutNode; nested: boolean; under?: number }[] = [];
	const others: LayoutNode[] = [];
	let levels = 0;
	const visit = (node: LayoutNode, level: number, nested: boolean, under?: number) => {
		const isTeam = nested || (node.team === true && !leadsManagers(node));
		const within = node.team && !isTeam ? level : under;
		if (isTeam) teams.push({ node, nested, under });
		else if (node.children.some(holdsTeam)) {
			above.set(node, within);
			if (within === undefined) levels = Math.max(levels, level);
		} else others.push(node);
		node.children.forEach((child) => visit(child, level + 1, isTeam, within));
	};
	trees.forEach((tree) => visit(tree, 1, false));
	// Under one card: a manager alone there needs no room for a second one, whatever else its lead has started.
	const isBeside = [...above].some(([node, under]) => under === undefined && teamsUnder(node) > 1);
	// The strip of every level counts from the start, so a card that starts a second row on one changes no team's columns.
	const fit = (under?: number) => {
		const needed = isBeside || under ? TWO_TEAMS : ONE_TEAM;
		const strips = under ?? levels;
		const pairsFit = room === undefined || (needed + strips * SLIM_STRIP.inset) * FLEET_READABLE_ZOOM <= room;
		return { pairsFit, wrap: room && (pairsFit ? Math.max(needed, room - strips * RAIL_INSET) : room - strips * SLIM_STRIP.inset) };
	};
	for (const { node, nested, under } of teams) {
		const pairs = !nested && node.children.some((child) => child.pile) ? STACK_PAIRS : TEAM_PAIRS;
		node.setIn = (nested ? node.children.length === 1 : fit(under).pairsFit) ? pairs : TEAM_COLUMN;
	}
	for (const [node, under] of above) {
		const { gap, inset, rail } = teamsUnder(node) ? TEAM_PAIRS : node.setIn;
		node.setIn = { ...node.setIn, wrap: fit(under).wrap ?? node.setIn.wrap, gap, inset, rail, straight: !node.team };
	}
	// Next to teams, no other card's rows are wider than theirs either.
	const { wrap } = fit();
	if (teams.length && wrap) for (const { setIn } of others) setIn.wrap = Math.min(setIn.wrap, wrap);
	trees.forEach((tree) => measure(axes, tree));
	if (!teams.length || !room) return;
	const widthOf = (node: LayoutNode): number =>
		insetOf(node) + (above.has(node) ? Math.max(node.setIn.wrap, ...node.children.map(widthOf)) : Math.max(0, ...node.rowWidths));
	const cutsATeam = Math.max(...trees.map(widthOf)) * FLEET_READABLE_ZOOM > room;
	if (!cutsATeam) return;
	for (const node of [...above.keys(), ...others]) node.setIn = { ...node.setIn, ...SLIM_STRIP };
	trees.forEach((tree) => measure(axes, tree));
}
const tallestTree = (line: readonly LayoutNode[]) => Math.max(...line.map((child) => child.treeHeight));
const traysOf = (line: readonly LayoutNode[]) => line.flatMap((child) => (child.tray ? [{ stack: child, tray: child.tray }] : []));
const corridorOf = (line: readonly LayoutNode[]) => (traysOf(line).length > 1 ? TRAY_CORRIDOR : 0);

function measure(axes: Axes, node: LayoutNode): void {
	node.children.forEach((child) => measure(axes, child));
	node.rows = [];
	let row: LayoutNode[] = [];
	let rowWidth = 0;
	const { wrap, gap, rowGap, steady } = node.setIn;
	for (const child of node.children) {
		const widthWithChild = rowWidth + (row.length ? gap : 0) + child.treeWidth;
		if (row.length && widthWithChild > wrap) {
			node.rows.push(row);
			row = [child];
			rowWidth = child.treeWidth;
		} else {
			row.push(child);
			rowWidth = widthWithChild;
		}
	}
	if (row.length) node.rows.push(row);
	node.rowWidths = node.rows.map((line) => sum(line.map((child) => child.treeWidth)) + gap * (line.length - 1));
	node.rowHeights = node.rows.map((line) => tallestTree(line) + sum(traysOf(line).map(({ tray }) => TRAY_DROP + tray.height)));
	const trayWidths = node.rows.flatMap((line) => traysOf(line).map(({ tray }) => tray.width + corridorOf(line)));
	node.contentWidth = Math.max(steady ? wrap : 0, ...node.rowWidths, ...trayWidths) + insetOf(node);
	node.treeWidth = Math.max(node.across, node.contentWidth);
	node.treeHeight = node.deep + node.trail + sum(node.rowHeights.map((height, index) => (index ? rowGap : ROW_GAP) + height));
}

function place(node: LayoutNode, left: number, top: number): void {
	const { column, gap, rowGap, straight } = node.setIn;
	node.x = column ? left : left + (node.treeWidth - node.across) / 2;
	node.y = top;
	node.contentLeft = left + (node.treeWidth - node.contentWidth) / 2;
	let rowTop = top + node.deep + node.trail;
	node.rows.forEach((line, index) => {
		rowTop += index ? rowGap : ROW_GAP;
		let childLeft = insetOf(node) ? node.contentLeft + insetOf(node) : left + (node.treeWidth - node.rowWidths[index]!) / 2;
		for (const child of line) {
			place(child, childLeft, rowTop);
			childLeft += child.treeWidth + gap;
		}
		placeTrays(node, line, rowTop + tallestTree(line));
		rowTop += node.rowHeights[index]!;
	});
	// The computer, the project and the lead over the same teams stand in one line.
	const [only, second] = node.rows[0] ?? [];
	if (straight && only && !second && holdsTeam(only)) node.x = only.x + (only.across - node.across) / 2;
}

function placeTrays(parent: LayoutNode, line: readonly LayoutNode[], bottom: number): void {
	const spanLeft = parent.contentLeft + insetOf(parent);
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
	const start = `M ${pointOf(axes, fromX, parent.y + parent.deep)}`;
	const firstBusY = parent.rows[0]![0]!.y - BUS_RISE;
	const railX = parent.contentLeft + parent.setIn.rail;
	if (parent.setIn.column) {
		const tip = { x: child.x - TIP_GAP, y: child.y + child.deep / 2 };
		const intoSide = `V ${tip.y - CORNER} Q ${railX} ${tip.y} ${railX + CORNER} ${tip.y} H ${tip.x}`;
		return { fromKey: parent.key, toKey: child.key, heading: "right", intoSide: true, tip, path: `${start} ${alongRail(axes, fromX, firstBusY, railX)} ${intoSide}` };
	}
	const tip = { x: child.x + child.port, y: child.y - TIP_GAP };
	const busY = child.y - busRise(parent, parent.rows.find((line) => line.includes(child))!);
	const route = busY === firstBusY ? dropInto(axes, fromX, busY, tip) : `${alongRail(axes, fromX, firstBusY, railX)} ${dropInto(axes, railX, busY, tip)}`;
	return { fromKey: parent.key, toKey: child.key, heading: axes.direction, tip: axes.turn(tip.x, tip.y), path: `${start} ${route}` };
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
		return { heading: axes.direction, tip: axes.turn(tip.x, tip.y), path: `${start} ${dropInto(axes, fromX, turnY, tip)}` };
	}
	const { busY, corridorX } = tray.detour;
	const tip = { x: tray.x + tray.width - TRAY_TIP_INSET, y: tray.y - TIP_GAP };
	const downCorridor = dropInto(axes, fromX, busY, { x: corridorX, y: turnY - CORNER });
	const intoTray = `Q ${pointOf(axes, corridorX, turnY)} ${pointOf(axes, corridorX - CORNER, turnY)} ${axes.acrossCommand} ${tip.x + CORNER} Q ${pointOf(axes, tip.x, turnY)} ${pointOf(axes, tip.x, turnY + CORNER)} ${axes.deeperCommand} ${tip.y}`;
	return { heading: axes.direction, tip: axes.turn(tip.x, tip.y), path: `${start} ${downCorridor} ${intoTray}` };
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
		...(node.below ? { below: node.below } : {}),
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

type Area = Pick<FleetCanvasBox, "x" | "y" | "width" | "height" | "below">;

const bottomOf = ({ y, height, below = 0 }: Area) => y + height + below;

export const fleetCanvasClash = (a: Area, b: Area, gap = CLEARANCE): boolean =>
	a.x < b.x + b.width + gap && b.x < a.x + a.width + gap && a.y < bottomOf(b) + gap && b.y < bottomOf(a) + gap;

function roundedPath(points: readonly Point[]): string {
	const bends = points.filter((point, index) => {
		const [before, after] = [points[index - 1], points[index + 1]];
		return !before || !after || !((before.x === point.x && point.x === after.x) || (before.y === point.y && point.y === after.y));
	});
	const lineTo = (from: Point, to: Point) => from.x === to.x ? `V ${to.y}` : `H ${to.x}`;
	const lengthOf = (from: Point, to: Point) => Math.abs(to.x - from.x) + Math.abs(to.y - from.y);
	const towards = (from: Point, to: Point, distance: number): Point => ({
		x: from.x + Math.sign(to.x - from.x) * distance,
		y: from.y + Math.sign(to.y - from.y) * distance,
	});
	const parts = bends.slice(1).map((point, index) => {
		const [before, after] = [bends[index]!, bends[index + 2]];
		if (!after) return lineTo(before, point);
		const radius = Math.min(CORNER, lengthOf(before, point) / 2, lengthOf(point, after) / 2);
		const [enter, leave] = [towards(point, before, radius), towards(point, after, radius)];
		return `${lineTo(before, enter)} Q ${point.x} ${point.y} ${leave.x} ${leave.y}`;
	});
	return [`M ${bends[0]!.x} ${bends[0]!.y}`, ...parts].join(" ");
}

/** Down past the cards above and into the card's left side; nothing when there is no clear way to it from there. */
function routeIntoSide(from: Area, to: Area, others: readonly Area[]): FleetCanvasRoute | undefined {
	const start = { x: from.x + from.width / 2, y: from.y + from.height };
	const busY = start.y + BUS_RISE;
	const tip = { x: to.x - TIP_GAP, y: to.y + to.height / 2 };
	if (to.y < busY) return;
	const railX = clearOf(others.filter((area) => area.y < tip.y && bottomOf(area) > busY), to.x - (TEAM_COLUMN.inset - TEAM_COLUMN.rail));
	const isBlocked = others.some((area) => area.x < tip.x && area.x + area.width > railX && area.y < tip.y && bottomOf(area) > tip.y);
	if (isBlocked) return;
	return { heading: "right", tip, path: roundedPath([start, { x: start.x, y: busY }, { x: railX, y: busY }, { x: railX, y: tip.y }, tip]) };
}

/** The nearest place to the left where a line along the levels passes every card in its way. */
function clearOf(inWay: readonly Area[], across: number): number {
	let channel = across;
	for (let blocker; (blocker = inWay.find((area) => area.x < channel && channel < area.x + area.width)); ) channel = blocker.x - SIBLING_GAP / 2;
	return channel;
}

function route(from: Area, to: Area, direction: FleetCanvasDirection, others: readonly Area[], tipInset?: number): FleetCanvasRoute {
	const down = Math.max(to.y - from.y - from.height, from.y - to.y - to.height);
	const across = Math.max(to.x - from.x - from.width, from.x - to.x - to.width);
	const [run, otherRun] = direction === "down" ? [down, across] : [across, down];
	const keepsDirection = run >= MIN_RUN || run >= otherRun;
	const vertical = keepsDirection === (direction === "down");
	const { turn } = AXES[vertical ? "down" : "right"];
	const turned = (area: Area) => ({
		...turn(area.x, area.y),
		width: vertical ? area.width : bottomOf(area) - area.y,
		height: vertical ? bottomOf(area) - area.y : area.width,
	});
	const [source, target] = [turned({ ...from, below: 0 }), turned({ ...to, below: 0 })];
	const ahead = target.y >= source.y;
	const sign = ahead ? 1 : -1;
	const start = { x: source.x + source.width / 2, y: ahead ? source.y + source.height : source.y };
	const tip = {
		x: tipInset === undefined ? target.x + target.width / 2 : Math.max(target.x + tipInset, Math.min(start.x, target.x + target.width - tipInset)),
		y: ahead ? target.y - TIP_GAP : target.y + target.height + TIP_GAP,
	};
	const firstBus = start.y + sign * Math.min(BUS_RISE, Math.abs(tip.y - start.y) / 2);
	const lastBus = tip.y - sign * (BUS_RISE - TIP_GAP);
	const [top, bottom] = [Math.min(firstBus, tip.y), Math.max(firstBus, tip.y)];
	const inWay = others.map(turned).filter((area) => area.y < bottom && area.y + area.height > top);
	const channel = clearOf(inWay, tip.x);
	const straight = channel === tip.x || (lastBus - firstBus) * sign <= 0;
	const points = [
		start,
		{ x: start.x, y: firstBus },
		...(straight ? [] : [{ x: channel, y: firstBus }, { x: channel, y: lastBus }]),
		{ x: tip.x, y: straight ? firstBus : lastBus },
		tip,
	];
	const heading = vertical ? (ahead ? "down" : "up") : ahead ? "right" : "left";
	return { heading, tip: turn(tip.x, tip.y), path: roundedPath(points.map((point) => turn(point.x, point.y))) };
}

function reroute(connector: FleetCanvasConnector, from: Area, to: Area, direction: FleetCanvasDirection, others: readonly Area[]): FleetCanvasConnector {
	return { ...connector, ...((connector.intoSide && routeIntoSide(from, to, others)) || route(from, to, direction, others)) };
}

function measured(layout: Omit<FleetCanvasLayout, "origin" | "width" | "height">): FleetCanvasLayout {
	const areas: Area[] = [...layout.boxes, ...layout.trays];
	const origin = { x: Math.min(...areas.map((area) => area.x)), y: Math.min(...areas.map((area) => area.y)) };
	return {
		...layout,
		origin,
		width: Math.max(...areas.map((area) => area.x + area.width)) - origin.x,
		height: Math.max(...areas.map(bottomOf)) - origin.y,
	};
}

function placedDirection(items: readonly FleetCanvasItem[], positions: Positions): FleetCanvasDirection {
	let lean = 0;
	for (const { key, parentKey } of items) {
		const [from, to] = [positions.get(parentKey ?? ""), positions.get(key)];
		if (!from || !to) continue;
		if (to.x >= from.x + FLEET_CARD_WIDTH) lean += 1;
		if (to.y >= from.y + FLEET_CARD_HEIGHT) lean -= 1;
	}
	return lean > 0 ? "right" : "down";
}

function arrange(automatic: FleetCanvasLayout, positions: Positions, direction: FleetCanvasDirection): FleetCanvasLayout {
	const drawn = new Map(automatic.boxes.map((box) => [box.key, box]));
	const placed = new Map<string, FleetCanvasBox>();
	const trays = new Map<string, FleetCanvasTray>();
	const taken: Area[] = [];
	const settle = (box: FleetCanvasBox) => {
		placed.set(box.key, box);
		taken.push(box);
	};
	const clear = <Placed extends Area>(area: Placed): Placed => {
		let settled = area;
		for (let blocker; (blocker = taken.find((other) => fleetCanvasClash(settled, other))); ) {
			settled = { ...settled, y: bottomOf(blocker) + (direction === "down" ? ROW_GAP : SIBLING_GAP) };
		}
		return settled;
	};
	const withParent = <Placed extends Area>(area: Placed, parentKey?: string): Placed => {
		const [from, to] = [drawn.get(parentKey ?? ""), placed.get(parentKey ?? "")];
		return from && to ? { ...area, x: area.x + to.x - from.x, y: area.y + to.y - from.y } : area;
	};
	for (const [key, point] of [...positions].reverse()) {
		const box = drawn.get(key);
		if (box && !taken.some((other) => fleetCanvasClash({ ...box, ...point, below: 0 }, { ...other, below: 0 }, 0))) settle({ ...box, ...point });
	}
	for (const box of automatic.boxes) {
		const tray = box.parentKey === undefined ? undefined : trays.get(box.parentKey);
		if (tray) {
			const from = automatic.trays.find(({ stackKey }) => stackKey === tray.stackKey)!;
			placed.set(box.key, { ...box, x: box.x + tray.x - from.x, y: box.y + tray.y - from.y });
			continue;
		}
		if (!placed.has(box.key)) settle(clear({ ...withParent(box, box.parentKey), ...positions.get(box.key) }));
		const open = automatic.trays.find(({ stackKey }) => stackKey === box.key);
		if (!open) continue;
		const settled = clear(withParent(open, box.key));
		trays.set(box.key, settled);
		taken.push(settled);
	}
	const othersOf = (from: Area, to: Area) => taken.filter((area) => area !== from && area !== to);
	return measured({
		heldStacks: automatic.heldStacks,
		boxes: automatic.boxes.map((box) => placed.get(box.key)!),
		connectors: automatic.connectors.map((connector) => {
			const [from, to] = [placed.get(connector.fromKey)!, placed.get(connector.toKey)!];
			return reroute(connector, from, to, direction, othersOf(from, to));
		}),
		trays: [...trays.values()].map((tray) => {
			const stack = placed.get(tray.stackKey)!;
			return { ...tray, connector: route(stack, tray, direction, othersOf(stack, tray), TRAY_TIP_INSET) };
		}),
	});
}

export function fleetCanvasFootprints(layout: FleetCanvasLayout): FleetCanvasBox[] {
	return [
		...layout.boxes,
		...layout.trays.map(({ stackKey, x, y, width, height }): FleetCanvasBox => ({ key: `tray:${stackKey}`, parentKey: stackKey, kind: "stack", level: 0, x, y, width, height })),
	];
}

export function moveFleetCanvasBox(layout: FleetCanvasLayout, key: string, to: Point): FleetCanvasLayout {
	const boxes = layout.boxes.map((box) => box.key === key ? { ...box, ...to } : box);
	const byKey = new Map(boxes.map((box) => [box.key, box]));
	return measured({
		heldStacks: layout.heldStacks,
		boxes,
		trays: layout.trays,
		connectors: layout.connectors.map((connector) => {
			if (connector.fromKey !== key && connector.toKey !== key) return connector;
			const [from, to] = [byKey.get(connector.fromKey)!, byKey.get(connector.toKey)!];
			const direction = connector.intoSide || connector.heading === "down" || connector.heading === "up" ? "down" : "right";
			return reroute(connector, from, to, direction, boxes.filter((box) => box !== from && box !== to));
		}),
	});
}

export function layoutFleetCanvas(items: readonly FleetCanvasItem[], options: FleetCanvasOptions = {}): FleetCanvasLayout {
	const positions = options.positions?.size ? options.positions : undefined;
	const direction = options.direction ?? (positions ? placedDirection(items, positions) : "down");
	const axes = AXES[direction];
	const { trees, heldStacks } = buildTrees(axes, items, options);
	if (direction === "down") measureTeams(axes, trees, options.room);
	else trees.forEach((tree) => measure(axes, tree));
	const layout: FleetCanvasLayout = { boxes: [], connectors: [], trays: [], heldStacks, width: 0, height: 0 };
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
	return positions && layout.boxes.length ? arrange(layout, positions, direction) : layout;
}
