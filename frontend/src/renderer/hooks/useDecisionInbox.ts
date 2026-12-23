import { keepPreviousData, useMutation, useMutationState, useQueries, useQuery, useQueryClient, type MutationFilters } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useSyncExternalStore } from "react";
import {
	answerDecisionInboxCall,
	DECISION_SEARCH_LIMIT,
	decisionKeys,
	fetchDecisionBoard,
	fetchDecisionDetail,
	fetchDecisionInboxCalls,
	fetchDecisionSearch,
	mergeDecisionInboxSources,
	fetchDecisionLookup,
	MAX_DECISION_LOOKUP_IDS,
	runDecisionAction,
	type DecisionAction,
	type DecisionBoard,
	type DecisionCall,
	type DecisionDetail,
	type DecisionInboxAnswer,
	type DecisionInboxEntry,
} from "../lib/decision-inbox";
import {
	attemptKeyDigest,
	decisionAnswerGuard,
	DecisionAnswerHeldError,
	decisionViewMeta,
	detailView,
	guardedDecisionRead,
	needsYouView,
	type DecisionAnswerHold,
} from "../lib/decision-answer-guard";
import { apiErrorCode, apiErrorRequestId } from "../lib/api-client";
import { labelForHost } from "../lib/host-clients";
import { LOCAL_HOST, type HostId } from "../lib/hosts";
import { useConnectedHosts } from "./useHostConnection";

export const decisionInboxQueryKey = (hostId: HostId) => decisionKeys.needsYou(hostId);

/**
 * The one answer mutation for every decision surface (bell and page). On
 * success the answered call leaves the needs-you list at once and every
 * decision view refetches; on failure the source host refetches, so a call
 * answered elsewhere drops out instead of being sent again.
 */
export function useDecisionAnswer() {
	const queryClient = useQueryClient();
	const guard = decisionAnswerGuard(queryClient);
	return useMutation({
		// A call with an answer in flight, or one whose fate is unknown, is never
		// sent again from any surface until a later read settles it.
		// `view` is the surface sending (its cached copy of the call); without
		// one, any unconfirmed answer counts as held.
		// `onConfirmed` runs as soon as the daemon confirms this attempt, before the
		// refresh of every decision list that follows it: one slow list must not
		// hold up what the sender does next.
		mutationFn: async ({ view = "", onConfirmed, ...input }: DecisionInboxAnswer & { view?: string; onConfirmed?: (call: DecisionCall) => void }) => {
			const hold = guard.state(input.callId, view);
			if (hold) throw new DecisionAnswerHeldError(hold);
			const idempotencyKey = guard.begin(input.sourceHostId, input.callId);
			try {
				guard.attemptDigest(input.callId, idempotencyKey, await attemptKeyDigest(idempotencyKey));
				const confirmed = await answerDecisionInboxCall({ ...input, idempotencyKey });
				guard.settle(input.callId, true);
				onConfirmed?.(confirmed);
				return confirmed;
			} catch (error) {
				guard.settle(input.callId, false);
				throw error;
			}
		},
		onSuccess: async (confirmed, input) => {
			queryClient.setQueryData<DecisionCall[]>(decisionInboxQueryKey(input.sourceHostId), (current) =>
				current?.filter((call) => call.id !== input.callId),
			);
			if (input.sourceHostId === LOCAL_HOST) seedConfirmedCall(queryClient, confirmed);
			await queryClient.invalidateQueries({ queryKey: decisionKeys.all });
		},
		// The daemon may have committed the answer even though the response was
		// lost: stay pending until the source host's calls are re-read, so the
		// same answer is not sent twice.
		onError: (_error, input) => queryClient.invalidateQueries({ queryKey: decisionKeys.host(input.sourceHostId) }),
	});
}

/**
 * Dismiss, record an outcome, or mark a call (no longer) applying, on this
 * computer's ledger. Success or failure refetches this computer's decision
 * views before anything is sent again; nothing changes before the daemon says so.
 */
