import type { QueryClient } from "@tanstack/react-query";
import { eventStreamBaseUrl, getApiBaseUrl, hasTrustedApiBaseUrl, subscribeApiBaseUrl } from "./api-client";
import { baseUrlForHost, subscribeConnectedHosts } from "./host-clients";
import { probeRemoteSse } from "./remote-sse-probe";
import { computeSseRetryDelayMs } from "./sse-backoff";

const EVENTSOURCE_CLOSED = 2;
export const PROJECT_OVERLAP_REFRESH_MS = 15_000;
const VERIFIED_REFRESH_MS = 60_000;

type ProjectOverlapStream = { refs: number; dispose: () => void };
type ProjectOverlapRefreshState = { dirty: boolean };

const streams = new Map<string, ProjectOverlapStream>();
const safetyGroups = new Map<string, { states: Set<{ verified: boolean }>; update: () => void; dispose: () => void }>();
const refreshes = new WeakMap<QueryClient, Map<string, ProjectOverlapRefreshState>>();

export const projectOverlapsQueryKey = (projectId: string, hostId?: string) =>
	["project-overlaps", hostId ?? "", projectId] as const;

/** Invalidates one radar query and guarantees one catch-up after an in-flight read. */
export function refreshProjectOverlaps(queryClient: QueryClient, projectId: string, hostId?: string): void {
	const queryKey = projectOverlapsQueryKey(projectId, hostId);
	const key = JSON.stringify(queryKey);
	let clientRefreshes = refreshes.get(queryClient);
	if (!clientRefreshes) {
		clientRefreshes = new Map();
		refreshes.set(queryClient, clientRefreshes);
	}
	const active = clientRefreshes.get(key);
	if (active) {
		active.dirty = true;
		return;
	}
	const state = { dirty: queryClient.isFetching({ queryKey, type: "active" }) > 0 };
	clientRefreshes.set(key, state);
	const settled = () => {
		if (clientRefreshes.get(key) !== state) return;
		clientRefreshes.delete(key);
		if (clientRefreshes.size === 0) refreshes.delete(queryClient);
		if (state.dirty) refreshProjectOverlaps(queryClient, projectId, hostId);
	};
	void queryClient.invalidateQueries({ queryKey }, { cancelRefetch: false }).then(settled, settled);
}

/** Shares one project-level filesystem watcher across every board copy. */
export function subscribeProjectOverlapChanges(
	projectId: string,
	activeSessionFingerprint: string,
	queryClient: QueryClient,
	hostId?: string,
): () => void {
	const key = JSON.stringify([hostId ?? "", projectId, activeSessionFingerprint]);
	let stream = streams.get(key);
	if (!stream) {
		stream = { refs: 0, dispose: openProjectOverlapStream(projectId, queryClient, hostId) };
		streams.set(key, stream);
	}
	stream.refs += 1;
	let released = false;
	return () => {
		if (released) return;
		released = true;
		const current = streams.get(key);
		if (!current) return;
		current.refs -= 1;
		if (current.refs > 0) return;
		current.dispose();
		streams.delete(key);
	};
}

