import { select } from "d3-selection";
import { zoom, zoomIdentity, zoomTransform, type ZoomBehavior } from "d3-zoom";
import { Fragment, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode, type Ref } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronRight, Maximize2, Minus, Plus } from "@/components/app-icons";
import { layoutFleetCanvas, type FleetCanvasBox, type FleetCanvasConnector } from "../lib/fleet-canvas-layout";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";

export type FleetCanvasCard = {
	key: string;
	parentKey?: string;
	label: string;
	title: string;
	caption: readonly string[];
	alert?: string;
	icon: ReactNode;
	iconClassName?: string;
	muted?: boolean;
	session: boolean;
	expanded?: boolean;
	foldLabel?: string;
	counts?: ReactNode;
	countLines?: number;
	pileState?: string;
};

export type FleetCanvasHandle = {
	/** Makes a card visible, opening the pile over it, without taking the keyboard. */
	revealCard: (key: string) => void;
	/** Gives a card the keyboard once it is drawn; one that has left hands it to what it hung from. */
	focusCard: (key: string) => void;
	/** Hands focus back to the view without moving it, after a menu or field closes. */
	focusTabStop: () => void;
};

const MIN_ZOOM = 0.1;
const MAX_ZOOM = 1.5;
const ZOOM_STEP = 1.2;
const TILE_ZOOM = 0.5;
const MARGIN = 24;
const CONTROLS_CLEARANCE = 56;
const COUNT_LINE_HEIGHT = 18;
const COUNTS_GAP = 8;
const GROUND_DOT_SPACING = 20;
const CAPTION_SEPARATOR = " · ";

const arrowhead = ({ x, y }: FleetCanvasConnector["tip"]) => `M ${x - 4} ${y - 5} L ${x} ${y} L ${x + 4} ${y - 5}`;
const shiftIntoView = (start: number, end: number, limit: number) => {
	if (start < MARGIN) return MARGIN - start;
	return end > limit ? limit - end : 0;
};

