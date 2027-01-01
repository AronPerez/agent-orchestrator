import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight, Pause, Play } from "@/components/app-icons";
import { cn } from "../../lib/utils";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { EmptyState } from "../EmptyState";
import { SessionActivityGlyph } from "../SessionMarkerGlyph";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { patchSwarmView, swarmConversations, swarmUpdates, useSwarmView } from "./swarm-feed";
import { SwarmFeedError, SwarmRoute, useSwarmEntryWords } from "./SwarmEntryParts";
import { SwarmFleet, swarmMember } from "./SwarmFleet";
import type { Swarm } from "./swarm-record";
import type { SwarmFeedState } from "./useSwarmFeed";

/** How long one step stays while playing. */
export const REPLAY_STEP_MS = 1_350;
const REPLAY_SPEEDS = [1, 2, 4, 8] as const;

/** In a phone-width window everything to touch is at least 44px, the drawing's cards and buttons included. */
const TOUCH = "max-md:[&_button]:min-h-11 max-md:[&_button]:min-w-11 max-md:[&_input]:h-11";

const NOBODY: ReadonlySet<string> = new Set();

/** One line above the steps, or in their place while there are none. */
function ReplayNotice({ busy, blank, children }: { busy?: boolean; blank?: boolean; children: ReactNode }) {
	return (
		<div role="status" className={cn("flex flex-wrap items-center justify-center gap-2 text-center text-control text-muted-foreground", blank && "px-6 py-8")}>
			{busy ? <SessionActivityGlyph state="working" /> : null}
			{children}
		</div>
	);
}