function openProjectOverlapStream(projectId: string, queryClient: QueryClient, hostId?: string): () => void {
	let disposed = false;
	let source: EventSource | undefined;
	let stopRemote: (() => void) | undefined;
	let retry: ReturnType<typeof setTimeout> | undefined;
	let sourceBaseUrl: string | undefined;
	let failures = 0;
	let generation = 0;
	const refresh = () => {
		if (!disposed) refreshProjectOverlaps(queryClient, projectId, hostId);
	};
	const safetyKey = JSON.stringify([hostId ?? "", projectId]);
	let group = safetyGroups.get(safetyKey);
	if (!group) {
		const states = new Set<{ verified: boolean }>();
		let timer: ReturnType<typeof setInterval> | undefined;
		const update = () => {
			if (timer) clearInterval(timer);
			timer = undefined;
			const verified = [...states].every((state) => state.verified);
			if (!verified || document.visibilityState === "visible") {
				timer = setInterval(() => refreshProjectOverlaps(queryClient, projectId, hostId), verified ? VERIFIED_REFRESH_MS : PROJECT_OVERLAP_REFRESH_MS);
			}
		};
		const onVisibilityChange = () => {
			if (document.visibilityState === "visible") refreshProjectOverlaps(queryClient, projectId, hostId);
			if ([...states].every((state) => state.verified)) update();
		};
		document.addEventListener("visibilitychange", onVisibilityChange);
		group = { states, update, dispose: () => {
			document.removeEventListener("visibilitychange", onVisibilityChange);
			if (timer) clearInterval(timer);
		} };
		safetyGroups.set(safetyKey, group);
	}
	const safetyGroup = group;
	const state = { verified: false };
	safetyGroup.states.add(state);
	safetyGroup.update();
	const setVerified = (value: boolean) => {
		if (state.verified === value) return;
		state.verified = value;
		safetyGroup.update();
	};
	const closeConnection = () => {
		setVerified(false);
		generation += 1;
		if (retry) clearTimeout(retry);
		retry = undefined;
		stopRemote?.();
		stopRemote = undefined;
		source?.close();
		source = undefined;
		sourceBaseUrl = undefined;
	};
	const scheduleRetry = (connect: () => void, currentGeneration: number) => {
		if (disposed || retry) return;
		failures += 1;
		retry = setTimeout(() => {
			retry = undefined;
			if (!disposed && generation === currentGeneration) connect();
		}, computeSseRetryDelayMs(failures));
	};
	const connect = () => {
		if (disposed) return;
		const baseUrl = hostId ? baseUrlForHost(hostId) : hasTrustedApiBaseUrl() ? getApiBaseUrl() : undefined;
		if (!baseUrl || typeof EventSource === "undefined") {
			closeConnection();
			return;
		}
		if (sourceBaseUrl === baseUrl && (source || stopRemote || retry)) return;
		closeConnection();
		sourceBaseUrl = baseUrl;
		const currentGeneration = generation;
		const path = `/api/v1/projects/${encodeURIComponent(projectId)}/overlaps/events`;
		if (hostId) {
			let failedSynchronously = false;
			const stop = probeRemoteSse(
				`${baseUrl.replace(/\/+$/, "")}${path}`,
				["overlaps_changed"],
				refresh,
				() => {
					if (disposed || generation !== currentGeneration) return;
					setVerified(true);
					failures = 0;
					refresh();
				},
				() => {
					if (disposed || generation !== currentGeneration) return;
					setVerified(false);
					failedSynchronously = stopRemote === undefined;
					stopRemote = undefined;
					refresh();
					scheduleRetry(connect, currentGeneration);
				},
			);
			if (failedSynchronously) stop();
			else stopRemote = stop;
			return;
		}
		try {
			const next = new EventSource(`${eventStreamBaseUrl(baseUrl)}${path}`);
			source = next;
			next.addEventListener("ready", () => {
				if (disposed || source !== next) return;
				setVerified(true);
				failures = 0;
				refresh();
			});
			next.addEventListener("overlaps_changed", refresh);
			next.onerror = () => {
				if (disposed || source !== next) return;
				setVerified(false);
				if (next.readyState !== EVENTSOURCE_CLOSED) return;
				next.close();
				source = undefined;
				scheduleRetry(connect, currentGeneration);
			};
		} catch {
			source = undefined;
			scheduleRetry(connect, currentGeneration);
		}
	};

	const stopConnectionChanges = hostId ? subscribeConnectedHosts(connect) : subscribeApiBaseUrl(connect);
	connect();
	return () => {
		disposed = true;
		stopConnectionChanges();
		closeConnection();
		safetyGroup.states.delete(state);
		if (safetyGroup.states.size === 0) {
			safetyGroup.dispose();
			safetyGroups.delete(safetyKey);
		} else {
			safetyGroup.update();
		}
	};
}
