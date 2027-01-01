import { pointer, select } from "d3-selection";
import { zoom, zoomIdentity, zoomTransform, type ZoomBehavior } from "d3-zoom";
import { Fragment, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type MouseEvent as ReactMouseEvent, type PointerEvent, type ReactNode, type Ref, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronRight, Maximize2, Minus, Plus } from "@/components/app-icons";
import { fleetCanvasFootprints, FLEET_READABLE_ZOOM, layoutFleetCanvas, moveFleetCanvasBox, type FleetCanvasBox, type FleetCanvasConnector, type FleetCanvasDirection, type FleetCanvasHeading, type FleetHeldStacks } from "../lib/fleet-canvas-layout";
import { moveCard, type Point, type Positions } from "../lib/fleet-positions";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";

export type FleetCanvasCard = {
	key: string;
	parentKey?: string;
	label: string;
	title: string;
	caption: readonly string[];
	/** Why the card's own machine may be out of date. */
	warning?: string;
	alert?: string;
	icon: ReactNode;
	iconClassName?: string;
	muted?: boolean;
	/** Has a part in what the page shows right now: its edge is blue. */
	marked?: boolean;
	session: boolean;
	expanded?: boolean;
	foldLabel?: string;
	counts?: ReactNode;
	countLines?: number;
	pileState?: string;
	/** Its machine has not answered yet, so its place is not held. */
	unread?: boolean;
	/** Still being set up, so it has not worked yet. */
	starting?: boolean;
	/** A manager, whose workers stand together beside the other teams. */
	team?: boolean;
	/** A manager of managers, drawn above their teams. */
	leadsManagers?: boolean;
};

export type FleetCanvasHandle = {
	revealCard: (key: string) => void;
	/** `closing`: the details are about to give their room back, so the map waits for that before it moves. */
	focusCard: (key: string, closing?: boolean) => void;
	/**
	 * Hands focus back to the view without moving it, after a menu or field closes.
	 * A view redrawn meanwhile goes to the first of `kept` it draws: a worker, then what it is under.
	 */
	focusTabStop: (kept?: readonly string[]) => void;
};

export type FleetMapHandle = FleetCanvasHandle & {
	/** After the map chose a new view, moves the keyboard to the framed card if the returning card is out of view. */
	focusFramedIfHidden: (returnTo?: HTMLElement) => boolean;
	footprints: () => readonly FleetCanvasBox[];
};

const MIN_ZOOM = 0.1;
const MAX_ZOOM = 1.5;
const ZOOM_STEP = 1.2;
const TILE_ZOOM = 0.5;
const MARGIN = 24;
// Top down needs the width: with this, two teams stand side by side in a 1280 window beside the sidebar.
const TOP_DOWN_SIDE_MARGIN = 8;
const CONTROLS_CLEARANCE = 56;
/** Free space below and above the controls. */
const CONTROLS_MARGIN = 18;
const COUNT_LINE_HEIGHT = 18;
const COUNTS_GAP = 8;
const GROUND_DOT_SPACING = 20;
// No-break spaces: a plain one would collapse at the start of a fact's own box.
const CAPTION_SEPARATOR = "\u00a0·\u00a0";
const DRAG_FROM = 5;
const NUDGES: Record<string, Point | undefined> = {
	ArrowUp: { x: 0, y: -12 },
	ArrowDown: { x: 0, y: 12 },
	ArrowLeft: { x: -12, y: 0 },
	ArrowRight: { x: 12, y: 0 },
};

const ARROW_BACK: Record<FleetCanvasHeading, Point> = { down: { x: 0, y: -5 }, up: { x: 0, y: 5 }, right: { x: -5, y: 0 }, left: { x: 5, y: 0 } };
const arrowhead = ({ x, y }: FleetCanvasConnector["tip"], heading: FleetCanvasHeading) => {
	const back = ARROW_BACK[heading];
	const [side, rise] = back.x ? [0, 4] : [4, 0];
	return `M ${x + back.x - side} ${y + back.y - rise} L ${x} ${y} L ${x + back.x + side} ${y + back.y + rise}`;
};
const shiftIntoView = (start: number, end: number, from: number, limit: number) => {
	if (start < from) return from - start;
	return end > limit ? limit - end : 0;
};
/** Moves a span into the room, with less free space if it needs that. One that needs more than the room fills it. */
const placeInRoom = ({ start, end }: { start: number; end: number }, room: number, margin: number, freeSides: number) => {
	const spare = room - (end - start);
	const free = spare < 0 ? margin : Math.min(margin, spare / freeSides);
	const limit = room - (freeSides - 1) * free;
	return { free, limit, moved: spare < 0 ? -shiftIntoView(free, limit, start, end) : shiftIntoView(start, end, free, limit) };
};