/** The swarm's team, and its lines one at a time. */
export function SwarmReplay({ swarm, feed, viewKey, gone, waiting, onShowLatest }: {
	swarm: Swarm;
	feed: SwarmFeedState;
	viewKey: string;
	/** Deleted sessions, which have no card. */
	gone: readonly string[];
	/** Who needs the person now. */
	waiting: ReadonlySet<string>;
	/** Puts a picked worker back and follows the newest. */
	onShowLatest: () => void;
}) {
	const { t } = useTranslation();
	const words = useSwarmEntryWords(swarm);
	const view = useSwarmView(viewKey);
	const { at } = view;
	// A worker deleted since it was picked has no card to put back.
	const picked = view.picked && !gone.includes(view.picked) ? view.picked : undefined;
	const [playing, setPlaying] = useState(false);
	const speed = view.speed ?? 1;
	const updates = swarmUpdates(swarm, feed.entries);
	const held = at === undefined ? -1 : updates.findIndex((update) => update.id === at);
	const last = updates.length - 1;
	const standing = held < 0 ? last : held;
	const latest = picked ? updates.findLastIndex((update) => [update.from, update.to].some((party) => swarmMember(swarm, party?.sessionId) === picked)) : undefined;
	/** A picked worker shows its own latest message, and none where it has none. */
	const silent = latest === -1;
	const position = latest === undefined || silent ? standing : latest;
	const step = updates[position];
	const conversation = step && swarmConversations(swarm, updates).find((item) => item.updates.some((update) => update.id === step.id));

	// The newest is followed, not held, so that a new line moves a replay standing at the end.
	const seek = (index: number) => patchSwarmView(viewKey, { at: index >= last ? undefined : updates[index]!.id, picked: undefined, ...(index >= last ? { anchor: undefined } : {}) });
	// Named, so that a re-read, an older page or another redraw does not start the step over.
	const next = position + 1 >= last ? undefined : updates[position + 1]!.id;
	const atEnd = position >= last;
	useEffect(() => {
		if (!playing) return;
		if (atEnd) {
			setPlaying(false);
			return;
		}
		const timer = setTimeout(() => patchSwarmView(viewKey, { at: next }), REPLAY_STEP_MS / speed);
		return () => clearTimeout(timer);
	}, [playing, atEnd, next, viewKey, speed]);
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
	// Its message may be on an older page still on its way.
	const nothingSaid = feed.hasEarlier && !feed.earlierStopped ? "swarm.replay.loading" : swarm.state === "open" ? "swarm.replay.empty" : "swarm.replay.none";
	const newest = at === undefined || held < 0;
	const live = newest && !picked;
	return (
		<div className={cn("flex min-w-0 flex-1 flex-col gap-2", TOUCH)}>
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
					disabled={updates.length < 2}
					onClick={() => {
						if (!playing) seek(position === last ? 0 : position);
						setPlaying(!playing);
					}}
				>
					{playing ? <Pause aria-hidden="true" className="size-icon-sm" /> : <Play aria-hidden="true" className="size-icon-sm" />}
				</Button>
				<Button size="sm" type="button" variant="quiet" disabled={updates.length < 2} aria-label={t("swarm.replay.speed", { speed })} onClick={() => patchSwarmView(viewKey, { speed: REPLAY_SPEEDS[(REPLAY_SPEEDS.indexOf(speed) + 1) % REPLAY_SPEEDS.length]! })}>
					{speed}×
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
					onKeyDown={(event) => {
						if (!event.shiftKey || (event.key !== "ArrowLeft" && event.key !== "ArrowRight")) return;
						event.preventDefault();
						move(Math.max(0, Math.min(last, position + (event.key === "ArrowRight" ? 10 : -10))));
					}}
				/>
				<Button size="sm" type="button" variant="quiet" aria-pressed={live} onClick={() => move(last)}>
					{t(swarm.state === "open" ? "swarm.replay.live" : "swarm.replay.latest")}
				</Button>
			</div>
			<SwarmFleet
				swarm={swarm}
				step={silent ? undefined : step}
				gone={gone}
				waiting={newest ? waiting : NOBODY}
				picked={picked}
				onPick={(sessionId) => {
					setPlaying(false);
					patchSwarmView(viewKey, { picked: sessionId === picked ? undefined : sessionId, anchor: undefined });
				}}
			/>
			<div className="flex flex-col gap-1.5" aria-live={playing ? "off" : "polite"}>
				<div className="flex items-center justify-between gap-1">
					<Button size="icon-sm" type="button" variant="quiet" disabled={position === 0} aria-label={t("swarm.replay.previous")} onClick={() => move(position - 1)}>
						<ChevronLeft aria-hidden="true" className="size-icon-sm" />
					</Button>
					{picked ? (
						<span className="flex min-w-0 items-center gap-1 text-xs text-muted-foreground">
							<span className="min-w-0 truncate">{words.name({ sessionId: picked })}</span>
							<Button size="sm" type="button" variant="quiet" onClick={onShowLatest}>
								{t("swarm.fleet.showLatest")}
							</Button>
						</span>
					) : (
						<span className="min-w-0 text-center text-xs text-muted-foreground tabular-nums">
							{`${position + 1} / ${updates.length}`}
						</span>
					)}
					<Button size="icon-sm" type="button" variant="quiet" disabled={position === last} aria-label={t("swarm.replay.next")} onClick={() => move(position + 1)}>
						<ChevronRight aria-hidden="true" className="size-icon-sm" />
					</Button>
				</div>
				{/* The same height for every step, so that the buttons above stay under the pointer. */}
				<div key={silent ? picked : step.id} className="board-scrollbar flex h-28 flex-col gap-1.5 overflow-y-auto">
					{silent ? (
						<p className="text-sm text-muted-foreground">{t(nothingSaid)}</p>
					) : (
						<>
							{conversation ? (
								<Pressable className="flex items-center gap-1.5 text-left max-md:min-h-11" onClick={() => patchSwarmView(viewKey, { tab: "updates", filter: undefined, open: conversation.key, anchor: step.id })}>
									<span className="flex min-w-0 flex-1 flex-col gap-1.5">
										<SwarmRoute from={words.name(step.from)} to={step.to && words.name(step.to)} />
										<span className="text-sm whitespace-pre-wrap text-foreground wrap-anywhere">{words.text(step)}</span>
									</span>
									<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0" />
								</Pressable>
							) : (
								<><SwarmRoute from={words.name(step.from)} to={step.to && words.name(step.to)} /><p className="text-sm whitespace-pre-wrap text-foreground wrap-anywhere">{words.text(step)}</p></>
							)}
						</>
					)}
				</div>
			</div>
		</div>
	);
}