export function useDecisionAction() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationKey: DECISION_ACTION_KEY,
		// A lost reply stays known after the panel closes, until the call is checked or changes.
		gcTime: Infinity,
		mutationFn: (action: SentDecisionAction) => runDecisionAction(action),
		onSuccess: (confirmed) => seedConfirmedCall(queryClient, confirmed),
		onSettled: (_confirmed, error, sent) => {
			// Only a lost reply is kept; other attempts would pile up for as long as the window is open.
			if (sent.kind === "retire" || !isBareNetworkError(error)) {
				const cache = queryClient.getMutationCache();
				const record = cache.find({ mutationKey: DECISION_ACTION_KEY, predicate: (mutation) => mutation.state.variables === sent });
				if (record) cache.remove(record);
			}
			return queryClient.invalidateQueries({ queryKey: decisionKeys.host(LOCAL_HOST) });
		},
	});
}

const DECISION_ACTION_KEY = ["decision-action"];

type SentDecisionAction = DecisionAction & { seen?: string };

export const decisionActionSeen = (call: DecisionCall) => JSON.stringify([call.state, call.standingEntryId, call.outcomeReason]);

export function isBareNetworkError(error: unknown): boolean {
	return error instanceof Error && error.message === "Failed to fetch" && !apiErrorCode(error.cause) && !apiErrorRequestId(error.cause);
}

export function useLostDecisionActions(call: DecisionCall | undefined) {
	const cache = useQueryClient().getMutationCache();
	const callId = call?.id;
	const seen = call ? decisionActionSeen(call) : undefined;
	const filters = useMemo((): MutationFilters => ({
		mutationKey: DECISION_ACTION_KEY,
		status: "error",
		predicate: (mutation) => (mutation.state.variables as SentDecisionAction | undefined)?.callId === callId,
	}), [callId]);
	const lost = useMutationState({ filters, select: (mutation) => mutation.state.variables as SentDecisionAction });
	const current = lost.filter((action) => action.seen === seen);
	const stale = seen !== undefined && current.length < lost.length;
	const forget = useCallback((which: (action: SentDecisionAction) => boolean = () => true) => {
		for (const mutation of cache.findAll(filters)) if (which(mutation.state.variables as SentDecisionAction)) cache.remove(mutation);
	}, [cache, filters]);
	useEffect(() => {
		if (stale) forget((action) => action.seen !== seen);
	}, [stale, seen, forget]);
	return { kinds: new Set(current.map((action) => action.kind)), forget };
}

/**
 * Puts the daemon's confirmed call into this computer's detail and board
 * views at once. A re-read that then fails keeps it, so a stale call is never
 * shown as still open to the same action.
 */
function seedConfirmedCall(queryClient: ReturnType<typeof useQueryClient>, confirmed: DecisionCall) {
	queryClient.setQueryData<DecisionDetail | null>(decisionKeys.detail(confirmed.id), (current) =>
		current ? { ...current, call: confirmed } : current,
	);
	queryClient.setQueryData<DecisionBoard>(decisionKeys.board(), (current) => {
		const before = current?.calls.find((call) => call.id === confirmed.id);
		if (!current || !before) return current;
		// Keep the board's own window and count true to the confirmed call.
		const stays = confirmed.state === "needs_you" || confirmed.state === "in_progress" || confirmed.state === "decided" ||
			(confirmed.state === "done" && !confirmed.retired && Date.parse(confirmed.outcomeAt ?? "") >= Date.parse(current.doneSince));
		const needsYou = (call: DecisionCall) => (call.state === "needs_you" ? 1 : 0);
		return {
			...current,
			calls: current.calls.flatMap((call) => (call.id !== confirmed.id ? [call] : stays ? [confirmed] : [])),
			needsYouCount: current.needsYouCount - needsYou(before) + (stays ? needsYou(confirmed) : 0),
		};
	}, { updatedAt: queryClient.getQueryState(decisionKeys.board())?.dataUpdatedAt });
}

