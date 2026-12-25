import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight, Pause, Play } from "@/components/app-icons";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { Button } from "../ui/button";
import { Spinner } from "../ui/spinner";
import { patchSwarmView, swarmUpdates, useSwarmView } from "./swarm-feed";
import { SwarmFeedError, SwarmRoute, useSwarmEntryWords } from "./SwarmEntryParts";
import { SwarmGraph } from "./SwarmGraph";
import type { Swarm } from "./swarm-record";
import type { SwarmFeedState } from "./useSwarmFeed";

/** How long one step stays while playing. */
export const REPLAY_STEP_MS = 1_550;

/** The swarm's lines one at a time, over who has talked to whom. */
export function SwarmReplay({ swarm, feed, viewKey, wide, gone, orchestratorAgent, onPick, onOpen }: {
	swarm: Swarm;
	feed: SwarmFeedState;
	viewKey: string;
	wide: boolean;
	/** Deleted sessions, which have no box. */
	gone: readonly string[];
	orchestratorAgent?: string;
	onPick: (sessionId: string) => void;
	onOpen: (sessionId: string) => void;
}) {
	const { t } = useTranslation();
	const words = useSwarmEntryWords(swarm);
	const { at } = useSwarmView(viewKey);
	const [playing, setPlaying] = useState(false);
	const updates = swarmUpdates(swarm, feed.entries);
	// The count is of every line, so the older pages are read before anything shows.
	const reading = !feed.failed && (!feed.loaded || feed.hasEarlier);
	const held = at === undefined ? -1 : updates.findIndex((update) => update.id === at);
	const last = updates.length - 1;
	const position = held < 0 ? last : held;
	const step = updates[position];

	// The newest is followed, not held, so that a new line moves a replay standing at the end.
	const seek = (index: number) => patchSwarmView(viewKey, { at: index >= last ? undefined : updates[index]!.id });
	// Named, so that a re-read or another redraw does not start the step over.
	const next = position + 1 >= last ? undefined : updates[position + 1]!.id;
	useEffect(() => {
		if (!playing) return;
		if (position >= last) {
			setPlaying(false);
			return;
		}
		const timer = setTimeout(() => patchSwarmView(viewKey, { at: next }), REPLAY_STEP_MS);
		return () => clearTimeout(timer);
	}, [playing, position, last, next, viewKey]);
	const move = (index: number) => {
		setPlaying(false);
		seek(index);
	};

	if (reading) {
		return (
			<div className="flex justify-center py-6" role="status" aria-label={t("common.loading")}>
				<Spinner />
			</div>
		);
	}
	const gaps = feed.reportsMissing ? <p className="border-t border-border pt-1.5 text-xs text-muted-foreground">{t("swarm.feed.gaps")}</p> : null;
	if (!step) {
		return (
			<div className="flex flex-col gap-2">
				<SwarmFeedError feed={feed} />
				{gaps}
			</div>
		);
	}
	const time = words.time(step);
	const kind = words.kind(step);
	const live = at === undefined || held < 0;
	return (
		<div className="flex min-w-0 flex-col gap-2">
			<SwarmFeedError feed={feed} />
			<div className="flex items-center gap-2">
				<Button
					size="icon-sm"
					type="button"
					variant="ghost"
					aria-label={t(playing ? "swarm.replay.pause" : "swarm.replay.play")}
					onClick={() => {
						if (!playing && position === last) seek(0);
						setPlaying(!playing);
					}}
				>
					{playing ? <Pause aria-hidden="true" className="size-icon-sm" /> : <Play aria-hidden="true" className="size-icon-sm" />}
				</Button>
				<input
					type="range"
					className="min-w-0 flex-1 accent-foreground"
					min={0}
					max={last}
					value={position}
					aria-label={t("swarm.replay.position")}
					aria-valuetext={t("swarm.replay.positionText", { ...VALUES_AS_TYPED, current: position + 1, total: updates.length, time })}
					onChange={(event) => move(Number(event.target.value))}
				/>
				<Button size="sm" type="button" variant="quiet" aria-pressed={live} onClick={() => move(last)}>
					{t(swarm.state === "open" ? "swarm.replay.live" : "swarm.replay.latest")}
				</Button>
			</div>
			<SwarmGraph swarm={swarm} updates={updates} position={position} wide={wide} gone={gone} orchestratorAgent={orchestratorAgent} onPick={onPick} onOpen={onOpen} />
			{gaps}
			<div className="flex flex-col gap-1.5 border-t border-border pt-2" aria-live={playing ? "off" : "polite"}>
				<div className="flex items-center justify-between gap-1">
					<Button size="icon-sm" type="button" variant="quiet" disabled={position === 0} aria-label={t("swarm.replay.previous")} onClick={() => move(position - 1)}>
						<ChevronLeft aria-hidden="true" className="size-icon-sm" />
					</Button>
					<span className="min-w-0 text-center text-xs text-muted-foreground tabular-nums">
						{[`${position + 1} / ${updates.length}`, kind, time].filter(Boolean).join(" · ")}
					</span>
					<Button size="icon-sm" type="button" variant="quiet" disabled={position === last} aria-label={t("swarm.replay.next")} onClick={() => move(position + 1)}>
						<ChevronRight aria-hidden="true" className="size-icon-sm" />
					</Button>
				</div>
				<SwarmRoute from={words.name(step.from)} to={step.to && words.name(step.to)} />
				<p className="text-sm whitespace-pre-wrap text-foreground wrap-anywhere">{words.text(step)}</p>
			</div>
		</div>
	);
}
