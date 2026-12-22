import { useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { TriangleAlert } from "@/components/app-icons";
import { compareCards, type DecisionBoardModel, type DecisionCardModel, type DecisionLane } from "../lib/decision-board";
import { decisionSecondaryText, decisionStatusText } from "../lib/decision-card-text";
import type { DecisionSyncStatus } from "../lib/decision-sync";
import { formatRelativeTime } from "../lib/usage-format";
import { cn } from "../lib/utils";
import { shortSessionName } from "./DecisionReference";
import { DecisionStateDot, decisionStateLabel } from "./DecisionStateLabel";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "./ui/select";

const lanes: DecisionLane[] = ["needs_you", "in_progress", "decided", "done"];

function sourceKey({ call }: DecisionCardModel) {
	return JSON.stringify([call.machineLabel || call.hostId, call.ownerSessionId]);
}

type DecisionListProps = {
	model: DecisionBoardModel;
	selectedId?: string;
	filter?: DecisionLane;
	now: number;
	sync?: DecisionSyncStatus;
	onFilter: (lane?: DecisionLane) => void;
	onSelect: (id: string) => void;
	onKeep: (id: string) => void;
	keptIds: ReadonlySet<string>;
};

export function DecisionList({ model, selectedId, filter, now, sync, onFilter, onSelect, onKeep, keptIds }: DecisionListProps) {
	const { t } = useTranslation();
	const allStatesLabel = t("decisions.list.allStates");
	const hint = useId();
	const list = useRef<HTMLUListElement>(null);
	const picker = useRef<HTMLButtonElement>(null);
	const [focused, setFocused] = useState<string>();
	const { cards, hosts } = useMemo(() => {
		const groups: Record<DecisionLane, DecisionCardModel[]> = { needs_you: [], in_progress: [], decided: [], done: [] };
		const hosts = new Map<string, Set<string>>();
		for (const { card } of model.cardById.values()) {
			groups[card.lane].push(card);
			if (!card.call.hostId) continue;
			const key = sourceKey(card);
			const ids = hosts.get(key) ?? new Set<string>();
			ids.add(card.call.hostId);
			hosts.set(key, ids);
		}
		const cards = (filter ? [filter] : lanes).flatMap((lane) => groups[lane].sort(compareCards(lane)));
		return { cards, hosts };
	}, [filter, model]);
	const visible = (id?: string) => id && model.cardById.has(id) && (!filter || model.cardById.get(id)?.card.lane === filter);
	const tabStop = visible(focused) ? focused : visible(selectedId) ? selectedId : cards[0]?.id;
	useLayoutEffect(() => {
		if (selectedId) list.current?.querySelector<HTMLElement>("[aria-current=true]")?.scrollIntoView?.({ block: "nearest" });
	}, [selectedId]);
	useLayoutEffect(() => {
		if (!focused || focused === tabStop || document.activeElement !== document.body) return;
		(list.current?.querySelector<HTMLElement>("[tabindex='0']") ?? picker.current)?.focus();
	}, [focused, tabStop]);
	const move = (event: KeyboardEvent<HTMLUListElement>) => {
		const buttons = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>("[data-decision-row]"));
		const index = buttons.indexOf(event.target as HTMLButtonElement);
		if (index < 0) return;
		const next = event.key === "ArrowDown" ? index + 1 : event.key === "ArrowUp" ? index - 1
			: event.key === "Home" ? 0 : event.key === "End" ? buttons.length - 1 : undefined;
		if (next === undefined) return;
		event.preventDefault();
		buttons[next]?.focus();
	};
	return (
		<div className="flex min-h-0 flex-1 flex-col">
			<div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border px-3 py-2">
				<div className="min-w-0 rounded-(--radius-control) has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring">
					<Select value={filter ?? "all"} onValueChange={(value) => onFilter(lanes.find((lane) => lane === value))}>
						<SelectTrigger ref={picker} size="sm" aria-label={t("decisions.statesLabel")} data-decision-filter="" className="max-w-full">
							<SelectValue />
						</SelectTrigger>
						<SelectContent>
							<SelectItem value="all">{allStatesLabel}</SelectItem>
							{lanes.map((lane) => (
								<SelectItem key={lane} value={lane}>{decisionStateLabel(lane, t)}</SelectItem>
							))}
						</SelectContent>
					</Select>
				</div>
				<span role="status" className="text-caption text-muted-foreground tabular-nums">
					{t("decisions.countFor", { state: t("decisions.title"), count: cards.length })}
				</span>
				{!filter || filter === "done" ? (
					<span className="text-caption text-muted-foreground">{decisionStateLabel("done", t)} · {t("decisions.doneWindow")}</span>
				) : null}
			</div>
			{cards.length === 0 && filter ? (
				<div className="flex flex-col items-center gap-3 px-4 py-8 text-center">
					<p className="text-sm text-muted-foreground">{t("decisions.list.empty")}</p>
					<Button size="sm" variant="secondary" onClick={() => {
						picker.current?.focus();
						onFilter();
					}}>{allStatesLabel}</Button>
				</div>
			) : (
				<>
					<p id={hint} className="sr-only">{t("decisions.keyboardHint")} {t("decisions.tabs.keepHint")}</p>
					<ul
						ref={list}
						aria-label={t("decisions.tabs.list")}
						aria-describedby={hint}
						className="min-h-0 flex-1 divide-y divide-border overflow-auto overscroll-contain"
						onKeyDown={move}
						onBlur={(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setFocused(undefined); }}
					>
						{cards.map((card) => (
							<li key={card.id} className="has-focus-visible:outline-2 has-focus-visible:-outline-offset-2 has-focus-visible:outline-ring">
								<DecisionRow
									card={card}
									showHostId={(hosts.get(sourceKey(card))?.size ?? 0) > 1}
									now={now}
									sync={sync}
									selected={selectedId === card.id}
									kept={keptIds.has(card.id)}
									onKeep={onKeep}
									tabStop={card.id === tabStop}
									onFocus={setFocused}
									onSelect={onSelect}
								/>
							</li>
						))}
					</ul>
				</>
			)}
		</div>
	);
}