export function FleetCanvas({
	cards,
	label,
	selectedKey,
	pile,
	viewKey,
	stackView,
	onPick,
	onOpen,
	onToggle,
	onEscape,
	ref,
}: {
	cards: readonly FleetCanvasCard[];
	label: string;
	selectedKey?: string;
	pile: boolean;
	viewKey: string;
	stackView: (state: string, count: number) => { label: string; dotClassName: string };
	onPick: (key: string) => void;
	onOpen: (key: string) => void;
	onToggle: (key: string) => void;
	onEscape: () => boolean;
	ref?: Ref<FleetCanvasHandle>;
}) {
	const { t } = useTranslation();
	const [openStacks, setOpenStacks] = useState<ReadonlySet<string>>(new Set());
	const [stacksOn, setStacksOn] = useState(true);
	const [transform, setTransform] = useState({ x: 0, y: 0, k: 1 });
	const [size, setSize] = useState({ width: 0, height: 0 });
	const [shift, setShift] = useState({ x: 0, y: 0 });
	const [focusedKey, setFocusedKey] = useState<string>();
	const [hoveredKey, setHoveredKey] = useState<string>();
	const [hasFocus, setHasFocus] = useState(false);
	const surfaceRef = useRef<HTMLDivElement>(null);
	const behaviorRef = useRef<ZoomBehavior<HTMLDivElement, unknown>>(undefined);
	const cardRefs = useRef(new Map<string, HTMLElement>());
	const fittedView = useRef<string>(undefined);
	const staysFitted = useRef(false);
	const held = useRef<{ key: string; x: number; y: number }>(undefined);
	// A card asked for before it is drawn: its tray or branch has yet to open.
	const [wanted, setWanted] = useState<{ key: string; focus: boolean }>();
	// The picked card whose tray the person closed over it, which therefore stays closed.
	const tuckedKey = useRef<string>(undefined);
	/** What the picked card last hung from, nearest first, for when it has left. */
	const selectedPath = useRef<{ key: string; above: string[] }>(undefined);

	const piles = pile && stacksOn;
	const shown = `${viewKey}\n${stacksOn}`;
	const cardsByKey = useMemo(() => new Map(cards.map((card) => [card.key, card])), [cards]);
	const layout = useMemo(
		() => layoutFleetCanvas(
			cards.map((card) => ({
				key: card.key,
				parentKey: card.parentKey,
				pileState: card.pileState,
				below: card.counts ? COUNTS_GAP + (card.countLines ?? 1) * COUNT_LINE_HEIGHT : 0,
			})),
			{ pile: piles, openStacks },
		),
		[cards, piles, openStacks],
	);
	const boxesByKey = useMemo(() => new Map(layout.boxes.map((box) => [box.key, box])), [layout]);
	const childrenByKey = useMemo(() => {
		const children = new Map<string | undefined, FleetCanvasBox[]>();
		for (const box of layout.boxes) children.set(box.parentKey, [...(children.get(box.parentKey) ?? []), box]);
		return children;
	}, [layout]);
	const tabStopKey = focusedKey && boxesByKey.has(focusedKey) ? focusedKey : layout.boxes[0]?.key;
	const activeKey = hoveredKey ?? (hasFocus ? tabStopKey : undefined) ?? selectedKey;
	const pathKeys = useMemo(() => {
		const keys = new Set<string>();
		for (let box = activeKey ? boxesByKey.get(activeKey) : undefined; box; box = box.parentKey ? boxesByKey.get(box.parentKey) : undefined) {
			keys.add(box.key);
		}
		return keys;
	}, [activeKey, boxesByKey]);

	const applyTransform = (next: { x: number; y: number; k: number }) => {
		const surface = surfaceRef.current;
		const behavior = behaviorRef.current;
		if (surface && behavior) select(surface).call(behavior.transform, zoomIdentity.translate(next.x, next.y).scale(next.k));
	};
	const fit = () => {
		if (!size.width || !size.height || !layout.width) return;
		const room = { width: size.width - 2 * MARGIN, height: size.height - MARGIN - CONTROLS_CLEARANCE };
		const k = Math.min(1, Math.max(MIN_ZOOM, Math.min(room.width / layout.width, room.height / layout.height)));
		applyTransform({ k, x: Math.max(MARGIN, (size.width - layout.width * k) / 2) - shift.x * k, y: MARGIN - shift.y * k });
		staysFitted.current = true;
	};
	const zoomBy = (factor: number) => {
		const surface = surfaceRef.current;
		const behavior = behaviorRef.current;
		if (surface && behavior) select(surface).call(behavior.scaleBy, factor);
		staysFitted.current = false;
	};
	const reveal = (key: string) => {
		const surface = surfaceRef.current;
		const box = boxesByKey.get(key);
		if (!surface || !box || !size.width || !size.height) return;
		const current = zoomTransform(surface);
		const left = current.x + (box.x + shift.x) * current.k;
		const top = current.y + (box.y + shift.y) * current.k;
		const dx = shiftIntoView(left, left + box.width * current.k, size.width - MARGIN);
		const dy = shiftIntoView(top, top + box.height * current.k, size.height - CONTROLS_CLEARANCE);
		if (dx || dy) applyTransform({ k: current.k, x: current.x + dx, y: current.y + dy });
	};
	const closedStackOf = (key: string) =>
		layout.boxes.find((box) => box.pile && !box.pile.open && box.pile.memberKeys.includes(key));
	const openStack = (key: string) => setOpenStacks((current) => current.has(key) ? current : new Set(current).add(key));
	const focusBox = (key: string) => {
		setFocusedKey(key);
		cardRefs.current.get(key)?.focus({ preventScroll: true });
		reveal(key);
	};
	const focusCard = (key?: string) => {
		if (!key) return;
		if (boxesByKey.has(key)) return focusBox(key);
		const stack = closedStackOf(key);
		if (stack) return tuckedKey.current === key ? focusBox(stack.key) : setWanted({ key, focus: true });
		const path = selectedPath.current;
		const survivor = (path?.key === key ? path.above.find((above) => boxesByKey.has(above)) : undefined) ?? tabStopKey;
		if (survivor) focusBox(survivor);
	};
	const revealCard = (key: string) => {
		tuckedKey.current = undefined;
		setWanted({ key, focus: false });
	};
	const focusTabStop = () => cardRefs.current.get(tabStopKey ?? "")?.focus({ preventScroll: true });
	useImperativeHandle(ref, () => ({ revealCard, focusCard, focusTabStop }));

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
				if (event.sourceEvent) staysFitted.current = false;
				setTransform({ x: event.transform.x, y: event.transform.y, k: event.transform.k });
			});
		const selection = select(surface);
		selection.call(behavior);
		const pan = (event: WheelEvent) => {
			if (event.ctrlKey || event.metaKey) return;
			event.preventDefault();
			const { k } = zoomTransform(surface);
			selection.call(behavior.translateBy, -event.deltaX / k, -event.deltaY / k);
			staysFitted.current = false;
		};
		surface.addEventListener("wheel", pan, { passive: false });
		const observer = new ResizeObserver(() => setSize({ width: surface.clientWidth, height: surface.clientHeight }));
		observer.observe(surface);
		setSize({ width: surface.clientWidth, height: surface.clientHeight });
		behaviorRef.current = behavior;
		return () => {
			observer.disconnect();
			surface.removeEventListener("wheel", pan);
			selection.on(".zoom", null);
		};
	}, []);
	useEffect(() => {
		if (!size.width || !size.height || fittedView.current === shown) return;
		fittedView.current = shown;
		fit();
	}, [shown, size.width, size.height]);
	useEffect(() => {
		if (selectedKey) reveal(selectedKey);
		else if (staysFitted.current) fit();
	}, [selectedKey, size.width, size.height]);
	useLayoutEffect(() => {
		const anchor = held.current;
		const box = anchor && boxesByKey.get(anchor.key);
		if (box) setShift({ x: anchor.x - box.x, y: anchor.y - box.y });
		held.current = undefined;
	}, [layout]);
	// A pick stays drawn when its siblings pile up around it, unless the person closed that pile.
	useLayoutEffect(() => {
		if (tuckedKey.current !== selectedKey) tuckedKey.current = undefined;
		if (!selectedKey) return;
		let box = boxesByKey.get(selectedKey);
		if (box) {
			tuckedKey.current = undefined;
			const above: string[] = [];
			while (box?.parentKey) {
				above.push(box.parentKey);
				box = boxesByKey.get(box.parentKey);
			}
			selectedPath.current = { key: selectedKey, above };
		} else if (tuckedKey.current !== selectedKey && closedStackOf(selectedKey)) {
			setWanted({ key: selectedKey, focus: false });
		}
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- its helpers read the layout of this render; only a new drawing or pick can cover the card
	}, [layout, selectedKey]);
	useLayoutEffect(() => {
		if (!wanted) return;
		const stack = boxesByKey.has(wanted.key) ? undefined : closedStackOf(wanted.key);
		if (stack) return openStack(stack.key);
		if (wanted.focus) focusBox(wanted.key);
		else reveal(wanted.key);
		setWanted(undefined);
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- its helpers read the layout of this render; only a new request or drawing can settle it
	}, [wanted, layout]);

	const toggle = (box: FleetCanvasBox) => {
		held.current = { key: box.key, x: box.x + shift.x, y: box.y + shift.y };
		staysFitted.current = false;
		if (box.kind !== "stack") return onToggle(box.key);
		if (selectedKey && box.pile!.open && box.pile!.memberKeys.includes(selectedKey)) tuckedKey.current = selectedKey;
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
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>, box: FleetCanvasBox) => {
		const onChevron = event.target !== event.currentTarget;
		if (onChevron && (event.key === "Enter" || event.key === " ")) return;
		const siblings = childrenByKey.get(box.parentKey) ?? [];
		const position = siblings.indexOf(box);
		const card = cardsByKey.get(box.key);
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
			case "Escape": handled = onEscape(); break;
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
		onFocus: () => setFocusedKey(box.key),
		onKeyDown: (event: KeyboardEvent<HTMLElement>) => handleKeyDown(event, box),
		onPointerEnter: () => setHoveredKey(box.key),
		onPointerLeave: () => setHoveredKey(undefined),
		ref: (element: HTMLElement | null) => {
			if (element) cardRefs.current.set(box.key, element);
			else cardRefs.current.delete(box.key);
		},
		role: "treeitem" as const,
		style: { left: box.x + shift.x, top: box.y + shift.y, width: box.width, height: box.height },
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
		const facts = [...card.caption.map((text) => ({ text, alert: false })), ...(card.alert ? [{ text: card.alert, alert: true }] : [])];
		return (
			<Pressable asChild key={box.key} onClick={() => activate(box)} onDoubleClick={card.session ? () => onOpen(box.key) : undefined}>
				<div
					{...itemProps(box)}
					aria-expanded={card.expanded}
					aria-label={card.label}
					aria-selected={card.session ? selected : undefined}
					className={cn(cardClassName, "gap-2.5 pl-2 pr-1.5", selected && "border-border-strong bg-interactive-hover", card.muted && "text-muted-foreground")}
					title={card.title}
				>
					<span className={cn("fleet-canvas-mark flex size-8 shrink-0 items-center justify-center rounded-md bg-background text-muted-foreground", card.iconClassName)}>
						{card.icon}
					</span>
					<span className="fleet-canvas-detail flex min-w-0 flex-1 flex-col">
						<span className="truncate font-medium leading-5">{card.title}</span>
						{facts.length ? (
							<span className="truncate text-xs leading-4 text-muted-foreground">
								{facts.map((fact, index) => (
									<Fragment key={fact.text}>
										{index ? <span aria-hidden="true">{CAPTION_SEPARATOR}</span> : null}
										<span className={fact.alert ? "text-destructive" : undefined}>{fact.text}</span>
									</Fragment>
								))}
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
							onDoubleClick={(event) => event.stopPropagation()}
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
	const lineOf = (key: string, path: string, tip: FleetCanvasConnector["tip"], strong: boolean) => (
		<g className={strong ? "fleet-canvas-line-strong" : "fleet-canvas-line"} key={`${key}${strong ? ":strong" : ""}`}>
			<path d={path} />
			<path d={arrowhead(tip)} strokeLinecap="round" strokeLinejoin="round" />
		</g>
	);
	const trayOnPath = (stackKey: string) => pathKeys.has(stackKey) && activeKey !== stackKey;
	const lines = (strong: boolean) => [
		...layout.connectors
			.filter((connector) => pathKeys.has(connector.toKey) === strong)
			.map((connector) => lineOf(connector.toKey, connector.path, connector.tip, strong)),
		...layout.trays
			.filter((tray) => trayOnPath(tray.stackKey) === strong)
			.map((tray) => lineOf(`tray:${tray.stackKey}`, tray.connector.path, tray.connector.tip, strong)),
	];

	return (
		<div
			aria-label={label}
			className="fleet-canvas relative min-h-0 min-w-0 flex-1 cursor-grab overflow-clip active:cursor-grabbing"
			data-tiles={transform.k < TILE_ZOOM ? "" : undefined}
			data-zoom={transform.k.toFixed(3)}
			onBlur={() => setHasFocus(false)}
			onFocus={() => setHasFocus(true)}
			ref={surfaceRef}
			role="tree"
			style={{
				"--fleet-pan-x": `${transform.x}px`,
				"--fleet-pan-y": `${transform.y}px`,
				"--fleet-zoom": transform.k,
				"--fleet-dot-spacing": `${GROUND_DOT_SPACING * transform.k}px`,
			} as CSSProperties}
		>
			<div
				className="fleet-canvas-tree absolute left-0 top-0 origin-top-left"
				style={{ "--fleet-width": `${layout.width}px`, "--fleet-height": `${layout.height}px` } as CSSProperties}
			>
				<svg aria-hidden="true" className="fleet-canvas-connectors pointer-events-none absolute overflow-visible" height={layout.height} style={{ "--fleet-left": `${shift.x}px`, "--fleet-top": `${shift.y}px` } as CSSProperties} width={layout.width}>
					{lines(false)}
					{lines(true)}
				</svg>
				{layout.trays.map((tray) => (
					<div
						aria-hidden="true"
						className="fleet-canvas-tray absolute rounded-lg border border-border"
						key={tray.stackKey}
						style={{ "--fleet-left": `${tray.x + shift.x}px`, "--fleet-top": `${tray.y + shift.y}px`, "--fleet-width": `${tray.width}px`, "--fleet-height": `${tray.height}px` } as CSSProperties}
					/>
				))}
				{layout.boxes.map((box) => {
					if (box.kind === "stack") return stackOf(box);
					const card = cardsByKey.get(box.key);
					return card ? cardOf(box, card) : null;
				})}
			</div>
			<div
				className="absolute bottom-3 left-3 flex cursor-default items-center gap-0.5 rounded-md border border-border bg-surface p-0.5"
				// The controls are not the map: a right-click here opens no map menu.
				onContextMenu={(event) => event.stopPropagation()}
			>
				<Button aria-label={t("fleet.zoomOut")} onClick={() => zoomBy(1 / ZOOM_STEP)} size="icon-sm" variant="quiet"><Minus /></Button>
				<span className="w-10 text-center text-xs tabular-nums text-muted-foreground">{Math.round(transform.k * 100)}%</span>
				<Button aria-label={t("fleet.zoomIn")} onClick={() => zoomBy(ZOOM_STEP)} size="icon-sm" variant="quiet"><Plus /></Button>
				<Button aria-label={t("fleet.fitToView")} onClick={fit} size="icon-sm" variant="quiet"><Maximize2 /></Button>
				<span aria-hidden="true" className="mx-1 h-4 w-px bg-border" />
				<Button aria-pressed={piles} disabled={!pile} onClick={() => setStacksOn((on) => !on)} size="sm" variant="quiet">{t("fleet.stacks")}</Button>
			</div>
		</div>
	);
}