export function FleetCanvas({
	cards,
	label,
	selectedKey,
	pile,
	viewKey,
	direction,
	positions,
	movable,
	firstResultKey,
	shownKey,
	stackView,
	heldStacks,
	onHoldStacks,
	onMove,
	onMoveBlocked,
	onPick,
	onReach,
	onDetach,
	onOpen,
	onToggle,
	frameRef,
	ref,
}: {
	cards: readonly FleetCanvasCard[];
	label: string;
	selectedKey?: string;
	/** Left out where nothing ever stacks: then there is no Stacks button either. */
	pile?: boolean;
	viewKey: string;
	direction?: FleetCanvasDirection;
	positions?: Positions;
	movable: boolean;
	firstResultKey?: string;
	/** For a map with no details beside it: this card stays in view, whatever the size of the map. */
	shownKey?: string;
	stackView: (state: string, count: number) => { label: string; dotClassName: string };
	/** Kept by the page: a filter that matches nothing takes the canvas away, and the stacks must come back as they were. */
	heldStacks: FleetHeldStacks;
	onHoldStacks: (held: FleetHeldStacks) => void;
	onMove: (key: string, to: Point) => void;
	onMoveBlocked: () => void;
	onPick: (key: string) => void;
	/** The keyboard is on this session's card. */
	onReach: (key: string) => void;
	onDetach: (key: string, element: HTMLElement) => void;
	onOpen: (key: string) => void;
	onToggle: (key: string) => void;
	/** What the map shares with the details beside it. Teams wrap to its width, so opening details rearranges nothing. */
	frameRef: RefObject<HTMLElement | null>;
	ref?: Ref<FleetMapHandle>;
}) {
	const { t } = useTranslation();
	const [openStacks, setOpenStacks] = useState<ReadonlySet<string>>(new Set());
	const [stacksOn, setStacksOn] = useState(true);
	const [transform, setTransform] = useState({ x: 0, y: 0, k: 1 });
	const [size, setSize] = useState<{ width: number; height: number; room?: number }>({ width: 0, height: 0 });
	const [shift, setShift] = useState({ x: 0, y: 0 });
	const [focusedKey, setFocusedKey] = useState<string>();
	const [hoveredKey, setHoveredKey] = useState<string>();
	const [hasFocus, setHasFocus] = useState(false);
	const surfaceRef = useRef<HTMLDivElement>(null);
	const controlsRef = useRef<HTMLDivElement>(null);
	const behaviorRef = useRef<ZoomBehavior<HTMLDivElement, unknown>>(undefined);
	const cardRefs = useRef(new Map<string, HTMLElement>());
	const fittedView = useRef<string>(undefined);
	// "whole" and "part" are automatic views (all of it, or full size on one card), "fit" was asked for, "free" is the
	// person's, and "aside" is a map that went aside to show the picked card beside the details.
	const view = useRef<"whole" | "part" | "fit" | "free" | "aside">("free");
	const drawnDirection = useRef(direction);
	const drawnStacks = useRef(true);
	// The card of a view the map chose by itself, until a card has had focus or the person moved the view since.
	const framedKey = useRef<string>(undefined);
	// `inView`: the cards that were in view, which stay there. `drawn`: all the map had, so any other card is new.
	const held = useRef<{ key: string; x: number; y: number; inView: ReadonlySet<string>; drawn: ReadonlySet<string> }>(undefined);
	const [pendingCard, setPendingCard] = useState<{ key: string; focus: boolean; still?: boolean }>();
	const drag = useRef<{ key: string; pointerId: number; press: Point; grabbed: Point; from: Point; carrying: boolean }>(undefined);
	const [carried, setCarried] = useState<{ key: string; to: Point }>();
	const clickEndsDrag = useRef(false);
	const keepsView = useRef(false);
	const closedOverKey = useRef<string>(undefined);
	const detailsClosing = useRef(false);
	const selectedPath = useRef<{ key: string; above: string[] }>(undefined);

	const topDown = direction === "down" && !positions;
	const margin = { x: topDown ? TOP_DOWN_SIDE_MARGIN : MARGIN, y: MARGIN };
	const piles = pile === true && stacksOn;
	const shown = `${viewKey}\n${stacksOn}`;
	const cardsByKey = useMemo(() => new Map(cards.map((card) => [card.key, card])), [cards]);
	const layout = useMemo(
		() => layoutFleetCanvas(
			cards.map((card) => ({
				key: card.key,
				parentKey: card.parentKey,
				pileState: card.pileState,
				unread: card.unread,
				starting: card.starting,
				team: card.team,
				leadsManagers: card.leadsManagers,
				below: card.counts ? COUNTS_GAP + (card.countLines ?? 1) * COUNT_LINE_HEIGHT : 0,
			})),
			{ pile: piles, openStacks, heldStacks, direction, positions, room: size.room },
		),
		[cards, piles, openStacks, heldStacks, direction, positions, size.room],
	);
	useLayoutEffect(() => onHoldStacks(layout.heldStacks), [layout.heldStacks, onHoldStacks]);
	const boxesByKey = useMemo(() => new Map(layout.boxes.map((box) => [box.key, box])), [layout]);
	if (carried && !boxesByKey.has(carried.key)) setCarried(undefined);
	const drawn = useMemo(() => carried && boxesByKey.has(carried.key) ? moveFleetCanvasBox(layout, carried.key, carried.to) : layout, [boxesByKey, carried, layout]);
	const childrenByKey = useMemo(() => {
		const children = new Map<string | undefined, FleetCanvasBox[]>();
		for (const box of layout.boxes) children.set(box.parentKey, [...(children.get(box.parentKey) ?? []), box]);
		return children;
	}, [layout]);
	const focusKey = hasFocus ? focusedKey : (shownKey ?? focusedKey);
	const tabStopKey = focusKey && boxesByKey.has(focusKey) ? focusKey : layout.boxes[0]?.key;
	const activeKey = hoveredKey ?? (hasFocus ? tabStopKey : undefined) ?? selectedKey;
	const pathKeys = useMemo(() => {
		const keys = new Set<string>();
		for (let box = activeKey ? boxesByKey.get(activeKey) : undefined; box; box = box.parentKey ? boxesByKey.get(box.parentKey) : undefined) {
			keys.add(box.key);
		}
		return keys;
	}, [activeKey, boxesByKey]);

	const measure = () => {
		const surface = surfaceRef.current;
		const frameWidth = frameRef.current?.clientWidth;
		if (surface) setSize({ width: surface.clientWidth, height: surface.clientHeight, room: frameWidth ? frameWidth - 2 * TOP_DOWN_SIDE_MARGIN : undefined });
	};
	const applyTransform = (next: { x: number; y: number; k: number }) => {
		const surface = surfaceRef.current;
		const behavior = behaviorRef.current;
		if (surface && behavior) select(surface).call(behavior.transform, zoomIdentity.translate(next.x, next.y).scale(next.k));
	};
	const drawnAtScale = (k: number) => {
		const { x, y } = layout.origin ?? { x: 0, y: 0 };
		return { k, x: Math.max(margin.x, (size.width - layout.width * k) / 2) - (x + shift.x) * k, y: margin.y - (y + shift.y) * k };
	};
	const widthScale = () => Math.min(1, (size.width - 2 * margin.x) / layout.width);
	// Where a map follows one card, touch-sized controls keep it clear of them too.
	const controlsClearance = () => shownKey === undefined ? CONTROLS_CLEARANCE : Math.max(CONTROLS_CLEARANCE, (controlsRef.current?.offsetHeight ?? 0) + CONTROLS_MARGIN);
	const fittedScale = () => Math.min(widthScale(), (size.height - margin.y - controlsClearance()) / layout.height);
	const fit = () => {
		const k = fittedScale();
		if (!layout.width || k <= 0) return;
		applyTransform(drawnAtScale(k));
		view.current = "fit";
		framedKey.current = undefined;
	};
	const zoomBy = (factor: number) => {
		const surface = surfaceRef.current;
		const behavior = behaviorRef.current;
		if (surface && behavior) select(surface).call(behavior.scaleBy, factor);
		view.current = "free";
		framedKey.current = undefined;
	};
	/** How far the view would have to move to show a card with this much free space around it. */
	const offViewOf = (key: string, free: Point = margin) => {
		const surface = surfaceRef.current;
		const box = boxesByKey.get(key);
		if (!surface || !box || !size.width || !size.height) return;
		const current = zoomTransform(surface);
		const left = current.x + (box.x + shift.x) * current.k;
		const top = current.y + (box.y + shift.y) * current.k;
		const dx = shiftIntoView(left, left + box.width * current.k, free.x, size.width - free.x);
		const dy = shiftIntoView(top, top + box.height * current.k, free.y, size.height - controlsClearance());
		return { current, dx, dy };
	};
	/** Whole on the map, even with less than the usual free space. A tight fit ends exactly on an edge, so rounding does not count. */
	const isInView = (key: string) => {
		const off = offViewOf(key, { x: 0, y: 0 });
		return off !== undefined && Math.abs(off.dx) < 1 && Math.abs(off.dy) < 1;
	};
	/** Tells whether a card, with the drawing moved by `at`, is whole on the map and clear of the controls in its corner. */
	const wholeCardCheck = (surface: HTMLElement) => {
		const current = zoomTransform(surface);
		const bounds = surface.getBoundingClientRect();
		const controls = controlsRef.current!.getBoundingClientRect();
		return (box: FleetCanvasBox, at: Point) => {
			const left = current.x + (at.x + box.x) * current.k;
			const top = current.y + (at.y + box.y) * current.k;
			const right = left + box.width * current.k;
			const bottom = top + box.height * current.k;
			const isCovered = left < controls.right - bounds.left && right > controls.left - bounds.left
				&& top < controls.bottom - bounds.top && bottom > controls.top - bounds.top;
			return !isCovered && left > -1 && top > -1 && right < size.width + 1 && bottom < size.height + 1;
		};
	};
	/**
	 * Where to draw a map once a card opened or closed. In each direction all of it shows if it fits, or else the cards
	 * that did, with less free space if they need it. Cards that need more than the room fill it, so none is cut off
	 * beside an empty side; across, they stand where most cards stay whole. The card itself always shows, and so do the
	 * cards it brought as far as the others leave room.
	 */
	const keepInView = (from: Point, toggled: FleetCanvasBox, { inView, drawn }: { inView: ReadonlySet<string>; drawn: ReadonlySet<string> }): Point => {
		const surface = surfaceRef.current;
		if (!surface || !size.width || !size.height) return from;
		const current = zoomTransform(surface);
		const whole = { x: 0, y: 0, ...layout.origin, width: layout.width, height: layout.height };
		const kept = layout.boxes.filter((box) => inView.has(box.key));
		const brought = layout.boxes.filter((box) => !drawn.has(box.key));
		/** Of these places across, the first where most cards stay whole. */
		const mostWhole = (places: readonly number[], y: number) => {
			const showsWhole = wholeCardCheck(surface);
			return places
				.map((x) => ({ x, count: layout.boxes.filter((box) => showsWhole(box, { x, y })).length }))
				.reduce((best, next) => next.count > best.count ? next : best).x;
		};
		// The room ends above the controls, so up and down only the top has free space to give.
		const along = (axis: "x" | "y", side: "width" | "height", room: number, freeSides: number, choose?: (places: readonly number[]) => number) => {
			const drawnAt = (edge: number) => current[axis] + (from[axis] + edge) * current.k;
			const spanOf = (areas: readonly Pick<FleetCanvasBox, "x" | "y" | "width" | "height">[]) => ({
				start: drawnAt(Math.min(...areas.map((area) => area[axis]))),
				end: drawnAt(Math.max(...areas.map((area) => area[axis] + area[side]))),
			});
			const place = (span: { start: number; end: number }) => placeInRoom(span, room, margin[axis], freeSides);
			const showsWhole = whole[side] * current.k <= room;
			const needed = spanOf(showsWhole ? [whole] : kept.length ? kept : [toggled]);
			const card = spanOf([toggled]);
			const at = (by: number) => from[axis] + by / current.k;
			const settle = (moved: number, free: number, limit: number) => moved + shiftIntoView(card.start + moved, card.end + moved, free, limit);
			const missing = needed.end - needed.start - room;
			// Both sides share what is missing, or else one side loses all of it.
			if (choose && missing > 0) return choose([missing / 2, 0, missing].map((cut) => at(settle(-cut - needed.start, 0, room))));
			const { free, limit, moved } = place(needed);
			const settled = settle(moved, free, limit);
			if (showsWhole || !brought.length) return at(settled);
			const added = spanOf(brought);
			if (Math.abs(shiftIntoView(added.start + settled, added.end + settled, 0, room)) < 1) return at(settled);
			const together = spanOf([...kept, toggled, ...brought]);
			if (together.end - together.start <= room) return at(place(together).moved);
			const stays = spanOf([...kept, toggled]);
			const roomBefore = Math.min(0, free - stays.start - settled);
			const roomAfter = Math.max(0, limit - stays.end - settled);
			const toAdded = shiftIntoView(added.start + settled, added.end + settled, free, limit);
			return at(settled + Math.min(roomAfter, Math.max(roomBefore, toAdded)));
		};
		const y = along("y", "height", size.height - CONTROLS_CLEARANCE, 1);
		return { x: along("x", "width", size.width, 2, (places) => mostWhole(places, y)), y };
	};
	const reveal = (key: string) => {
		const off = offViewOf(key);
		if (!off || (!off.dx && !off.dy)) return false;
		applyTransform({ k: off.current.k, x: off.current.x + off.dx, y: off.current.y + off.dy });
		return true;
	};
	const follow = (key: string) => {
		if (reveal(key) && (view.current === "part" || view.current === "free")) view.current = selectedKey ? "aside" : "free";
	};
	const closedStackOf = (key: string) =>
		layout.boxes.find((box) => box.pile && !box.pile.open && box.pile.memberKeys.includes(key));
	const drawnKey = (key?: string) => key === undefined ? undefined : boxesByKey.has(key) ? key : closedStackOf(key)?.key;
	// An automatic view never shrinks the names away: a drawing too big for that opens on one card, at full size or, Top
	// down, at the size its width fits.
	const enter = (kept?: string) => {
		if (!size.width || !size.height || !layout.width) return;
		const k = fittedScale();
		const whole = k >= FLEET_READABLE_ZOOM;
		const part = topDown && (shownKey !== undefined || widthScale() >= FLEET_READABLE_ZOOM) ? Math.max(widthScale(), FLEET_READABLE_ZOOM) : 1;
		applyTransform(drawnAtScale(whole ? k : part));
		view.current = whole ? "whole" : "part";
		const target = drawnKey(kept) ?? drawnKey(shownKey) ?? drawnKey(firstResultKey) ?? layout.boxes[0]?.key;
		// Moved onto a card the person was on, the view is theirs: a later resize must not go back to the first match.
		if (!whole && target && reveal(target) && kept) view.current = "free";
		return target;
	};
	const openStack = (key: string) => setOpenStacks((current) => current.has(key) ? current : new Set(current).add(key));
	const focusBox = (key: string, still = false) => {
		framedKey.current = undefined;
		setFocusedKey(key);
		cardRefs.current.get(key)?.focus({ preventScroll: true });
		if (!still) follow(key);
	};
	const focusCard = (key?: string, closing = false) => {
		if (!key) return;
		detailsClosing.current = closing;
		if (boxesByKey.has(key)) return focusBox(key, closing);
		const stack = closedStackOf(key);
		if (stack) return closedOverKey.current === key ? focusBox(stack.key, closing) : setPendingCard({ key, focus: true });
		const path = selectedPath.current;
		const survivor = (path?.key === key ? path.above.find((above) => boxesByKey.has(above)) : undefined) ?? tabStopKey;
		if (survivor) focusBox(survivor, closing);
	};
	const revealCard = (key: string) => {
		closedOverKey.current = undefined;
		// The keyboard, held elsewhere for now, returns to the card just shown.
		setFocusedKey(key);
		setPendingCard({ key, focus: false });
	};
	const focusFramedIfHidden = (returnTo?: HTMLElement) => {
		const framed = framedKey.current;
		// A canvas that By status hides or narrow details cover must not take the keyboard.
		if (!framed || surfaceRef.current?.closest("[hidden], [inert]")) return false;
		const key = returnTo ? [...cardRefs.current].find(([, card]) => card.contains(returnTo))?.[0] : tabStopKey;
		const off = key === undefined ? undefined : offViewOf(key);
		// A whole drawing sits exactly on the margins, so rounding alone is not out of view.
		if (!off || (Math.abs(off.dx) < 1 && Math.abs(off.dy) < 1)) return false;
		focusBox(framed);
		return true;
	};
	const focusTabStop = (kept: readonly string[] = []) => {
		// Only a view the map chose, or has yet to choose, may move; one the person panned stays.
		const redrawn = framedKey.current !== undefined || fittedView.current !== shown;
		const key = redrawn ? kept.map(drawnKey).find(Boolean) : undefined;
		if (key) focusBox(key);
		else if (!focusFramedIfHidden()) cardRefs.current.get(tabStopKey ?? "")?.focus({ preventScroll: true });
	};
	const footprints = () => fleetCanvasFootprints(layout);
	useImperativeHandle(ref, () => ({ revealCard, focusCard, focusTabStop, focusFramedIfHidden, footprints }));

	useEffect(() => {
		const surface = surfaceRef.current;
		if (!surface) return;
		const behavior = zoom<HTMLDivElement, unknown>()
			.scaleExtent([MIN_ZOOM, MAX_ZOOM])
			.filter((event: Event) => {
				if (event.type === "dblclick") return false;
				if (event.type === "wheel") return (event as WheelEvent).ctrlKey || (event as WheelEvent).metaKey;
				const mouse = event as MouseEvent;
				return !mouse.button && !mouse.ctrlKey && !(event.target as Element).closest('[role="treeitem"], button');
			})
			.on("zoom", (event: { sourceEvent: Event | null; transform: { x: number; y: number; k: number } }) => {
				if (event.sourceEvent) {
					view.current = "free";
					framedKey.current = undefined;
				}
				// Fit may go below the limit; from there zooming by hand only goes in.
				behavior.scaleExtent([Math.min(MIN_ZOOM, event.transform.k), MAX_ZOOM]);
				setTransform({ x: event.transform.x, y: event.transform.y, k: event.transform.k });
			});
		const selection = select(surface);
		selection.call(behavior);
		const pan = (event: WheelEvent) => {
			if (event.ctrlKey || event.metaKey) return;
			event.preventDefault();
			const { k } = zoomTransform(surface);
			selection.call(behavior.translateBy, -event.deltaX / k, -event.deltaY / k);
			view.current = "free";
			framedKey.current = undefined;
		};
		surface.addEventListener("wheel", pan, { passive: false });
		const frame = frameRef.current;
		const observer = new ResizeObserver(measure);
		observer.observe(surface);
		if (frame) observer.observe(frame);
		measure();
		behaviorRef.current = behavior;
		return () => {
			observer.disconnect();
			surface.removeEventListener("wheel", pan);
			selection.on(".zoom", null);
		};
	}, []);
	useEffect(() => {
		// By status hides the canvas without unmounting it; what it shows next is settled on the way back.
		if (!size.width || !size.height || fittedView.current === shown || surfaceRef.current?.closest("[hidden]")) return;
		const turned = drawnDirection.current !== direction;
		const stacksSwitched = drawnStacks.current !== stacksOn;
		const firstView = fittedView.current === undefined;
		fittedView.current = shown;
		drawnDirection.current = direction;
		drawnStacks.current = stacksOn;
		if (keepsView.current) return;
		// The Stacks button asks to see everything, so it fits as Fit does.
		if (stacksSwitched) return fit();
		// A turned drawing keeps the session the person was on, and a new one the session it was handed.
		// A menu closing only parks focus on the root, which does not count.
		const wasOn = (turned || firstView) && cardsByKey.get(focusedKey ?? "")?.session ? focusedKey : undefined;
		framedKey.current = enter(shownKey === undefined ? selectedKey ?? wasOn : undefined);
	}, [shown, size.width, size.height]);
	useEffect(() => {
		keepsView.current = false;
	});
	// Closing the details gives their room back in this very step, which the observer reports only later.
	useLayoutEffect(() => {
		if (!selectedKey && surfaceRef.current?.clientWidth !== size.width) measure();
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- only closing the details changes the room without a resize
	}, [selectedKey]);
	/** Once the details no longer take their room, no card stays cut off beside an empty side. */
	const comeBack = () => {
		const surface = surfaceRef.current;
		if (!surface || !size.width) return;
		const { x, y, k } = zoomTransform(surface);
		const start = x + ((layout.origin?.x ?? 0) + shift.x) * k;
		applyTransform({ k, x: x + placeInRoom({ start, end: start + layout.width * k }, size.width, margin.x, 2).moved, y });
	};
	const revealShown = (key: string) => {
		reveal(key);
		const surface = surfaceRef.current;
		if (surface && view.current !== "free" && layout.width * zoomTransform(surface).k <= size.width) comeBack();
	};
	useEffect(() => {
		if (shownKey === undefined) return;
		if (view.current === "fit") return fit();
		if (view.current !== "free") enter();
		revealShown(hasFocus && focusedKey ? focusedKey : shownKey);
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- a new step only reveals its card, below
	}, [size.width, size.height]);
	useEffect(() => {
		// Where the keyboard is on a card, it stays there. Elsewhere, it finds the shown card when it comes back.
		if (shownKey === undefined || hasFocus) return;
		const frame = requestAnimationFrame(() => revealShown(shownKey));
		return () => cancelAnimationFrame(frame);
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- leaving the map must not move it
	}, [shownKey]);
	useEffect(() => {
		if (shownKey !== undefined) return;
		if (selectedKey) return follow(selectedKey);
		// Still the narrow room from beside the details: this runs again with the new one.
		if (surfaceRef.current?.clientWidth !== size.width) return;
		const closed = detailsClosing.current;
		detailsClosing.current = false;
		if (view.current === "fit") return fit();
		const focused = hasFocus && focusedKey && cardsByKey.get(focusedKey)?.session ? focusedKey : undefined;
		if (view.current === "free") {
			// The person's own view stays, unless the card that got the keyboard back is cut in it. Beside the controls it is not.
			const box = closed && focused ? boxesByKey.get(focused) : undefined;
			if (box && !wholeCardCheck(surfaceRef.current)(box, shift)) reveal(box.key);
			return;
		}
		if (view.current === "aside") comeBack();
		else enter();
		// Kept readable, the drawing may no longer show the session the keyboard is on.
		if (focused) reveal(focused);
	}, [selectedKey, size.width, size.height]);
	useLayoutEffect(() => {
		const anchor = held.current;
		const box = anchor && boxesByKey.get(anchor.key);
		if (box) {
			const still = { x: anchor.x - box.x, y: anchor.y - box.y };
			setShift(keepInView(still, box, anchor));
		}
		held.current = undefined;
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- only a new drawing can move the card that is held
	}, [layout]);
	useLayoutEffect(() => {
		if (closedOverKey.current !== selectedKey) closedOverKey.current = undefined;
		if (!selectedKey) return;
		let box = boxesByKey.get(selectedKey);
		if (box) {
			closedOverKey.current = undefined;
			const above: string[] = [];
			while (box?.parentKey) {
				above.push(box.parentKey);
				box = boxesByKey.get(box.parentKey);
			}
			selectedPath.current = { key: selectedKey, above };
		} else if (closedOverKey.current !== selectedKey && closedStackOf(selectedKey)) {
			setPendingCard((current) => current?.key === selectedKey ? current : { key: selectedKey, focus: false });
		}
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- only a new drawing or pick can cover the card
	}, [layout, selectedKey]);
	useLayoutEffect(() => {
		if (!pendingCard) return;
		const stack = boxesByKey.has(pendingCard.key) ? undefined : closedStackOf(pendingCard.key);
		if (stack) return openStack(stack.key);
		if (pendingCard.focus) focusBox(pendingCard.key, pendingCard.still);
		else follow(pendingCard.key);
		setPendingCard(undefined);
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- only a new request or drawing can settle it
	}, [pendingCard, layout]);

	const toggle = (box: FleetCanvasBox) => {
		held.current = {
			key: box.key,
			x: box.x + shift.x,
			y: box.y + shift.y,
			inView: new Set(layout.boxes.map(({ key }) => key).filter(isInView)),
			drawn: new Set(boxesByKey.keys()),
		};
		if (view.current !== "aside") view.current = "free";
		if (box.kind !== "stack") return onToggle(box.key);
		if (selectedKey && box.pile!.open && box.pile!.memberKeys.includes(selectedKey)) closedOverKey.current = selectedKey;
		setOpenStacks((current) => {
			const next = new Set(current);
			if (!next.delete(box.key)) next.add(box.key);
			return next;
		});
	};
	const activate = (box: FleetCanvasBox) => {
		const card = cardsByKey.get(box.key);
		if (card?.session) onPick(box.key);
		else if (box.kind === "stack" || card?.expanded !== undefined) toggle(box);
	};
	const moveTo = (key: string, to: Point, still: boolean) => {
		if (!moveCard(footprints(), key, to)) return onMoveBlocked();
		keepsView.current = true;
		view.current = "free";
		framedKey.current = undefined;
		onMove(key, to);
		setPendingCard({ key, focus: true, still });
	};
	const pointOnMap = (event: PointerEvent<HTMLElement>): Point => {
		const [x, y] = zoomTransform(surfaceRef.current!).invert(pointer(event.nativeEvent, surfaceRef.current!));
		return { x, y };
	};
	const startDrag = (event: PointerEvent<HTMLElement>, box: FleetCanvasBox) => {
		if (event.button !== 0 || event.ctrlKey || !event.isPrimary || (event.target as Element).closest("button")) return;
		drag.current = {
			key: box.key,
			pointerId: event.pointerId,
			press: { x: event.clientX, y: event.clientY },
			grabbed: pointOnMap(event),
			from: { x: box.x, y: box.y },
			carrying: false,
		};
	};
	const cancelDrag = () => {
		if (drag.current?.carrying) clickEndsDrag.current = true;
		drag.current = undefined;
		setCarried(undefined);
	};
	const stopClickOfDrag = (event: ReactMouseEvent<HTMLElement>) => {
		if (clickEndsDrag.current && event.detail) event.stopPropagation();
	};
	const placeUnder = (event: PointerEvent<HTMLElement>, { grabbed, from }: { grabbed: Point; from: Point }): Point => {
		const now = pointOnMap(event);
		return { x: from.x + Math.round(now.x - grabbed.x), y: from.y + Math.round(now.y - grabbed.y) };
	};
	const continueDrag = (event: PointerEvent<HTMLElement>) => {
		const grip = drag.current;
		if (!grip || grip.pointerId !== event.pointerId) return;
		if (!(event.buttons & 1)) return cancelDrag();
		if (!grip.carrying) {
			if (Math.hypot(event.clientX - grip.press.x, event.clientY - grip.press.y) < DRAG_FROM) return;
			grip.carrying = true;
			cardRefs.current.get(grip.key)?.setPointerCapture(event.pointerId);
		}
		setCarried({ key: grip.key, to: placeUnder(event, grip) });
	};
	const endDrag = (event: PointerEvent<HTMLElement>) => {
		const grip = drag.current;
		if (!grip || grip.pointerId !== event.pointerId) return;
		cancelDrag();
		const to = placeUnder(event, grip);
		if (grip.carrying && boxesByKey.has(grip.key) && (to.x !== grip.from.x || to.y !== grip.from.y)) moveTo(grip.key, to, true);
	};
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>, box: FleetCanvasBox) => {
		const onChevron = event.target !== event.currentTarget;
		if (onChevron && (event.key === "Enter" || event.key === " ")) return;
		const card = cardsByKey.get(box.key);
		const nudge = event.shiftKey && !onChevron && movable && card?.session ? NUDGES[event.key] : undefined;
		if (nudge || (carried && event.key === "Escape")) {
			event.preventDefault();
			if (!nudge) cancelDrag();
			else if (!carried) moveTo(box.key, { x: box.x + nudge.x, y: box.y + nudge.y }, false);
			return;
		}
		const siblings = childrenByKey.get(box.parentKey) ?? [];
		const position = siblings.findIndex((sibling) => sibling.key === box.key);
		let handled = true;
		switch (event.key) {
			case "ArrowDown": {
				const first = childrenByKey.get(box.key)?.[0];
				if (first) focusCard(first.key);
				else if (box.kind === "stack" || card?.expanded === false) toggle(box);
				else handled = false;
				break;
			}
			case "ArrowUp": focusCard(box.parentKey); break;
			case "ArrowLeft": focusCard(siblings[position - 1]?.key); break;
			case "ArrowRight": focusCard(siblings[position + 1]?.key); break;
			case "Home": focusCard(layout.boxes[0]?.key); break;
			case "End": focusCard(layout.boxes.at(-1)?.key); break;
			case "Enter":
				if (card?.session) onOpen(box.key);
				else activate(box);
				break;
			case " ": activate(box); break;
			case "+":
			case "=": zoomBy(ZOOM_STEP); break;
			case "-": zoomBy(1 / ZOOM_STEP); break;
			case "0": fit(); break;
			default: handled = false;
		}
		if (handled) event.preventDefault();
	};
	const itemProps = (box: FleetCanvasBox) => ({
		"aria-level": box.level,
		onFocus: () => {
			setFocusedKey(box.key);
			if (cardsByKey.get(box.key)?.session) onReach(box.key);
		},
		onKeyDown: (event: KeyboardEvent<HTMLElement>) => handleKeyDown(event, box),
		onPointerEnter: () => setHoveredKey(box.key),
		onPointerLeave: () => setHoveredKey(undefined),
		ref: (element: HTMLElement | null) => {
			if (!element) return;
			cardRefs.current.set(box.key, element);
			return () => {
				onDetach(box.key, element);
				cardRefs.current.delete(box.key);
			};
		},
		role: "treeitem" as const,
		style: {
			left: box.x + shift.x,
			top: box.y + shift.y,
			width: box.width,
			height: box.height,
			...(carried?.key === box.key ? { transition: "none", zIndex: 1 } : {}),
		},
		tabIndex: tabStopKey === box.key ? 0 : -1,
	});
	const cardClassName = "fleet-canvas-card absolute flex cursor-default items-center rounded-lg border border-border bg-surface text-control hover:bg-interactive-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring";

	const stackOf = (box: FleetCanvasBox) => {
		const pileOf = box.pile!;
		const view = stackView(pileOf.state, pileOf.memberKeys.length);
		return (
			<Pressable asChild key={box.key} onClick={() => toggle(box)}>
				<div
					{...itemProps(box)}
					aria-expanded={pileOf.open}
					aria-label={view.label}
					className={cn(cardClassName, "gap-2 pl-3 pr-2", !pileOf.open && "fleet-canvas-pile")}
					data-fleet-stack={pileOf.state}
					title={view.label}
				>
					<span aria-hidden="true" className={cn("fleet-canvas-mark size-2 shrink-0 rounded-full", view.dotClassName)} />
					<span className="fleet-canvas-detail min-w-0 flex-1 truncate">{view.label}</span>
					<span aria-hidden="true" className="fleet-canvas-fold text-muted-foreground">
						{pileOf.open ? <ChevronDown className="size-icon-sm" /> : <ChevronRight className="size-icon-sm" />}
					</span>
				</div>
			</Pressable>
		);
	};
	const cardOf = (box: FleetCanvasBox, card: FleetCanvasCard) => {
		const selected = card.session && box.key === selectedKey;
		const separator = <span aria-hidden="true">{CAPTION_SEPARATOR}</span>;
		return (
			<Pressable asChild key={box.key} onClick={() => activate(box)}>
				<div
					{...itemProps(box)}
					onPointerDown={movable && card.session ? (event) => startDrag(event, box) : undefined}
					aria-expanded={card.expanded}
					aria-label={card.label}
					aria-selected={card.session ? selected : undefined}
					data-fleet-session={card.session ? box.key : undefined}
					className={cn(cardClassName, "gap-2.5 pl-2 pr-1.5", movable && card.session && "cursor-grab active:cursor-grabbing", carried?.key === box.key && "border-border-strong bg-interactive-hover", card.marked && "border-logo-accent-text", selected && "border-logo-accent-text bg-logo-accent-text/10 hover:bg-logo-accent-text/10", card.muted && "text-muted-foreground")}
					title={card.title}
				>
					<span className={cn("fleet-canvas-mark flex size-8 shrink-0 items-center justify-center rounded-md bg-background text-muted-foreground", card.iconClassName)}>
						{card.icon}
					</span>
					<span className="fleet-canvas-detail flex min-w-0 flex-1 flex-col">
						<span className="truncate font-medium leading-5">{card.title}</span>
						{card.caption.length ? (
							<span className="flex text-xs leading-4 text-muted-foreground">
								{/* What gives way when they do not all fit: the later facts, then the first, never the warning or the alert. */}
								<span className="flex min-w-0">
									<span className="max-w-full shrink-0 truncate">{card.caption[0]}</span>
									<span className="truncate">
										{card.caption.slice(1).map((fact) => <Fragment key={fact}>{separator}<span>{fact}</span></Fragment>)}
									</span>
								</span>
								{card.warning ? <span className="max-w-2/5 shrink-0 truncate">{separator}<span>{card.warning}</span></span> : null}
								{card.alert ? <span className="shrink-0">{separator}<span className="text-destructive">{card.alert}</span></span> : null}
							</span>
						) : null}
					</span>
					{card.expanded === undefined ? null : (
						<Button
							aria-label={card.foldLabel}
							// oxlint-disable-next-line shadcn/no-restyle -- This selector hides the fold chevron only on idle zoomed-out tiles and restores it on card hover or focus within.
							className="fleet-canvas-fold"
							onClick={(event) => {
								event.stopPropagation();
								toggle(box);
							}}
							size="icon-xs"
							tabIndex={tabStopKey === box.key ? 0 : -1}
							variant="quiet"
						>
							{card.expanded ? <ChevronDown /> : <ChevronRight />}
						</Button>
					)}
					{card.counts ? (
						<span className="fleet-canvas-detail absolute left-0 top-full mt-2 flex w-full flex-wrap content-start justify-center gap-x-3 gap-y-0.5 font-normal [&>span]:justify-center">
							{card.counts}
						</span>
					) : null}
				</div>
			</Pressable>
		);
	};
	const lineOf = (key: string, { path, tip, heading }: Pick<FleetCanvasConnector, "path" | "tip" | "heading">, strong: boolean) => (
		<g className={strong ? "fleet-canvas-line-strong" : "fleet-canvas-line"} key={`${key}${strong ? ":strong" : ""}`}>
			<path d={path} />
			<path d={arrowhead(tip, heading)} strokeLinecap="round" strokeLinejoin="round" />
		</g>
	);
	const trayOnPath = (stackKey: string) => pathKeys.has(stackKey) && activeKey !== stackKey;
	const lines = (strong: boolean) => [
		...drawn.connectors
			.filter((connector) => pathKeys.has(connector.toKey) === strong)
			.map((connector) => lineOf(connector.toKey, connector, strong)),
		...drawn.trays
			.filter((tray) => trayOnPath(tray.stackKey) === strong)
			.map((tray) => lineOf(`tray:${tray.stackKey}`, tray.connector, strong)),
	];

	return (
		<div
			aria-label={label}
			className="fleet-canvas relative min-h-0 min-w-0 flex-1 cursor-grab overflow-clip outline-none active:cursor-grabbing"
			data-tiles={transform.k < TILE_ZOOM ? "" : undefined}
			data-zoom={transform.k.toFixed(3)}
			onBlur={() => setHasFocus(false)}
			onClickCapture={stopClickOfDrag}
			onDoubleClickCapture={stopClickOfDrag}
			onFocus={({ target, currentTarget }) => {
				setHasFocus(target !== currentTarget);
				if (!target.closest('[role="treeitem"]')) return;
				focusFramedIfHidden(target);
				framedKey.current = undefined;
			}}
			onLostPointerCapture={cancelDrag}
			onPointerCancel={cancelDrag}
			onPointerDownCapture={({ target }) => {
				clickEndsDrag.current = false;
				if ((target as Element).closest('[role="treeitem"]')) framedKey.current = undefined;
			}}
			onPointerMove={continueDrag}
			onPointerUp={endDrag}
			ref={surfaceRef}
			role="tree"
			style={{
				"--fleet-pan-x": `${transform.x}px`,
				"--fleet-pan-y": `${transform.y}px`,
				"--fleet-zoom": transform.k,
				"--fleet-dot-spacing": `${GROUND_DOT_SPACING * transform.k}px`,
			} as CSSProperties}
			// A press on the empty map keeps the keyboard in Fleet, so Escape still works.
			tabIndex={-1}
		>
			<div
				className="fleet-canvas-tree absolute left-0 top-0 origin-top-left"
				style={{ "--fleet-width": `${drawn.width}px`, "--fleet-height": `${drawn.height}px` } as CSSProperties}
			>
				<svg aria-hidden="true" className="fleet-canvas-connectors pointer-events-none absolute overflow-visible" height={drawn.height} style={{ "--fleet-left": `${shift.x}px`, "--fleet-top": `${shift.y}px` } as CSSProperties} width={drawn.width}>
					{lines(false)}
					{lines(true)}
				</svg>
				{drawn.trays.map((tray) => (
					<div
						aria-hidden="true"
						className="fleet-canvas-tray absolute rounded-lg border border-border"
						key={tray.stackKey}
						style={{ "--fleet-left": `${tray.x + shift.x}px`, "--fleet-top": `${tray.y + shift.y}px`, "--fleet-width": `${tray.width}px`, "--fleet-height": `${tray.height}px` } as CSSProperties}
					/>
				))}
				{drawn.boxes.map((box) => {
					if (box.kind === "stack") return stackOf(box);
					const card = cardsByKey.get(box.key);
					return card ? cardOf(box, card) : null;
				})}
			</div>
			<div
				className="absolute bottom-3 left-3 flex cursor-default items-center gap-0.5 rounded-md border border-border bg-overlay p-0.5"
				// The controls are not the map: a right-click here opens no map menu.
				onContextMenu={(event) => event.stopPropagation()}
				ref={controlsRef}
			>
				<Button aria-label={t("fleet.zoomOut")} onClick={() => zoomBy(1 / ZOOM_STEP)} size="icon-sm" variant="quiet"><Minus /></Button>
				<span className="w-10 text-center text-xs tabular-nums text-muted-foreground">{Math.round(transform.k * 100)}%</span>
				<Button aria-label={t("fleet.zoomIn")} onClick={() => zoomBy(ZOOM_STEP)} size="icon-sm" variant="quiet"><Plus /></Button>
				<Button aria-label={t("fleet.fitToView")} onClick={fit} size="icon-sm" variant="quiet"><Maximize2 /></Button>
				{pile === undefined ? null : (
					<>
						<span aria-hidden="true" className="mx-1 h-4 w-px bg-border" />
						<Button aria-pressed={piles} disabled={!pile} onClick={() => setStacksOn((on) => !on)} size="sm" variant="quiet">{t("fleet.stacks")}</Button>
					</>
				)}
			</div>
		</div>
	);
}
