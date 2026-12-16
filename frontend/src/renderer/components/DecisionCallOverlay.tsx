import { useQuery } from "@tanstack/react-query";
import { useNavigate, useRouter } from "@tanstack/react-router";
import type { TFunction } from "i18next";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight } from "@/components/app-icons";
import { useDecisionInbox } from "../hooks/useDecisionInbox";
import { decisionOpensHere } from "../lib/decision-inbox";
import { afterLinkCommits, DecisionLeaveProvider, type DecisionLeave } from "../lib/decision-leave";
import {
	decisionPeersKey,
	fetchDecisionPeers,
	linkNoticeKey,
	linksToAnnounce,
	peerAddress,
	rememberShownLinks,
	type DecisionPeer,
} from "../lib/decision-sync";
import { formatNudgeDay } from "../lib/nudges/format";
import { useDecisionOverlayStore } from "../stores/decision-overlay-store";
import { useUiStore } from "../stores/ui-store";
import { DecisionCallPanel } from "./DecisionCallPanel";
import { DecisionDraftScope, DiscardDraftDialog } from "./DecisionDraftScope";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog";

/**
 * Where a request to leave the open call wants to go: another call, the Decisions page, away, or
 * wherever a link inside the call (a session, a file, another decision) opens.
 */
type Leave =
	| { kind: "call"; id: string }
	| { kind: "page" }
	| { kind: "close" }
	| { kind: "link"; open: () => boolean | void };

/**
 * A decision call laid over whatever the person was doing, opened from the
 * bell. It holds the same view the Decisions page shows, steps through the
 * calls that wait, and after an answer moves on to the next one, closing
 * after the last. Leaving a call whose note was not sent asks first.
 */