export function useDecisionInbox(enabled: boolean) {
	const connectedHosts = useConnectedHosts();
	const guard = decisionAnswerGuard(useQueryClient());
	const localQuery = useQuery({
		queryKey: decisionInboxQueryKey(LOCAL_HOST),
		queryFn: ({ signal }) => guardedDecisionRead(guard, needsYouView(LOCAL_HOST), () => fetchDecisionInboxCalls(LOCAL_HOST, signal)),
		meta: decisionViewMeta(needsYouView(LOCAL_HOST)),
		enabled,
		retry: 1,
		refetchInterval: enabled ? 2_000 : false,
	});
	const remoteQueries = useQueries({
		queries: connectedHosts.map((hostId) => ({
			queryKey: decisionInboxQueryKey(hostId),
			queryFn: ({ signal }: { signal: AbortSignal }) => guardedDecisionRead(guard, needsYouView(hostId), () => fetchDecisionInboxCalls(hostId, signal)),
			meta: decisionViewMeta(needsYouView(hostId)),
			enabled,
			retry: 1,
			refetchInterval: enabled ? 2_000 : false,
		})),
	});
	// Calls only a connected host lists: ask this computer's ledger for its
	// own state of each, so an answer given here hides the host's stale copy.
	const remoteOnlyIds = useMemo(() => {
		const local = new Set((localQuery.data ?? []).map((call) => call.id));
		const ids = new Set<string>();
		for (const query of remoteQueries) for (const call of query.data ?? []) if (!local.has(call.id)) ids.add(call.id);
		return [...ids].sort().slice(0, MAX_DECISION_LOOKUP_IDS);
	}, [localQuery.data, remoteQueries]);
	const lookupQuery = useQuery({
		queryKey: [...decisionKeys.host(LOCAL_HOST), "lookup", remoteOnlyIds.join(",")],
		queryFn: ({ signal }) => fetchDecisionLookup(remoteOnlyIds, signal),
		enabled: enabled && remoteOnlyIds.length > 0,
		retry: 1,
	});
	const localStates = useMemo(
		() => new Map((lookupQuery.data ?? []).map((call) => [call.id, call.state] as const)),
		[lookupQuery.data],
	);
	const entries = useMemo(() => mergeDecisionInboxSources([
		{ hostId: LOCAL_HOST, label: "", calls: localQuery.data ?? [] },
		...connectedHosts.map((hostId, index) => ({
			hostId,
			label: labelForHost(hostId) ?? hostId,
			calls: remoteQueries[index]?.data ?? [],
		})),
	], localStates), [connectedHosts, localQuery.data, remoteQueries, localStates]);

	const answerMutation = useDecisionAnswer();
	const guardVersion = useSyncExternalStore(guard.subscribe, guard.snapshot);
	// `${hostId}:${callId}` → why that call's answer cannot be sent right now.
	const held = useMemo(() => {
		void guardVersion;
		const holds = new Map<string, DecisionAnswerHold>();
		for (const { sourceHostId, call } of entries) {
			const hold = guard.state(call.id, needsYouView(sourceHostId));
			if (hold) holds.set(`${sourceHostId}:${call.id}`, hold);
		}
		return holds;
	}, [entries, guard, guardVersion]);

	const answer = useCallback((entry: DecisionInboxEntry, option: number, note?: string) => {
		const view = needsYouView(entry.sourceHostId);
		if (guard.state(entry.call.id, view)) return;
		answerMutation.mutate({
			view,
			sourceHostId: entry.sourceHostId,
			callId: entry.call.id,
			option,
			note,
		});
	}, [answerMutation.mutate, guard]);
	const retry = useCallback(() => {
		void localQuery.refetch();
		for (const query of remoteQueries) void query.refetch();
	}, [localQuery, remoteQueries]);

	return {
		entries,
		/** This computer's state of calls only a connected host listed. */
		localStates,
		isLoading: localQuery.isLoading || remoteQueries.some((query) => query.isLoading),
		loadFailed: localQuery.isError || remoteQueries.some((query) => query.isError),
		pending: answerMutation.isPending ? answerMutation.variables : undefined,
		answerError: answerMutation.isError && answerMutation.variables ? {
			sourceHostId: answerMutation.variables.sourceHostId,
			callId: answerMutation.variables.callId,
			message: answerMutation.error instanceof Error ? answerMutation.error.message : "Could not send decision",
		} : undefined,
		held,
		answer,
		retry,
	};
}