function DecisionRow({ card, showHostId, now, sync, selected, kept, tabStop, onFocus, onSelect, onKeep }: {
	card: DecisionCardModel;
	showHostId: boolean;
	now: number;
	sync?: DecisionSyncStatus;
	selected: boolean;
	kept: boolean;
	onKeep: (id: string) => void;
	tabStop: boolean;
	onFocus: (id: string) => void;
	onSelect: (id: string) => void;
}) {
	const { t, i18n } = useTranslation();
	const { call, lane } = card;
	const status = call.outcomeReason === "session_ended" ? t("decisions.closedBySessionEnd")
		: decisionStatusText(card.status, now, t, { sync, locale: i18n.language });
	const warning = card.status.kind === "pending" || card.status.kind === "no_session";
	const choice = card.secondary.kind === "who" ? "" : decisionSecondaryText(card.secondary, t);
	const owner = call.ownerSessionName ? shortSessionName(call.ownerSessionName) : call.ownerSessionId;
	const machine = call.machineLabel || call.hostId;
	const source = [
		call.projectName || call.projectId || t("decisions.noProject"),
		owner,
		machine,
		showHostId && machine !== call.hostId && call.hostId,
		owner !== call.ownerSessionId && call.ownerSessionId,
	].filter(Boolean).join(" · ");
	return (
		<Pressable
			data-decision-row={card.id}
			data-kept={kept || undefined}
			aria-current={selected || undefined}
			tabIndex={tabStop ? 0 : -1}
			onFocus={() => onFocus(card.id)}
			onClick={() => onSelect(card.id)}
			onDoubleClick={() => onKeep(card.id)}
			onKeyDown={(event) => {
				if (event.key === "Enter" && event.shiftKey) {
					event.preventDefault();
					onKeep(card.id);
				}
			}}
			className={cn(
				"flex w-full min-w-0 flex-col gap-1 px-3 py-2.5 hover:bg-interactive-hover",
				selected && "bg-interactive-active hover:bg-interactive-active",
				kept && "outline outline-border-strong -outline-offset-1",
			)}
		>
			<span className="flex w-full flex-wrap items-center justify-between gap-x-2 text-caption text-muted-foreground">
				<span className="inline-flex items-center gap-1.5"><DecisionStateDot state={lane} />{decisionStateLabel(lane, t)}</span>
				<time dateTime={card.sortAt} className="tabular-nums">{formatRelativeTime(card.sortAt, new Date(now), i18n.language)}</time>
			</span>
			<span className="w-full break-words text-control font-medium text-foreground">{card.title}</span>
			<span className="w-full break-words text-xs text-muted-foreground">{source}</span>
			{choice ? <span className="line-clamp-2 w-full break-words text-xs text-foreground">{t("decisions.chosenValue", { choice })}</span> : null}
			{lane !== "needs_you" && status ? (
				<span className={cn("w-full break-words text-xs", warning ? "font-medium text-foreground" : "text-muted-foreground")}>
					{warning ? <TriangleAlert aria-hidden="true" className="mr-1 inline size-icon-xs text-status-in-review" /> : null}{status}
				</span>
			) : null}
			{card.outsidePolicy ? <span className="text-xs font-medium text-foreground">{t("decisions.outsidePolicyShort")}</span> : null}
			{card.changedAfterClose ? <span className="text-xs font-medium text-foreground">{t("decisions.changedAfterClose")}</span> : null}
		</Pressable>
	);
}