export function DecisionCallOverlay({
	waitingIds,
	openId,
	onOpenIdChange,
	returnFocus,
}: {
	/** The calls that wait, longest-waiting first, that this computer can open. */
	waitingIds: readonly string[];
	/** The call showing; undefined closes the overlay. */
	openId: string | undefined;
	onOpenIdChange: (id: string | undefined) => void;
	/** Where focus goes when the overlay closes, while it is still on screen; otherwise the page's own bell. */
	returnFocus?: HTMLElement | null;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const { history } = useRouter();
	const hasDraft = useRef(false);
	// A link's navigation the page underneath has not let through yet. Another call, closing, or
	// another link makes it irrelevant.
	const cancelLink = useRef<(() => void) | undefined>(undefined);
	useEffect(() => () => cancelLink.current?.(), [openId]);
	const [asking, setAsking] = useState<Leave | undefined>(undefined);
	const position = openId === undefined ? -1 : waitingIds.indexOf(openId);
	// Once answered, a call is no longer among those that wait: "next" is then the first still waiting.
	const previous = position > 0 ? waitingIds[position - 1] : undefined;
	const next = position >= 0 ? waitingIds[position + 1] : waitingIds.find((id) => id !== openId);

	const close = useCallback(() => {
		hasDraft.current = false;
		onOpenIdChange(undefined);
	}, [onOpenIdChange]);
	const go = useCallback((leave: Leave) => {
		cancelLink.current?.();
		if (leave.kind === "link") {
			// The link goes first: one that opens nothing (a file whose session is gone), or that the
			// page underneath refuses, leaves the call and its text.
			cancelLink.current = afterLinkCommits(history, leave.open, close);
			return;
		}
		if (leave.kind === "call") {
			hasDraft.current = false;
			onOpenIdChange(leave.id);
			return;
		}
		close();
		if (leave.kind === "page" && openId) void navigate({ to: "/decisions", search: { view: "needs", call: openId } });
	}, [close, history, navigate, onOpenIdChange, openId]);
	const leave = useCallback((target: Leave) => {
		if (hasDraft.current) setAsking(target);
		else go(target);
	}, [go]);
	// A link inside the call asks about unsent text as the overlay's own buttons do, opens, then closes the
	// overlay once the router has gone there; a link to the page already underneath closes it too.
	// Navigation the page behind starts on its own leaves the overlay and its text alone.
	const leaveForLink = useCallback<DecisionLeave>((open) => leave({ kind: "link", open }), [leave]);
	// After an answer the next waiting call takes this one's place; after the last one the overlay closes.
	const moveOn = useCallback(() => {
		const after = waitingIds.find((id) => id !== openId);
		go(after ? { kind: "call", id: after } : { kind: "close" });
	}, [go, openId, waitingIds]);

	return (
		<>
			<Dialog open={openId !== undefined} onOpenChange={(open) => { if (!open) leave({ kind: "close" }); }}>
				<DialogContent
					showCloseButton={false}
					aria-describedby={undefined}
					className="h-[min(52rem,calc(100vh-4rem))] max-w-[61rem] gap-0 overflow-hidden p-0 sm:w-[calc(100vw-4rem)]"
					onCloseAutoFocus={(event) => {
						event.preventDefault();
						const bell = returnFocus?.isConnected ? returnFocus : document.querySelector<HTMLElement>("[data-telemetry-id='topbar.notifications']");
						bell?.focus();
					}}
				>
					<div className="flex h-10 shrink-0 items-center gap-1 border-b border-border pl-4 pr-2">
						{/* It names the dialog; the call's own title stays its one heading. */}
						<DialogTitle asChild>
							<p className="mr-auto text-sm font-medium text-muted-foreground">
								{position >= 0 ? t("decisions.overlay.position", { index: position + 1, count: waitingIds.length }) : t("decisions.panelLabel")}
							</p>
						</DialogTitle>
						<Button type="button" size="icon-sm" variant="quiet" aria-label={t("decisions.overlay.previous")} disabled={!previous} onClick={() => previous && leave({ kind: "call", id: previous })}>
							<ChevronLeft aria-hidden="true" />
						</Button>
						<Button type="button" size="icon-sm" variant="quiet" aria-label={t("decisions.overlay.next")} disabled={!next} onClick={() => next && leave({ kind: "call", id: next })}>
							<ChevronRight aria-hidden="true" />
						</Button>
						<Button type="button" size="sm" variant="quiet" onClick={() => leave({ kind: "page" })}>{t("decisions.overlay.openOnPage")}</Button>
						<CloseButton aria-label={t("decisions.close")} size="icon-sm" onClick={() => leave({ kind: "close" })} />
					</div>
					{openId ? (
						<div className="min-h-0 flex-1">
							<DecisionDraftScope key={openId} onDraftChange={(dirty) => { hasDraft.current = dirty; }}>
								<DecisionLeaveProvider value={leaveForLink}>
									<DecisionCallPanel callId={openId} layout="page" onAnswered={moveOn} />
								</DecisionLeaveProvider>
							</DecisionDraftScope>
						</div>
					) : null}
				</DialogContent>
			</Dialog>
			<DiscardDraftDialog
				open={asking !== undefined}
				onConfirm={() => { if (asking) go(asking); }}
				onOpenChange={(open) => { if (!open) setAsking(undefined); }}
			/>
		</>
	);
}

/**
 * The one overlay, drawn by the shell so it outlives the bell: a page without a
 * bell does not close it or lose its text. The bell opens a call in it through
 * the store; the calls it steps through stay fresh while one is open.
 */
export function DecisionCallOverlayHost() {
	useDecisionLinkNotice();
	const openId = useDecisionOverlayStore((state) => state.openId);
	const returnFocus = useDecisionOverlayStore((state) => state.returnFocus);
	const setOpenId = useDecisionOverlayStore((state) => state.setOpenId);
	const inbox = useDecisionInbox(openId !== undefined);
	const waitingIds = useMemo(
		() => inbox.entries.filter((entry) => decisionOpensHere(entry, inbox.localStates)).map((entry) => entry.call.id),
		[inbox.entries, inbox.localStates],
	);
	return <DecisionCallOverlay waitingIds={waitingIds} openId={openId} onOpenIdChange={setOpenId} returnFocus={returnFocus} />;
}

/** A notice writes out this many links and counts the rest. */
const LINK_NOTICE_LINES = 3;

/** When a link was made, in the person's locale: "today at 3:41 PM", or a day such as "Dec 14". */
function linkedWhen(iso: string | null | undefined, locale: string, t: TFunction): string {
	if (!iso) return "";
	const at = new Date(iso);
	if (Number.isNaN(at.getTime())) return "";
	if (at.toDateString() !== new Date().toDateString()) return formatNudgeDay(iso, locale);
	return t("decisions.linkNotice.todayAt", { time: at.toLocaleTimeString(locale, { hour: "numeric", minute: "2-digit" }) });
}

/** One sentence for a link, and one more when it is not encrypted. */
function linkSentences(peer: DecisionPeer, locale: string, t: TFunction): string[] {
	const machine = peer.label || peer.hostId;
	const when = linkedWhen(peer.linkedAt, locale, t);
	const line = peer.direction === "outbound"
		? t("decisions.linkNotice.outbound", { machine, address: peerAddress(peer.url), when })
		: t("decisions.linkNotice.inbound", { machine, when });
	return peer.unencrypted ? [line, t("decisions.linkNotice.unencrypted", { machine })] : [line];
}

/**
 * Shows one notice for the decision sync links this computer has not shown
 * yet, in either direction: every existing link at the first launch, then each
 * new batch. What was shown is kept in the app's own storage. The person's own
 * link from the Sync decisions switch gives none.
 */
function useDecisionLinkNotice() {
	const { t, i18n } = useTranslation();
	const navigate = useNavigate();
	const showGlobalToast = useUiStore((state) => state.showGlobalToast);
	const openGlobalSettings = useUiStore((state) => state.openGlobalSettings);
	const peers = useQuery({ queryKey: decisionPeersKey(), queryFn: ({ signal }) => fetchDecisionPeers(signal) }).data;
	// What this window showed, so a storage that cannot be written does not repeat a notice on every sync.
	const shownHere = useRef(new Set<string>());
	useEffect(() => {
		if (!peers) return;
		const fresh = linksToAnnounce(peers).filter((peer) => !shownHere.current.has(linkNoticeKey(peer)));
		if (fresh.length === 0) return;
		// Unencrypted links first, so their warning is among the links written out.
		const ordered = [...fresh].sort((a, b) => Number(Boolean(b.unencrypted)) - Number(Boolean(a.unencrypted)));
		const sentences = ordered.slice(0, LINK_NOTICE_LINES).flatMap((peer) => linkSentences(peer, i18n.language, t));
		if (ordered.length > LINK_NOTICE_LINES) sentences.push(t("decisions.linkNotice.more", { count: ordered.length - LINK_NOTICE_LINES }));
		const outbound = fresh.some((peer) => peer.direction === "outbound");
		const keys = fresh.map(linkNoticeKey);
		showGlobalToast(
			fresh.length === 1 ? t("decisions.linkNotice.title") : t("decisions.linkNotice.titleMany", { count: fresh.length }),
			sentences.join(" "),
			{
				tone: "info",
				durationMs: 0,
				dismissible: true,
				dedupeKey: `decision-sync-links:${keys.join(",")}`,
				action: {
					label: t("decisions.linkNotice.review"),
					// The Decisions page's footer names inbound machines; outbound links live in Remote hosts.
					run: () => (outbound ? openGlobalSettings("remoteHosts") : void navigate({ to: "/decisions", search: {} })),
				},
			},
		);
		for (const key of keys) shownHere.current.add(key);
		rememberShownLinks(fresh, peers);
	}, [i18n.language, navigate, openGlobalSettings, peers, showGlobalToast, t]);
}
