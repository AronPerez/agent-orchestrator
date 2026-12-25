import { useId, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { useTranslation } from "react-i18next";
import { ChevronRight, Users } from "@/components/app-icons";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { cn } from "../../lib/utils";
import { AgentAvatar } from "../AgentAvatar";
import { Pressable } from "../ui/pressable";
import { GRAPH_MAX_WORKERS, GRAPH_NODE_HEIGHT, graphLayout, hubEdge, peerEdge } from "./swarm-graph";
import { isSwarmOrchestrator, type SwarmUpdate } from "./swarm-feed";
import type { Swarm } from "./swarm-record";

const HUB = "hub";
/** A box of the list that stands in for the graph, and one of the graph. */
const ROW = "flex min-h-control-form w-full min-w-0 items-center gap-2 rounded-md border px-2 text-control font-medium hover:bg-interactive-hover focus-visible:bg-interactive-hover";
const rowTone = (lit: boolean) => (lit ? "border-muted-foreground bg-muted text-foreground" : "border-border text-muted-foreground");
const BOX = "absolute top-(--box-y) left-(--box-x) flex h-(--box-h) w-(--box-w) -translate-x-1/2 -translate-y-1/2 items-center justify-center gap-1.5 rounded-lg border border-border bg-background px-1.5 text-xs font-medium text-foreground hover:bg-interactive-hover focus-visible:bg-interactive-hover";

const BOX_HEIGHT = `${GRAPH_NODE_HEIGHT}px`;

/**
 * Who has said something to whom, up to one step. Nothing in it moves between
 * steps: a step only changes which boxes and line are lit.
 */
export function SwarmGraph({ swarm, updates, position, wide, gone, orchestratorAgent, onPick, onOpen }: {
	swarm: Swarm;
	updates: SwarmUpdate[];
	position: number;
	wide: boolean;
	gone: readonly string[];
	orchestratorAgent?: string;
	/** A worker box picks its row in the list. */
	onPick: (sessionId: string) => void;
	/** The orchestrator, and each row where a list stands in for the graph, open their chat. */
	onOpen: (sessionId: string) => void;
}) {
	const { t } = useTranslation();
	const id = useId();
	const root = useRef<HTMLDivElement>(null);
	const [width, setWidth] = useState(360);
	const workers = swarm.workers.filter((worker) => worker.sessionId && !gone.includes(worker.sessionId));
	const boxed = workers.length <= GRAPH_MAX_WORKERS;
	useLayoutEffect(() => {
		const element = root.current;
		if (!element) return;
		const measure = () => element.clientWidth && setWidth(element.clientWidth);
		const observer = new ResizeObserver(measure);
		observer.observe(element);
		measure();
		return () => observer.disconnect();
	}, [boxed]);

	const nodeOf = (sessionId: string) => {
		if (workers.some((worker) => worker.sessionId === sessionId)) return sessionId;
		// The session that sent the goal and a deleted one have no box.
		return isSwarmOrchestrator(swarm, sessionId) ? HUB : undefined;
	};
	/** A step with no receiver lights only who spoke. */
	const step = updates[position];
	const speaker = step && nodeOf(step.from.sessionId);
	const receiver = step?.to && nodeOf(step.to.sessionId);
	const lit = new Set([speaker, receiver]);

	// A worker's box appears with its first line.
	const firstSeen = new Map<string, number>();
	const pairs = new Map<string, [string, string, number]>();
	updates.forEach((update, index) => {
		for (const party of [update.from, update.to]) if (party && !firstSeen.has(party.sessionId)) firstSeen.set(party.sessionId, index);
		if (index > position || !update.to) return;
		const from = nodeOf(update.from.sessionId);
		const to = nodeOf(update.to.sessionId);
		if (!from || !to || from === to) return;
		const key = `${from}>${to}`;
		pairs.set(key, [from, to, (pairs.get(key)?.[2] ?? 0) + 1]);
	});
	const present = (sessionId: string) => (firstSeen.get(sessionId) ?? 0) <= position;
	const openOrchestrator = t("swarm.replay.openChat", { ...VALUES_AS_TYPED, name: t("swarm.orchestrator") });

	// The list stands as long as the graph would not fit, and follows the step.
	const list = useRef<HTMLDivElement>(null);
	useLayoutEffect(() => {
		const element = list.current;
		if (!element) return;
		const row = element.querySelector<HTMLElement>(":scope > [data-on=true]");
		element.scrollTop = row ? Math.max(0, row.offsetTop + row.offsetHeight - element.clientHeight) : 0;
	}, [position, boxed]);

	if (!boxed) {
		const atWorker = workers.some((worker) => lit.has(worker.sessionId));
		const between = speaker !== HUB && receiver !== undefined && receiver !== HUB;
		const toOrchestrator = receiver === HUB && speaker !== HUB;
		const boxes = workers.filter((worker) => present(worker.sessionId!));
		return (
			<div ref={list} role="group" aria-label={t("swarm.replay.connections")} className="board-scrollbar relative flex max-h-60 flex-col overflow-y-auto">
				<div className="sticky top-0 z-10 shrink-0 bg-background" data-on={!atWorker}>
					<Pressable className={cn(ROW, rowTone(!atWorker))} aria-label={openOrchestrator} data-lit={!atWorker} onClick={() => onOpen(swarm.recipientSessionId)}>
						{orchestratorAgent ? <AgentAvatar decorative provider={orchestratorAgent} className="size-icon-md shrink-0" /> : <Users aria-hidden="true" className="size-icon-sm shrink-0" />}
						{t("swarm.orchestrator")}
					</Pressable>
				</div>
				{boxes.map((worker, at) => {
					const on = lit.has(worker.sessionId);
					return (
						<div
							key={worker.sessionId}
							data-on={on}
							className={cn("relative ml-4 flex shrink-0 items-center pt-1.5 before:absolute before:top-0 before:left-0 before:border-l before:border-border", at === boxes.length - 1 ? "before:bottom-1/2" : "before:bottom-0")}
						>
							{/* The arm points the way the step went. */}
							<span aria-hidden="true" data-up={on && toOrchestrator} className={cn("relative flex h-4 w-7 shrink-0 items-center justify-end", on ? "text-foreground" : "text-muted-foreground", on && toOrchestrator && "rotate-180")}>
								<span className="absolute top-1/2 right-1.5 left-0 border-t border-current" />
								{between ? null : <ChevronRight className="size-icon-sm" />}
							</span>
							<Pressable className={cn(ROW, rowTone(on))} aria-label={t("swarm.replay.openChat", { ...VALUES_AS_TYPED, name: worker.name })} data-lit={on} onClick={() => onOpen(worker.sessionId!)}>
								<AgentAvatar decorative provider={worker.agent ?? ""} className="size-icon-md shrink-0" />
								<span className="min-w-0 truncate" title={worker.name}>{worker.name}</span>
							</Pressable>
						</div>
					);
				})}
			</div>
		);
	}

	const layout = graphLayout(workers.length, width, wide);
	const index = new Map(workers.map((worker, at) => [worker.sessionId!, at]));
	const current = speaker && receiver ? `${speaker}>${receiver}` : undefined;
	const edges = [...pairs.entries()]
		// The step's own line is drawn last, over the others.
		.sort(([a], [b]) => Number(a === current) - Number(b === current))
		.map(([key, [from, to, count]]) => ({
			key,
			count,
			d: from === HUB ? hubEdge(layout, index.get(to)!, false) : to === HUB ? hubEdge(layout, index.get(from)!, true) : peerEdge(layout, index.get(from)!, index.get(to)!),
		}));
	return (
		<div ref={root} role="group" aria-label={t("swarm.replay.connections")} className="relative h-(--graph-h) w-full shrink-0" style={{ "--graph-h": `${layout.height}px` } as CSSProperties}>
			<svg aria-hidden="true" className="absolute inset-0 size-full overflow-visible">
				<defs>
					{[false, true].map((active) => (
						<marker key={String(active)} id={`${id}${active}`} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto" markerUnits="userSpaceOnUse">
							<path d="M0 0 L10 5 L0 10Z" className={active ? "fill-status-working" : "fill-passive"} />
						</marker>
					))}
				</defs>
				{edges.map(({ key, count, d }) => {
					const active = key === current;
					return (
						<path
							key={key}
							d={d}
							data-pair={key}
							data-active={active}
							fill="none"
							strokeWidth={Math.min(2.5, 1.25 + Math.log2(count) * 0.5)}
							className={active ? "stroke-status-working" : "stroke-passive"}
							markerEnd={`url(#${id}${active})`}
						/>
					);
				})}
			</svg>
			<Pressable
				className={cn(BOX, lit.has(HUB) && "border-status-working")}
				style={{ "--box-x": `${layout.hub.x}px`, "--box-y": `${layout.hub.y}px`, "--box-w": `${layout.hubWidth}px`, "--box-h": BOX_HEIGHT } as CSSProperties}
				aria-label={openOrchestrator}
				data-lit={lit.has(HUB)}
				onClick={() => onOpen(swarm.recipientSessionId)}
			>
				<Users aria-hidden="true" className="size-icon-sm shrink-0" />
				<span className="min-w-0 truncate">{t("swarm.feed.orchestrator")}</span>
			</Pressable>
			{workers.map((worker, at) =>
				present(worker.sessionId!) ? (
					<Pressable
						key={worker.sessionId}
						className={cn(BOX, lit.has(worker.sessionId) && "border-status-working")}
						style={{ "--box-x": `${layout.nodes[at]!.x}px`, "--box-y": `${layout.nodes[at]!.y}px`, "--box-w": `${layout.nodeWidth}px`, "--box-h": BOX_HEIGHT } as CSSProperties}
						aria-label={t("swarm.replay.showWorker", { ...VALUES_AS_TYPED, name: worker.name })}
						title={worker.name}
						data-lit={lit.has(worker.sessionId)}
						onClick={() => onPick(worker.sessionId!)}
					>
						<AgentAvatar decorative provider={worker.agent ?? ""} className="size-icon-md shrink-0" />
						<span className="line-clamp-2 min-w-0 wrap-anywhere">{worker.name}</span>
					</Pressable>
				) : null,
			)}
		</div>
	);
}
