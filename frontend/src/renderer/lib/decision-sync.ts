import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import type { components } from "../../api/schema";
import { apiErrorException } from "./api-error-exception";
import { decisionKeys } from "./decision-inbox";
import { clientForSessionHost } from "./host-clients";
import { LOCAL_HOST } from "./hosts";

export type DecisionSyncStatus = components["schemas"]["DecisionSyncStatusResponse"];
type Peer = components["schemas"]["DecisionSyncPeerStatus"];
export type DecisionPeer = components["schemas"]["DecisionPeer"];

/** A peer counts as fresh when it last synced within this window. */
export const DECISION_SYNC_FRESH_MS = 2 * 60_000;
/** A peer's clock this far ahead of ours is worth telling the person. */
export const DECISION_SYNC_CLOCK_AHEAD_MS = 5 * 60_000;

export const decisionSyncKey = () => [...decisionKeys.host(LOCAL_HOST), "sync"] as const;

export async function fetchDecisionSyncStatus(signal?: AbortSignal): Promise<DecisionSyncStatus> {
	const { data, error } = await clientForSessionHost(LOCAL_HOST).GET("/api/v1/decision-sync/status", { signal });
	if (error || !data) throw apiErrorException(error, "Could not load decision sync status");
	return data;
}

export type FooterProblem = "revoked" | "incompatible" | "unreachable" | "identity_conflict" | "clock_ahead";

export type FooterPart =
	| { kind: "local-only" }
	| { kind: "in-sync"; machines: string[] }
	| { kind: "behind"; machine: string; lastSuccessAt?: string }
	| { kind: "problem"; machine: string; reason: FooterProblem; detail?: string };

const peerName = (peer: Peer) => peer.label || peer.hostId;

const syncedRecently = (iso: string | null | undefined, now: Date) =>
	iso != null && now.getTime() - new Date(iso).getTime() <= DECISION_SYNC_FRESH_MS;

/**
 * The footer's parts, problems first. Every surface that speaks about sync
 * freshness (footer, cards, panel) reads this one model so they never disagree.
 */
export function footerParts(status: DecisionSyncStatus, now: Date): FooterPart[] {
	if (status.peers.length === 0) return [{ kind: "local-only" }];
	const problems: FooterPart[] = [];
	const inSync: string[] = [];
	const behind: FooterPart[] = [];
	for (const peer of status.peers) {
		const machine = peerName(peer);
		switch (peer.state) {
			case "revoked":
			case "incompatible":
			case "identity_conflict":
				problems.push({ kind: "problem", machine, reason: peer.state });
				continue;
			case "unreachable":
				problems.push({ kind: "problem", machine, reason: "unreachable", detail: peer.lastSuccessAt ?? undefined });
				continue;
		}
		if (peer.clockAheadMs > DECISION_SYNC_CLOCK_AHEAD_MS) {
			problems.push({ kind: "problem", machine, reason: "clock_ahead", detail: String(peer.clockAheadMs) });
		}
		const fresh = syncedRecently(peer.lastSuccessAt, now);
		if (fresh && (peer.state === "linked_in_sync" || peer.state === "inbound")) inSync.push(machine);
		else behind.push({ kind: "behind", machine, lastSuccessAt: peer.lastSuccessAt ?? undefined });
	}
	return [...problems, ...(inSync.length > 0 ? [{ kind: "in-sync" as const, machines: inSync }] : []), ...behind];
}

/** What a remote call's card and panel say about the machine that owns it. */
export function originFreshness(
	originHostId: string,
	status: DecisionSyncStatus | undefined,
	now: Date,
): { machine: string; lastHeardAt?: string; stale: boolean } {
	const origin = status?.origins.find((o) => o.hostId === originHostId);
	const peer = status?.peers.find((p) => p.hostId === originHostId);
	const machine = peer?.label || origin?.machineLabel || originHostId;
	const lastHeardAt = origin?.lastHeardAt ?? undefined;
	return { machine, lastHeardAt, stale: !syncedRecently(lastHeardAt, now) };
}

/** This computer's decision sync links, under the sync prefix so a decision_sync_updated event refreshes them. */
export const decisionPeersKey = () => [...decisionSyncKey(), "peers"] as const;

/** This computer's decision sync links, read from its own daemon. Holds no tokens. */
export async function fetchDecisionPeers(signal?: AbortSignal): Promise<DecisionPeer[]> {
	const { data, error } = await clientForSessionHost(LOCAL_HOST).GET("/api/v1/decision-peers", { signal });
	if (error || !data) throw new AoError("DECISION_SYNC_LINKS_UNAVAILABLE", "Could not load decision sync links");
	return data.peers;
}

// The links this computer has already shown in a notice. The list is kept in
// the app's own storage; a missing or unreadable list shows every link again.
const SHOWN_LINKS_KEY = "ao.decisionSync.shownLinks.v1";

/** One link: the same machine at a new address, or linked again, is a new link. */
export function linkNoticeKey(peer: Pick<DecisionPeer, "direction" | "hostId" | "url" | "linkedAt">): string {
	return [peer.direction, peer.hostId, peer.url ?? "", peer.linkedAt ?? ""].join("|");
}

/** A link's address as scheme, host and port only, or "" when there is none. */
export function peerAddress(url: string | undefined): string {
	if (!url) return "";
	try {
		const parsed = new URL(url);
		return parsed.host ? `${parsed.protocol}//${parsed.host}` : "";
	} catch {
		return "";
	}
}

/** The keys already shown; empty when the list is missing, unreadable or not a list of strings. */
export function readShownLinks(): Set<string> {
	try {
		const parsed: unknown = JSON.parse(window.localStorage.getItem(SHOWN_LINKS_KEY) ?? "null");
		return Array.isArray(parsed) && parsed.every((key) => typeof key === "string") ? new Set(parsed) : new Set();
	} catch {
		return new Set();
	}
}

/** Adds links to the shown list and keeps only keys of current links. A full or blocked storage is ignored. */
export function rememberShownLinks(shown: readonly DecisionPeer[], current: readonly DecisionPeer[]): void {
	const live = new Set(current.map(linkNoticeKey));
	const keys = new Set([...readShownLinks(), ...shown.map(linkNoticeKey)]);
	try {
		window.localStorage.setItem(SHOWN_LINKS_KEY, JSON.stringify([...keys].filter((key) => live.has(key))));
	} catch {
		// Nothing to do: the links show again next time.
	}
}

// Machines the person is linking with the Sync decisions switch right now.
const switchLinks = new Set<string>();

/** Called by the switch before it links a machine, so its own link gives no notice. */
export function startSwitchLink(hostId: string): void {
	switchLinks.add(hostId);
}

/** Called by the switch once its link call has finished. */
export function endSwitchLink(hostId: string): void {
	switchLinks.delete(hostId);
}

/** Current links not shown before, except the one the switch is making. */
export function linksToAnnounce(peers: readonly DecisionPeer[]): DecisionPeer[] {
	const shown = readShownLinks();
	return peers.filter((peer) => !shown.has(linkNoticeKey(peer)) && !(peer.direction === "outbound" && switchLinks.has(peer.hostId)));
}

/** Records the switch's new link as shown, from freshly read links. Never throws. */
export async function rememberSwitchLink(hostId: string): Promise<void> {
	try {
		const peers = await fetchDecisionPeers();
		rememberShownLinks(peers.filter((peer) => peer.direction === "outbound" && peer.hostId === hostId), peers);
	} catch {
		// The link then shows in a notice, which is the safe side.
	}
}
