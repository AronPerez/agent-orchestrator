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
import { listRemoteHosts } from "../lib/remote-host-list";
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
	const go = useCallback((leave: Leave, discard = false) => {
		cancelLink.current?.();
		if (leave.kind === "link") {
			// The link goes first: one that opens nothing (a file whose session is gone), or that the
			// page underneath refuses, leaves the call and its text.
			cancelLink.current = afterLinkCommits(history, leave.open, () => {
				if (discard) window.dispatchEvent(new CustomEvent("decision-discard-notes", { detail: openId }));
				close();
			});
			return;
		}
		if (discard) window.dispatchEvent(new CustomEvent("decision-discard-notes", { detail: openId }));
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
					// oxlint-disable-next-line shadcn/no-arbitrary-values, shadcn/no-restyle -- The decision reader has its own flush toolbar and scrolling body inside a 52rem height cap with 4rem window clearance.
					className="h-[min(52rem,calc(100vh-4rem))] max-w-244 gap-0 overflow-hidden p-0 sm:w-[calc(100vw-4rem)]"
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
				onConfirm={() => { if (asking) go(asking, true); }}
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

const LINK_NOTICE_LINES = 3;
// The host ids the sync token route accepts; any other is left out of the command.
const COMMAND_HOST_ID = /^h_[A-Za-z0-9-]{1,120}$/;

function linkedWhen(iso: string | null | undefined, locale: string, t: TFunction): string {
	if (!iso) return "";
	const at = new Date(iso);
	if (Number.isNaN(at.getTime())) return "";
	if (at.toDateString() !== new Date().toDateString()) return formatNudgeDay(iso, locale);
	return t("decisions.linkNotice.todayAt", { time: at.toLocaleTimeString(locale, { hour: "numeric", minute: "2-digit" }) });
}

function linkSentences(peer: DecisionPeer, locale: string, t: TFunction): string[] {
	const machine = peer.label || peer.hostId;
	const when = linkedWhen(peer.linkedAt, locale, t);
	const address = peerAddress(peer.url);
	const line = peer.direction === "outbound"
		? t(when ? "decisions.linkNotice.outbound" : "decisions.linkNotice.outboundUndated", { machine, address, when })
		: t(when ? "decisions.linkNotice.inbound" : "decisions.linkNotice.inboundUndated", { machine, when });
	return peer.unencrypted ? [t("decisions.linkNotice.unencrypted", { machine }), line] : [line];
}

function removalSentence(only: DecisionPeer | undefined, saved: boolean, t: TFunction): string {
	if (!only) return t("decisions.linkNotice.removeMany");
	if (saved) return only.unencrypted ? t("decisions.linkNotice.encryptSaved") : t("decisions.linkNotice.removeSaved");
	if (!COMMAND_HOST_ID.test(only.hostId)) return t("decisions.linkNotice.removeMany");
	return only.unencrypted
		? t("decisions.linkNotice.encryptOne", { hostId: only.hostId })
		: t("decisions.linkNotice.removeOne", { hostId: only.hostId });
}

// One notice per batch of decision sync links this computer has not shown yet.
function useDecisionLinkNotice() {
	const { t, i18n } = useTranslation();
	const showGlobalToast = useUiStore((state) => state.showGlobalToast);
	const openGlobalSettings = useUiStore((state) => state.openGlobalSettings);
	const peers = useQuery({ queryKey: decisionPeersKey(), queryFn: ({ signal }) => fetchDecisionPeers(signal) }).data;
	// Stops repeats when the storage cannot be written.
	const shownHere = useRef(new Set<string>());
	useEffect(() => {
		if (!peers) return;
		const fresh = linksToAnnounce(peers).filter((peer) => !shownHere.current.has(linkNoticeKey(peer)));
		if (fresh.length === 0) return;
		const keys = fresh.map(linkNoticeKey);
		for (const key of keys) shownHere.current.add(key);
		void listRemoteHosts().catch(() => []).then((hosts) => {
			const savedHostIds = new Set(hosts.map((host) => host.hostId).filter(Boolean));
			const toSavedHost = (peer: DecisionPeer) => peer.direction === "outbound" && savedHostIds.has(peer.hostId);
			// Unencrypted first, so their warning is always written out.
			const ordered = [...fresh].sort((a, b) => Number(Boolean(b.unencrypted)) - Number(Boolean(a.unencrypted)));
			const sentences = ordered.slice(0, LINK_NOTICE_LINES).flatMap((peer) => linkSentences(peer, i18n.language, t));
			if (ordered.length > LINK_NOTICE_LINES) sentences.push(t("decisions.linkNotice.more", { count: ordered.length - LINK_NOTICE_LINES }));
			const only = fresh.length === 1 ? fresh[0] : undefined;
			sentences.push(removalSentence(only, only !== undefined && toSavedHost(only), t));
			const unencrypted = fresh.some((peer) => peer.unencrypted);
			const title = only
				? t(unencrypted ? "decisions.linkNotice.titleUnencrypted" : "decisions.linkNotice.title")
				: t(unencrypted ? "decisions.linkNotice.titleManyUnencrypted" : "decisions.linkNotice.titleMany", { count: fresh.length });
			showGlobalToast(title, sentences.join(" "), {
				tone: "info",
				durationMs: 0,
				dismissible: true,
				dedupeKey: `decision-sync-links:${keys.join(",")}`,
				action: fresh.every(toSavedHost)
					? { label: t("decisions.linkNotice.review"), run: () => openGlobalSettings("remoteHosts") }
					: undefined,
			});
			rememberShownLinks(fresh, peers);
		});
	}, [i18n.language, openGlobalSettings, peers, showGlobalToast, t]);
}
