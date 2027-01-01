import { useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { Bot, Workflow } from "@/components/app-icons";
import { cn } from "../../lib/utils";
import { AgentAvatar } from "../AgentAvatar";
import { FleetCanvas, type FleetCanvasCard } from "../FleetCanvas";
import { Pressable } from "../ui/pressable";
import { isSwarmOrchestrator, type SwarmUpdate } from "./swarm-feed";
import type { Swarm } from "./swarm-record";

/** Above this many workers the drawing gives way to a list. */
const MAX_DRAWN_WORKERS = 8;
/** Takes the height left in the tab, and never less than this. */
const AREA = "min-h-0 shrink-0 grow basis-70 rounded-lg border border-border";
const NO_STACKS = new Map();
const nothing = () => {};

/** Whose card a session's words belong to. The session that sent the goal has none. */
export function swarmMember(swarm: Swarm, sessionId?: string) {
	if (sessionId === undefined) return undefined;
	return isSwarmOrchestrator(swarm, sessionId) ? swarm.recipientSessionId : sessionId;
}

/** The team as Fleet draws it. A step marks who spoke and who was spoken to; nothing else changes with it. */
export function SwarmFleet({ swarm, step, gone, waiting, picked, onPick }: {
	swarm: Swarm;
	step?: SwarmUpdate;
	/** Deleted sessions, which have no card. */
	gone: readonly string[];
	/** Who needs the person now; empty while an earlier step shows. */
	waiting: ReadonlySet<string>;
	picked?: string;
	onPick: (sessionId: string) => void;
}) {
	const { t } = useTranslation();
	const area = useRef<HTMLDivElement>(null);
	const hub = swarm.recipientSessionId;
	const workers = swarm.workers.flatMap(({ sessionId, name, agent }) => (sessionId && sessionId !== hub && !gone.includes(sessionId) ? [{ key: sessionId, name, agent }] : []));
	const drawn = workers.length <= MAX_DRAWN_WORKERS;
	const sender = swarmMember(swarm, step?.from.sessionId);
	const receiver = swarmMember(swarm, step?.to?.sessionId);
	// The team does not always fit: what the step is about comes into view, the worker before the orchestrator.
	const shown = picked ?? (receiver && receiver !== hub ? receiver : sender);
	useLayoutEffect(() => {
		const list = area.current;
		const row = drawn ? null : list?.querySelector<HTMLElement>("[data-shown=true]");
		if (!list || !row) return;
		const lowest = row.offsetTop;
		const highest = row.offsetTop + row.offsetHeight - list.clientHeight;
		if (list.scrollTop > lowest) list.scrollTop = lowest;
		else if (list.scrollTop < highest) list.scrollTop = highest;
	}, [shown, step?.id, drawn]);

	const members = [{ key: hub, name: t("swarm.feed.orchestrator"), agent: undefined }, ...workers];
	if (!drawn) {
		return (
			<div ref={area} role="group" aria-label={t("swarm.replay.connections")} className={cn("board-scrollbar relative overflow-y-auto p-1", AREA)}>
				{members.map(({ key, name, agent }) => {
					const part = key === sender ? t("swarm.fleet.sender") : key === receiver ? t("swarm.fleet.recipient") : undefined;
					return (
						<Pressable
							key={key}
							aria-pressed={key === picked}
							data-shown={key === shown}
							className={cn("flex min-h-control-form w-full min-w-0 items-center gap-2 rounded-md px-2 text-control font-medium text-foreground hover:bg-interactive-hover focus-visible:bg-interactive-hover", part && "bg-muted", key === picked && "bg-logo-accent-text/10 hover:bg-logo-accent-text/10")}
							onClick={() => onPick(key)}
						>
							{key === hub ? <Workflow aria-hidden="true" className="size-icon-md shrink-0" /> : <AgentAvatar decorative provider={agent ?? ""} className="size-icon-md shrink-0" />}
							<span className="min-w-0 truncate" title={name}>{name}</span>
							{part ? <span className="ml-auto shrink-0 text-xs font-normal text-muted-foreground">{part}</span> : null}
						</Pressable>
					);
				})}
			</div>
		);
	}

	const cards = members.map(({ key, name }): FleetCanvasCard => {
		const asks = key === sender && step?.kind === "question";
		const part = asks ? t("swarm.fleet.askedYou") : key === sender ? t("swarm.fleet.sent") : key === receiver ? t("swarm.fleet.received") : undefined;
		const needsYou = waiting.has(key) && !asks ? t("decisions.state.needsYou") : undefined;
		const role = key === hub ? t("chat.background.workers", { count: workers.length }) : t("settings.models.workerRole");
		const caption = part || needsYou ? [part, needsYou].filter((fact) => fact !== undefined) : [role];
		const Icon = key === hub ? Workflow : Bot;
		return {
			key,
			parentKey: key === hub ? undefined : hub,
			team: key === hub,
			session: true,
			label: [name, ...caption].join(" · "),
			title: name,
			caption,
			icon: <Icon aria-hidden="true" className="size-icon-md" />,
			iconClassName: cn(part && "text-logo-accent-text", key === sender && "bg-logo-accent-text/15"),
			marked: part !== undefined,
		};
	});
	return (
		<div ref={area} className={cn("flex overflow-hidden", AREA)}>
			<FleetCanvas
				cards={cards}
				label={t("swarm.replay.connections")}
				selectedKey={picked}
				shownKey={shown ?? hub}
				viewKey={cards.map((card) => card.key).join(" ")}
				direction="down"
				movable={false}
				frameRef={area}
				onPick={onPick}
				onOpen={onPick}
				stackView={() => ({ label: "", dotClassName: "" })}
				heldStacks={NO_STACKS}
				onHoldStacks={nothing}
				onMove={nothing}
				onMoveBlocked={nothing}
				onReach={nothing}
				onDetach={nothing}
				onToggle={nothing}
			/>
		</div>
	);
}
