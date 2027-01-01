import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight, Pause, Play } from "@/components/app-icons";
import { cn } from "../../lib/utils";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { EmptyState } from "../EmptyState";
import { SessionActivityGlyph } from "../SessionMarkerGlyph";
import { Button } from "../ui/button";
import { patchSwarmView, swarmUpdates, useSwarmView } from "./swarm-feed";
import { SwarmFeedError, SwarmRoute, useSwarmEntryWords } from "./SwarmEntryParts";
import { SwarmGraph } from "./SwarmGraph";
import type { Swarm } from "./swarm-record";
import type { SwarmFeedState } from "./useSwarmFeed";

/** How long one step stays while playing. */
export const REPLAY_STEP_MS = 1_550;

/** In a phone-width window everything to touch is at least 44px, the graph's list included. */
const TOUCH = "max-md:[&_button]:min-h-11 max-md:[&_button]:min-w-11 max-md:[&_input]:h-11";

/** One line above the steps, or in their place while there are none. */
function ReplayNotice({ busy, blank, children }: { busy?: boolean; blank?: boolean; children: ReactNode }) {
	return (
		<div role="status" className={cn("flex flex-wrap items-center justify-center gap-2 text-center text-control text-muted-foreground", blank && "px-6 py-8")}>
			{busy ? <SessionActivityGlyph state="working" /> : null}
			{children}
		</div>
	);
}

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
	const held = at === undefined ? -1 : updates.findIndex((update) => update.id === at);
	const last = updates.length - 1;
	const position = held < 0 ? last : held;
	const step = updates[position];

	// The newest is followed, not held, so that a new line moves a replay standing at the end.
	const seek = (index: number) => patchSwarmView(viewKey, { at: index >= last ? undefined : updates[index]!.id });
	// Named, so that a re-read, an older page or another redraw does not start the step over.
	const next = position + 1 >= last ? undefined : updates[position + 1]!.id;
	const atEnd = position >= last;
	useEffect(() => {
		if (!playing) return;
		if (atEnd) {
			setPlaying(false);
			return;
		}
		const timer = setTimeout(() => patchSwarmView(viewKey, { at: next }), REPLAY_STEP_MS);
		return () => clearTimeout(timer);
	}, [playing, atEnd, next, viewKey]);
	const move = (index: number) => {
		setPlaying(false);
		seek(index);
	};

	const retry = (
		<Button size="sm" type="button" variant="secondary" onClick={feed.retry}>
			{t("decisions.retry")}
		</Button>
	);
	const missing = feed.reportsMissing ? <ReplayNotice>{t("swarm.replay.missing")}</ReplayNotice> : null;
	if (!feed.loaded || !step) {
		if (feed.failed || feed.earlierStopped) {
			return <EmptyState role="alert" className={cn("px-6 py-8", TOUCH)} title={t("swarm.replay.failed")} description={t("swarm.replay.failedHint")} actions={retry} />;
		}
		if (!feed.loaded || feed.hasEarlier) return <ReplayNotice busy blank>{t("swarm.replay.loading")}</ReplayNotice>;
		const open = swarm.state === "open";
		return (
			<div className="flex flex-col gap-2">
				{missing}
				<EmptyState role="status" className="px-6 py-8" title={t(open ? "swarm.replay.empty" : "swarm.replay.none")} description={open ? t("swarm.replay.emptyHint") : undefined} />
			</div>
		);
	}
	const time = words.time(step);
	const kind = words.kind(step);
	const live = at === undefined || held < 0;
	return (
		<div className={cn("flex min-w-0 flex-col gap-2", TOUCH)}>
			{feed.earlierStopped ? (
				<ReplayNotice>
					{t("swarm.replay.stopped")}
					{retry}
				</ReplayNotice>
			) : feed.failed ? (
				<SwarmFeedError feed={feed} />
			) : feed.hasEarlier ? (
				<ReplayNotice busy>{t("swarm.replay.loadingEarlier", { ...VALUES_AS_TYPED, loaded: updates.length })}</ReplayNotice>
			) : (
				missing
			)}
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