/**
 * This computer's Decisions board. The sidebar count and the page share this
 * one query; live `decision_updated` events refresh it through the local host
 * branch, so it does not poll.
 */
/** Why the call's answer cannot be sent right now, shared across every surface. */
export function useDecisionAnswerHold(callId: string, view: string): DecisionAnswerHold | undefined {
	const guard = decisionAnswerGuard(useQueryClient());
	useSyncExternalStore(guard.subscribe, guard.snapshot);
	return guard.state(callId, view);
}

export function useDecisionBoard() {
	return useQuery({
		queryKey: decisionKeys.board(),
		queryFn: ({ signal }) => fetchDecisionBoard(signal),
		retry: 1,
		// No event fires when a Done card ages out of the seven-day window, so
		// refetch at the next such moment.
		refetchInterval: (query) => nextDoneExpiryDelay(query.state.data, Date.now(), query.state.dataUpdatedAt),
	});
}

const DONE_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;
const MAX_TIMER_MS = 24 * 60 * 60 * 1000;

/** Milliseconds until the oldest board Done card passes the window, or false. */
export function nextDoneExpiryDelay(board: DecisionBoard | undefined, now = Date.now(), receivedAt = now): number | false {
	const doneSince = Date.parse(board?.doneSince ?? "");
	const windowOffset = Number.isFinite(doneSince) ? receivedAt - doneSince : DONE_WINDOW_MS;
	let soonest = Number.POSITIVE_INFINITY;
	for (const call of board?.calls ?? []) {
		if (call.state !== "done" || call.retired || !call.outcomeAt) continue;
		const expires = Date.parse(call.outcomeAt) + windowOffset;
		if (Number.isFinite(expires)) soonest = Math.min(soonest, expires);
	}
	if (!Number.isFinite(soonest)) return false;
	const delay = soonest - now;
	// Past due means the daemon's clock has not dropped it yet; look again in a minute.
	if (delay <= 0) return 60_000;
	return Math.min(MAX_TIMER_MS, Math.max(1_000, delay + 250));
}

export function decisionDetailQuery(guard: ReturnType<typeof decisionAnswerGuard>, callId: string | undefined) {
	return {
		queryKey: decisionKeys.detail(callId ?? ""),
		queryFn: ({ signal }: { signal: AbortSignal }) => guardedDecisionRead(guard, detailView(callId ?? ""), () => fetchDecisionDetail(callId!, signal)),
		meta: decisionViewMeta(detailView(callId ?? "")),
		enabled: Boolean(callId),
		retry: 1,
	};
}

/** One call and its full history; `null` data means it no longer exists. */
export function useDecisionDetail(callId: string | undefined) {
	return useQuery(decisionDetailQuery(decisionAnswerGuard(useQueryClient()), callId));
}

/** Full-ledger search. Earlier results stay visible while a new query loads. */
export function useDecisionSearch(query: string) {
	const words = query.trim();
	return useQuery({
		queryKey: decisionKeys.search(words, DECISION_SEARCH_LIMIT),
		queryFn: ({ signal }) => fetchDecisionSearch(words, DECISION_SEARCH_LIMIT, signal),
		enabled: words.length > 0,
		placeholderData: keepPreviousData,
		retry: 1,
	});
}
