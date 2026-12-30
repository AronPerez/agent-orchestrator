import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { useUiStore } from "../stores/ui-store";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { computeSseRetryDelayMs } from "./sse-backoff";
import type { NotificationDTO, NotificationsCache, NotificationsPage } from "./notifications";
import { decisionKeys } from "./decision-inbox";

const {
	apiDeleteMock,
	apiGetMock,
	getApiBaseUrlMock,
	onStatusMock,
	removeStatusMock,
	showNotificationMock,
	subscribeApiBaseUrlMock,
	unsubscribeBaseUrlMock,
} = vi.hoisted(() => ({
	apiDeleteMock: vi.fn(),
	apiGetMock: vi.fn(),
	getApiBaseUrlMock: vi.fn(() => "http://127.0.0.1:3001"),
	onStatusMock: vi.fn(),
	removeStatusMock: vi.fn(),
	showNotificationMock: vi.fn(),
	subscribeApiBaseUrlMock: vi.fn(),
	unsubscribeBaseUrlMock: vi.fn(),
}));

vi.mock("./api-client", () => ({
	// Streams keep the daemon base URL here; api-client.test.ts covers the stream host.
	eventStreamBaseUrl: (baseUrl: string) => baseUrl.replace(/\/+$/, ""),
	apiClient: { DELETE: apiDeleteMock, GET: apiGetMock },
	apiErrorMessage: () => "Request failed",
	getApiBaseUrl: getApiBaseUrlMock,
	subscribeApiBaseUrl: subscribeApiBaseUrlMock,
}));

vi.mock("./bridge", () => ({
	aoBridge: {
		daemon: { onStatus: onStatusMock },
		notifications: { show: showNotificationMock },
	},
}));

import {
	applyNotificationsCleared,
	applyNotificationDeleted,
	applyOptimisticNotificationDelete,
	applyResolvedNotification,
	clearAllNotifications,
	claimDecisionToast,
	announceDecisionToast,
	createNotificationsTransport,
	decisionAlertStateByCall,
	decisionUnreadDuplicates,
	deleteNotification,
	fetchNotificationsPage,
	getCachedNotifications,
	getCachedUnreadCount,
	groupNotifications,
	isNotificationsCacheFromClear,
	keepLatestNotificationsPage,
	lookupDecisionToast,
	markAllCachedNotificationsRead,
	mergeUnreadNotification,
	NOTIFICATION_PAGE_SIZE,
	notificationGroupKey,
	recentNotificationsQueryKey,
	reconcileNotifications,
	rollbackOptimisticNotificationDelete,
	unreadNotificationsQueryKey,
} from "./notifications";

class EventSourceStub {
	static instances: EventSourceStub[] = [];
	url: string;
	closed = false;
	readyState = 0;
	onopen: (() => void) | null = null;
	onerror: (() => void) | null = null;
	listeners = new Map<string, (event: MessageEvent<string>) => void>();

	constructor(url: string) {
		this.url = url;
		EventSourceStub.instances.push(this);
	}

	addEventListener(type: string, listener: EventListener) {
		this.listeners.set(type, listener as (event: MessageEvent<string>) => void);
	}

	dispatch(type: string, data: unknown) {
		this.listeners.get(type)?.({ data: JSON.stringify(data) } as MessageEvent<string>);
	}

	close() {
		this.closed = true;
		this.readyState = 2;
	}
}

function notification(overrides: Partial<NotificationDTO> = {}): NotificationDTO {
	return {
		id: "ntf_1",
		sessionId: "mer-1",
		projectId: "mer",
		prUrl: "",
		type: "needs_input",
		title: "checkout-flow needs input",
		body: "The agent is waiting for your response.",
		status: "unread",
		createdAt: "2026-06-16T10:00:00Z",
		target: { kind: "session", sessionId: "mer-1" },
		...overrides,
	};
}

function queryClient() {
	return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

// A covered or background Electron window still reports "visible" on Windows
// and Linux, so visibility and focus have to be stubbed independently.
function setWindowState({ focused, visible }: { focused: boolean; visible: boolean }) {
	vi.spyOn(document, "visibilityState", "get").mockReturnValue(visible ? "visible" : "hidden");
	vi.spyOn(document, "hasFocus").mockReturnValue(focused);
}

beforeEach(() => {
	apiDeleteMock.mockReset();
	apiGetMock.mockReset();
	EventSourceStub.instances = [];
	getApiBaseUrlMock.mockReset().mockReturnValue("http://127.0.0.1:3001");
	onStatusMock.mockReset().mockReturnValue(removeStatusMock);
	removeStatusMock.mockReset();
	showNotificationMock.mockReset().mockResolvedValue(undefined);
	subscribeApiBaseUrlMock.mockReset().mockReturnValue(unsubscribeBaseUrlMock);
	unsubscribeBaseUrlMock.mockReset();
	(globalThis as unknown as { EventSource: unknown }).EventSource = EventSourceStub;
});

afterEach(() => {
	delete (globalThis as unknown as { EventSource?: unknown }).EventSource;
	vi.restoreAllMocks();
});

describe("notification cache helpers", () => {
	it("calls the clear-all endpoint", async () => {
		apiDeleteMock.mockResolvedValue({
			data: { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1, clearedCount: 2 },
		});

		await expect(clearAllNotifications()).resolves.toEqual({
			clearId: "clear-1",
			clearEpoch: "epoch-1",
			clearSequence: 1,
			clearedCount: 2,
		});
		expect(apiDeleteMock).toHaveBeenCalledWith("/api/v1/notifications");
	});

	it("calls the single-notification delete endpoint", async () => {
		apiDeleteMock.mockResolvedValue({ data: { notification: notification() }, response: { status: 200 } });

		await expect(deleteNotification(notification())).resolves.toEqual(notification());
		expect(apiDeleteMock).toHaveBeenCalledWith("/api/v1/notifications/{id}", {
			params: { path: { id: "ntf_1" } },
		});
	});

	it("treats an already-cleared notification as a successful delete", async () => {
		apiDeleteMock.mockResolvedValue({
			error: { code: "NOTIFICATION_NOT_FOUND", message: "Unknown notification" },
			response: { status: 404 },
		});

		await expect(deleteNotification(notification())).resolves.toEqual(notification());
	});

	it.each([
		{ cursor: "previous", nextCursor: "older", status: "all" as const, unreadCount: 4 },
		{ cursor: "", nextCursor: undefined, status: "unread" as const, unreadCount: 1 },
	])("requests a bounded $status page", async ({ cursor, nextCursor, status, unreadCount }) => {
		apiGetMock.mockResolvedValue({
			data: { notifications: [notification()], nextCursor, unreadCount, unresolvedCount: 3 },
		});

		const controller = new AbortController();
		await expect(fetchNotificationsPage(status, cursor, controller.signal)).resolves.toEqual({
			notifications: [notification()],
			nextCursor,
			unreadCount,
			unresolvedCount: 3,
		});

		expect(apiGetMock).toHaveBeenCalledWith("/api/v1/notifications", {
			signal: controller.signal,
			params: {
				query: {
					cursor: cursor || undefined,
					limit: NOTIFICATION_PAGE_SIZE,
					status,
				},
			},
		});
	});

	it("merges unread notifications by id", () => {
		const qc = queryClient();

		expect(mergeUnreadNotification(qc, notification())).toBe(true);
		expect(mergeUnreadNotification(qc, notification())).toBe(false);

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toHaveLength(1);
		expect(getCachedUnreadCount(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toBe(1);
	});

	// Opening the panel acknowledges what it rendered; history keeps the rows.
	it("clears the acknowledged rows and keeps them in All", () => {
		const qc = queryClient();
		mergeUnreadNotification(qc, notification());
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [notification()], unreadCount: 1, unresolvedCount: 1 }],
		});

		markAllCachedNotificationsRead(qc, ["ntf_1"]);

		expect(getCachedUnreadCount(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toBe(0);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "ntf_1", status: "read" }),
		]);
	});

	it("clears every unread row when acknowledging with no ids", () => {
		const qc = queryClient();
		mergeUnreadNotification(qc, notification({ id: "ntf_1" }));
		mergeUnreadNotification(qc, notification({ id: "ntf_2" }));
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [
				{
					notifications: [notification({ id: "ntf_1" }), notification({ id: "ntf_2" })],
					unreadCount: 2,
					unresolvedCount: 2,
				},
			],
		});

		markAllCachedNotificationsRead(qc, []);

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([]);
		expect(getCachedUnreadCount(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toBe(0);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual(
			expect.arrayContaining([
				expect.objectContaining({ id: "ntf_1", status: "read" }),
				expect.objectContaining({ id: "ntf_2", status: "read" }),
			]),
		);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toHaveLength(2);
	});

	// Acknowledging must never discard the cursor to rows the panel has not
	// loaded yet: the server only cleared the ids we sent, so anything past the
	// loaded page has to stay reachable for the rest of the session.
	it("keeps unacknowledged pages and their cursor after acknowledgement", () => {
		const qc = queryClient();
		const loaded = Array.from({ length: NOTIFICATION_PAGE_SIZE }, (_, index) =>
			notification({ id: `ntf_${index + 1}`, type: "pr_merged" }),
		);
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: [""],
			pages: [
				{
					notifications: loaded,
					nextCursor: "older",
					unreadCount: NOTIFICATION_PAGE_SIZE + 1,
					unresolvedCount: 0,
				},
			],
		});

		markAllCachedNotificationsRead(
			qc,
			loaded.map((item) => item.id),
		);

		const cache = qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey);
		expect(cache?.pages[0]?.nextCursor).toBe("older");
		expect(getCachedUnreadCount(cache)).toBe(1);
		expect(getCachedNotifications(cache).every((item) => item.status === "read")).toBe(true);

		// The still-unread row past the loaded page arrives on the next page and
		// must be visible rather than stranded.
		mergeUnreadNotification(qc, notification({ id: "ntf_101", type: "pr_merged" }));
		expect(
			getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)).find(
				(item) => item.id === "ntf_101",
			)?.status,
		).toBe("unread");
	});

	// Later all-list pages can ack unread ids that were never loaded into the
	// unread cache. updatedCount must still move the badge, without wiping the
	// unread pagination cursor.
	it("decrements unreadCount from updatedCount when ids are absent from the unread cache", () => {
		const qc = queryClient();
		const loaded = Array.from({ length: NOTIFICATION_PAGE_SIZE }, (_, index) =>
			notification({ id: `ntf_${index + 1}`, status: "read", type: "pr_merged" }),
		);
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: [""],
			pages: [
				{
					notifications: loaded,
					nextCursor: "older-unread",
					unreadCount: 1,
					unresolvedCount: 0,
				},
			],
		});
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: ["", "older"],
			pages: [
				{
					notifications: loaded.slice(0, 2),
					nextCursor: "older",
					unreadCount: 1,
					unresolvedCount: 0,
				},
				{
					notifications: [notification({ id: "ntf_101", type: "pr_merged" })],
					unreadCount: 1,
					unresolvedCount: 0,
				},
			],
		});

		markAllCachedNotificationsRead(qc, ["ntf_101"], 1);

		const unread = qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey);
		expect(unread?.pages[0]?.nextCursor).toBe("older-unread");
		expect(getCachedUnreadCount(unread)).toBe(0);
		expect(getCachedNotifications(unread)).toHaveLength(NOTIFICATION_PAGE_SIZE);

		const recent = qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey);
		expect(getCachedUnreadCount(recent)).toBe(0);
		expect(getCachedNotifications(recent).find((item) => item.id === "ntf_101")?.status).toBe("read");
	});

	it("deduplicates and updates notifications across cached pages", () => {
		const qc = queryClient();
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: ["", "older"],
			pages: [
				{ notifications: [notification({ id: "new" })], nextCursor: "older", unreadCount: 2, unresolvedCount: 2 },
				{ notifications: [notification({ id: "old" })], unreadCount: 2, unresolvedCount: 2 },
			],
		});

		expect(mergeUnreadNotification(qc, notification({ id: "old", title: "updated" }))).toBe(false);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toHaveLength(2);
		expect(
			getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)).find(
				(item) => item.id === "old",
			)?.title,
		).toBe("updated");
		expect(getCachedUnreadCount(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toBe(2);
	});

	it("caps and rebases the cache when live events grow the newest page past 100", () => {
		const qc = queryClient();
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
		const firstPage = Array.from({ length: NOTIFICATION_PAGE_SIZE }, (_, index) =>
			notification({ id: `ntf_${index + 1}` }),
		);
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: firstPage, unreadCount: firstPage.length, unresolvedCount: firstPage.length }],
		});

		mergeUnreadNotification(qc, notification({ id: "ntf_live" }));

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toHaveLength(
			NOTIFICATION_PAGE_SIZE,
		);
		expect(invalidateSpy).toHaveBeenCalledWith({
			queryKey: unreadNotificationsQueryKey,
			exact: true,
			refetchType: "active",
		});
	});

	it("takes a resolved notification off the unread count", () => {
		const qc = queryClient();
		mergeUnreadNotification(qc, notification());
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [notification()], unreadCount: 1, unresolvedCount: 1 }],
		});

		const resolved = notification({ resolvedAt: "2026-06-16T11:00:00Z", status: "read" });
		expect(applyResolvedNotification(qc, resolved)).toBe(true);

		const unread = qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey);
		expect(getCachedNotifications(unread)).toEqual([
			expect.objectContaining({ id: "ntf_1", status: "read", resolvedAt: "2026-06-16T11:00:00Z" }),
		]);
		expect(getCachedUnreadCount(unread)).toBe(0);
		expect(unread?.pages[0]?.unresolvedCount).toBe(0);

		const recent = qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey);
		expect(recent?.pages[0]?.unreadCount).toBe(0);
		expect(recent?.pages[0]?.unresolvedCount).toBe(0);
	});

	it("applies a resolution only once", () => {
		const qc = queryClient();
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [notification(), notification({ id: "ntf_2" })], unreadCount: 2, unresolvedCount: 2 }],
		});
		const resolved = notification({ resolvedAt: "2026-06-16T11:00:00Z" });

		applyResolvedNotification(qc, resolved);
		applyResolvedNotification(qc, resolved);

		expect(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(1);
	});

	it("deletes one notification once and updates global counts even when the row is not loaded", () => {
		const qc = queryClient();
		const other = notification({ id: "ntf_2", status: "read", type: "pr_merged" });
		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			qc.setQueryData<NotificationsCache>(queryKey, {
				pageParams: [""],
				pages: [{ notifications: [other], unreadCount: 1, unresolvedCount: 1 }],
			});
		}

		expect(applyNotificationDeleted(qc, notification())).toBe(true);
		expect(applyNotificationDeleted(qc, notification())).toBe(false);

		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			const cache = qc.getQueryData<NotificationsCache>(queryKey);
			expect(getCachedNotifications(cache)).toEqual([other]);
			expect(cache?.pages[0]?.unreadCount).toBe(0);
			expect(cache?.pages[0]?.unresolvedCount).toBe(0);
		}
	});

	it("rolls an optimistic delete back unless a live event confirmed it", () => {
		const qc = queryClient();
		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			qc.setQueryData<NotificationsCache>(queryKey, {
				pageParams: [""],
				pages: [{ notifications: [notification()], unreadCount: 1, unresolvedCount: 1 }],
			});
		}

		applyOptimisticNotificationDelete(qc, notification());
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([]);
		expect(rollbackOptimisticNotificationDelete(qc, "ntf_1")).toBe(true);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([
			notification(),
		]);
		expect(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey)?.pages[0]?.unreadCount).toBe(1);

		applyOptimisticNotificationDelete(qc, notification());
		expect(applyNotificationDeleted(qc, notification())).toBe(false);
		expect(rollbackOptimisticNotificationDelete(qc, "ntf_1")).toBe(false);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([]);
	});

	it("does not restore counts when the row was absent or its page was replaced", () => {
		const qc = queryClient();
		const deleted = notification({ status: "read" });
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [notification({ id: "other" })], unreadCount: 1, unresolvedCount: 2 }],
		});
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: ["", "older"],
			pages: [
				{ notifications: [notification({ id: "other" })], unreadCount: 1, unresolvedCount: 2 },
				{ notifications: [deleted], unreadCount: 1, unresolvedCount: 2 },
			],
		});

		applyOptimisticNotificationDelete(qc, deleted);
		expect(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(2);
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [notification({ id: "replacement" })], unreadCount: 0, unresolvedCount: 1 }],
		});

		expect(rollbackOptimisticNotificationDelete(qc, deleted.id)).toBe(true);
		expect(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(2);
		expect(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(1);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "replacement" }),
		]);
	});

	it("bounds remembered delete confirmations without dropping active optimistic deletes", () => {
		const qc = queryClient();
		applyOptimisticNotificationDelete(qc, notification({ id: "pending" }));

		for (let index = 0; index < 300; index++) {
			applyNotificationDeleted(qc, notification({ id: `confirmed-${index}` }));
		}

		expect(rollbackOptimisticNotificationDelete(qc, "pending")).toBe(true);
		expect(applyNotificationDeleted(qc, notification({ id: "confirmed-299" }))).toBe(false);
		expect(applyNotificationDeleted(qc, notification({ id: "confirmed-0" }))).toBe(true);
	});

	it("does not let an older clear generation erase a newer notification", () => {
		const qc = queryClient();
		expect(
			applyNotificationsCleared(qc, { clearId: "clear-2", clearEpoch: "epoch-1", clearSequence: 2 }),
		).toBe(true);
		mergeUnreadNotification(qc, notification({ id: "after-clear" }));

		expect(
			applyNotificationsCleared(qc, { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1 }),
		).toBe(false);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "after-clear" }),
		]);
	});

	it("accepts a clear from a new daemon epoch", () => {
		const qc = queryClient();
		applyNotificationsCleared(qc, { clearId: "clear-old", clearEpoch: "epoch-1", clearSequence: 9 });
		mergeUnreadNotification(qc, notification({ id: "before-restart-clear" }));

		expect(
			applyNotificationsCleared(qc, { clearId: "clear-new", clearEpoch: "epoch-2", clearSequence: 1 }),
		).toBe(true);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([]);
	});

	it("drops older pages after the panel closes while keeping the latest page", () => {
		const qc = queryClient();
		qc.setQueryData<NotificationsCache>(unreadNotificationsQueryKey, {
			pageParams: ["", "older"],
			pages: [
				{ notifications: [notification({ id: "new" })], nextCursor: "older", unreadCount: 2, unresolvedCount: 2 },
				{ notifications: [notification({ id: "old" })], unreadCount: 2, unresolvedCount: 2 },
			],
		});

		keepLatestNotificationsPage(qc);

		const cache = qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey);
		expect(cache?.pages).toHaveLength(1);
		expect(getCachedNotifications(cache).map((item) => item.id)).toEqual(["new"]);
	});
});

describe("createNotificationsTransport", () => {
	it("refreshes unread counts and read history after an external API acknowledgement without alerting", async () => {
		const qc = queryClient();
		let unreadCount = 36;
		const rows = Array.from({ length: 36 }, (_, index) => notification({ id: `n${index}` }));
		const observers = (["unread", "all"] as const).map((status) => new InfiniteQueryObserver(qc, {
			queryKey: status === "unread" ? unreadNotificationsQueryKey : recentNotificationsQueryKey,
			queryFn: async () => ({
				notifications: rows.map((row, index) => ({ ...row, status: index < unreadCount ? "unread" as const : "read" as const }))
					.filter((row) => status === "all" || row.status === "unread"),
				unreadCount,
				unresolvedCount: 36,
			}),
			initialPageParam: "",
			getNextPageParam: () => undefined,
		}));
		const unsubscribe = observers.map((observer) => observer.subscribe(() => {}));
		const disconnect = createNotificationsTransport(qc).connect();
		try {
			await vi.waitFor(() => expect(getCachedUnreadCount(qc.getQueryData(unreadNotificationsQueryKey))).toBe(36));
			unreadCount = 4;
			EventSourceStub.instances[0].dispatch("notification_read_changed", {});
			await vi.waitFor(() => expect(getCachedUnreadCount(qc.getQueryData(unreadNotificationsQueryKey))).toBe(4));
			expect(getCachedNotifications(qc.getQueryData(recentNotificationsQueryKey)).filter((row) => row.status === "read")).toHaveLength(32);
			expect(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(36);
			expect(showNotificationMock).not.toHaveBeenCalled();
		} finally {
			disconnect();
			unsubscribe.forEach((stop) => stop());
			qc.clear();
		}
	});

	it("opens the notification stream and invalidates unread notifications on open", () => {
		const qc = queryClient();
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");

		createNotificationsTransport(qc).connect();
		EventSourceStub.instances[0].onopen?.();

		expect(EventSourceStub.instances).toHaveLength(1);
		expect(EventSourceStub.instances[0].url).toBe("http://127.0.0.1:3001/api/v1/notifications/stream");
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: unreadNotificationsQueryKey });
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: recentNotificationsQueryKey });
	});

	it("refreshes again when read state changes during an older snapshot request", async () => {
		const qc = queryClient();
		let finishRefresh!: () => void;
		const refresh = new Promise<void>((resolve) => { finishRefresh = resolve; });
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries").mockReturnValueOnce(refresh).mockReturnValueOnce(refresh);
		const disconnect = createNotificationsTransport(qc).connect();
		try {
			EventSourceStub.instances[0].onopen?.();
			EventSourceStub.instances[0].dispatch("notification_read_changed", {});
			expect(invalidateSpy).toHaveBeenCalledTimes(2);
			finishRefresh();
			await vi.waitFor(() => expect(invalidateSpy).toHaveBeenCalledTimes(4));
		} finally {
			disconnect();
			qc.clear();
		}
	});

	it("merges live notifications and shows one toast for a new id", () => {
		const qc = queryClient();
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];

		source.dispatch("notification_created", notification());
		source.dispatch("notification_created", notification());

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toHaveLength(1);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toHaveLength(1);
		expect(showNotificationMock).toHaveBeenCalledTimes(1);
		expect(showNotificationMock).toHaveBeenCalledWith({
			id: "ntf_1",
			title: "checkout-flow needs input",
			body: "The agent is waiting for your response.",
			type: "needs_input",
			watched: false,
			alertWhenFocused: false,
		});
	});

	it("patches resolvedAt on live unread/all caches when AO closes the issue", () => {
		const qc = queryClient();
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];
		source.dispatch("notification_created", notification());

		source.dispatch("notification_resolved", notification({ resolvedAt: "2026-06-16T11:00:00Z" }));

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "ntf_1", status: "unread", resolvedAt: "2026-06-16T11:00:00Z" }),
		]);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "ntf_1", status: "unread", resolvedAt: "2026-06-16T11:00:00Z" }),
		]);
		expect(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(0);
		expect(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey)?.pages[0]?.unresolvedCount).toBe(0);
	});

	it("reconciles counts when a resolved notification is outside the loaded pages", async () => {
		const qc = queryClient();
		const other = notification({ id: "other" });
		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			qc.setQueryData<NotificationsCache>(queryKey, {
				pageParams: [""],
				pages: [{ notifications: [other], unreadCount: 2, unresolvedCount: 2 }],
			});
		}
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
		createNotificationsTransport(qc).connect();

		EventSourceStub.instances[0].dispatch(
			"notification_resolved",
			notification({ id: "not-loaded", resolvedAt: "2026-06-16T11:00:00Z" }),
		);

		await vi.waitFor(() => expect(invalidateSpy).toHaveBeenCalledTimes(2));
	});

	it("tells the app when the daemon deletes a notification or clears them all, once per clear", async () => {
		const qc = queryClient();
		const onRemoved = vi.fn();
		createNotificationsTransport(qc, undefined, undefined, undefined, onRemoved).connect();
		const source = EventSourceStub.instances[0];
		source.dispatch("notification_created", notification());

		source.dispatch("notification_deleted", notification());
		await vi.waitFor(() => expect(onRemoved).toHaveBeenCalledWith({ kind: "deleted", id: "ntf_1" }));

		source.dispatch("notification_cleared", { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1 });
		await vi.waitFor(() => expect(onRemoved).toHaveBeenCalledWith({ kind: "cleared" }));
		// The same clear again (this window's own clear, echoed back) is not a second one.
		source.dispatch("notification_cleared", { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1 });
		await new Promise((resolve) => setTimeout(resolve, 0));
		expect(onRemoved).toHaveBeenCalledTimes(2);
	});

	it("removes a deleted notification from every live cache", async () => {
		const qc = queryClient();
		const cancelSpy = vi.spyOn(qc, "cancelQueries");
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];
		source.dispatch("notification_created", notification());

		source.dispatch("notification_deleted", notification());

		await vi.waitFor(() =>
			expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([]),
		);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([]);
			expect(cancelSpy).toHaveBeenCalledWith(
			{ queryKey: ["notifications", "history"] },
			{ revert: false },
		);
	});

	it("replays clear and create events then reconciles once after a reconnect snapshot", async () => {
		const qc = queryClient();
		mergeUnreadNotification(qc, notification({ id: "before-clear" }));
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
		let finishRefresh: (() => void) | undefined;
		const refresh = new Promise<void>((resolve) => {
			finishRefresh = resolve;
		});
		invalidateSpy.mockReturnValue(refresh);
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];

		source.onopen?.();
		source.dispatch("notification_cleared", { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1 });
		source.dispatch("notification_created", notification({ id: "after-clear" }));
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "before-clear" }),
		]);

		finishRefresh?.();
		await vi.waitFor(() =>
			expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
				expect.objectContaining({ id: "after-clear" }),
			]),
		);
		await vi.waitFor(() => expect(invalidateSpy).toHaveBeenCalledTimes(4));
	});

	it("buffers live creates while an explicit reconciliation refreshes snapshots", async () => {
		const qc = queryClient();
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
		let finishRefresh: (() => void) | undefined;
		const refresh = new Promise<void>((resolve) => {
			finishRefresh = resolve;
		});
		invalidateSpy.mockReturnValue(refresh);
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];

		const reconciliation = reconcileNotifications(qc);
		source.dispatch("notification_created", notification({ id: "during-refresh" }));
		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			qc.setQueryData<NotificationsCache>(queryKey, {
				pageParams: [""],
				pages: [{ notifications: [], unreadCount: 0, unresolvedCount: 0 }],
			});
		}
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([]);

		finishRefresh?.();
		await reconciliation;

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "during-refresh" }),
		]);
		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(recentNotificationsQueryKey))).toEqual([
			expect.objectContaining({ id: "during-refresh" }),
		]);
	});

	it.each([
		{ focusedAtReplay: false, sessionAtReplay: undefined, watchedAtReceipt: true },
		{ focusedAtReplay: true, sessionAtReplay: "mer-1", watchedAtReceipt: false },
	])(
		"keeps watched=$watchedAtReceipt from receipt time while replaying a buffered create",
		async ({ focusedAtReplay, sessionAtReplay, watchedAtReceipt }) => {
			let focused = watchedAtReceipt;
			let visibleSessionId = watchedAtReceipt ? "mer-1" : undefined;
			vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
			vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
			const qc = queryClient();
			const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
			let finishRefresh: (() => void) | undefined;
			const refresh = new Promise<void>((resolve) => {
				finishRefresh = resolve;
			});
			invalidateSpy.mockReturnValue(refresh);
			createNotificationsTransport(qc, (id) => id === visibleSessionId).connect();

			const reconciliation = reconcileNotifications(qc);
			EventSourceStub.instances[0].dispatch("notification_created", notification({ id: "buffered" }));
			focused = focusedAtReplay;
			visibleSessionId = sessionAtReplay;
			finishRefresh?.();
			await reconciliation;

			expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ id: "buffered", watched: watchedAtReceipt }));
		},
	);

	it("buffers live creates while a per-item delete reconciles snapshots", async () => {
		const qc = queryClient();
		const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
		let finishRefresh: (() => void) | undefined;
		const refresh = new Promise<void>((resolve) => {
			finishRefresh = resolve;
		});
		invalidateSpy.mockReturnValue(refresh);
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];
		const deleted = notification({ id: "deleted" });
		source.dispatch("notification_created", deleted);
		applyOptimisticNotificationDelete(qc, deleted);
		applyNotificationDeleted(qc, deleted);

		const reconciliation = reconcileNotifications(qc);
		source.dispatch("notification_created", notification({ id: "during-delete-refresh" }));
		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			qc.setQueryData<NotificationsCache>(queryKey, {
				pageParams: [""],
				pages: [{ notifications: [], unreadCount: 0, unresolvedCount: 0 }],
			});
		}

		finishRefresh?.();
		await reconciliation;

		for (const queryKey of [unreadNotificationsQueryKey, recentNotificationsQueryKey] as const) {
			expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(queryKey))).toEqual([
				expect.objectContaining({ id: "during-delete-refresh" }),
			]);
		}
	});

	it("identifies only the cache snapshot installed by clear-all", () => {
		const qc = queryClient();
		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, {
			pageParams: [""],
			pages: [{ notifications: [], unreadCount: 0, unresolvedCount: 0 }],
		});
		expect(isNotificationsCacheFromClear(qc)).toBe(false);

		applyNotificationsCleared(qc, { clearId: "clear-1", clearEpoch: "epoch-1", clearSequence: 1 });
		expect(isNotificationsCacheFromClear(qc)).toBe(true);

		qc.setQueryData<NotificationsCache>(recentNotificationsQueryKey, (current) =>
			current ? { ...current, pageParams: ["fresh"] } : current,
		);
		expect(isNotificationsCacheFromClear(qc)).toBe(false);
	});

	it("cancels an in-flight history fetch before applying a clear and later create", async () => {
		const qc = queryClient();
		let requestStarted: (() => void) | undefined;
		const started = new Promise<void>((resolve) => {
			requestStarted = resolve;
		});
		apiGetMock.mockImplementation(
			(_path: string, options: { signal?: AbortSignal }) =>
				new Promise((resolve) => {
					requestStarted?.();
					options.signal?.addEventListener("abort", () => {
						resolve({
							data: {
								notifications: [notification({ id: "stale-fetch" })],
								unreadCount: 1,
								unresolvedCount: 1,
							},
						});
					});
				}),
		);
		const staleFetch = qc.fetchInfiniteQuery({
			queryKey: unreadNotificationsQueryKey,
			queryFn: ({ pageParam, signal }) => fetchNotificationsPage("unread", pageParam, signal),
			initialPageParam: "",
			getNextPageParam: (page: NotificationsPage) => page.nextCursor,
		});
		await started;

		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];
		source.dispatch("notification_cleared", {
			clearId: "clear-1",
			clearEpoch: "epoch-1",
			clearSequence: 1,
		});
		source.dispatch("notification_created", notification({ id: "after-clear" }));

		await staleFetch.catch(() => undefined);
		await vi.waitFor(() => {
			expect(apiGetMock.mock.calls[0]?.[1].signal.aborted).toBe(true);
			expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toEqual([
				expect.objectContaining({ id: "after-clear" }),
			]);
		});
	});

	it("asks to alert while focused only with the Notifications revamp preview on", () => {
		createNotificationsTransport(queryClient()).connect();
		EventSourceStub.instances[0].dispatch("notification_created", notification({ id: "off" }));
		useUiStore.setState({ developerMode: true, notificationsRevamp: true });
		EventSourceStub.instances[0].dispatch("notification_created", notification({ id: "on", sessionId: "mer-2" }));
		useUiStore.setState({ developerMode: false, notificationsRevamp: false });

		expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ id: "off", alertWhenFocused: false }));
		expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ id: "on", alertWhenFocused: true }));
	});

	it("marks the needs_input notification watched for the session the user is already looking at", () => {
		setWindowState({ focused: true, visible: true });
		const qc = queryClient();
		createNotificationsTransport(qc, (id) => id === "mer-1").connect();

		EventSourceStub.instances[0].dispatch("notification_created", notification());

		expect(getCachedNotifications(qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey))).toHaveLength(1);
		expect(showNotificationMock).toHaveBeenCalledTimes(1);
		expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ watched: true }));
	});

	it.each([
		{
			activeSessionId: "other-session",
			focused: true,
			reason: "the notification is for a different session",
			visible: true,
		},
		{ activeSessionId: "mer-1", focused: true, reason: "the window is hidden", visible: false },
		{ activeSessionId: "mer-1", focused: false, reason: "the window is visible but unfocused", visible: true },
		{ activeSessionId: undefined, focused: true, reason: "no session is open", visible: true },
	])("leaves the needs_input notification unwatched when $reason", ({ activeSessionId, focused, visible }) => {
		setWindowState({ focused, visible });
		createNotificationsTransport(queryClient(), (id) => id === activeSessionId).connect();

		EventSourceStub.instances[0].dispatch("notification_created", notification());

		expect(showNotificationMock).toHaveBeenCalledTimes(1);
		expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ watched: false }));
	});

	it.each([["turn_finished", true], ["orchestrator_message", true], ["ready_to_merge", false], ["pr_merged", false], ["pr_closed_unmerged", false]] as const)(
		"marks %s watched=%s for the focused open session",
		(type, watched) => {
			setWindowState({ focused: true, visible: true });
			createNotificationsTransport(queryClient(), (id) => id === "mer-1").connect();

			EventSourceStub.instances[0].dispatch("notification_created", notification({ type }));

			expect(showNotificationMock).toHaveBeenCalledTimes(1);
			expect(showNotificationMock).toHaveBeenCalledWith(expect.objectContaining({ watched }));
		},
	);

	it("does not make a new daemon port serve the dead port's backoff delay", () => {
		vi.useFakeTimers();
		vi.spyOn(Math, "random").mockReturnValue(0.5);
		createNotificationsTransport(queryClient()).connect();
		const onBaseUrlChange = subscribeApiBaseUrlMock.mock.calls[0][0] as () => void;

		// Grow the delay on the old port.
		for (let failure = 1; failure <= 4; failure += 1) {
			const source = EventSourceStub.instances.at(-1)!;
			source.readyState = 2;
			source.onerror?.();
			vi.advanceTimersByTime(computeSseRetryDelayMs(failure, () => 0.5));
		}

		getApiBaseUrlMock.mockReturnValue("http://127.0.0.1:4555");
		onBaseUrlChange();

		// The fresh port starts over at the initial delay.
		const moved = EventSourceStub.instances.at(-1)!;
		moved.readyState = 2;
		moved.onerror?.();
		const beforeRetry = EventSourceStub.instances.length;
		vi.advanceTimersByTime(computeSseRetryDelayMs(1, () => 0.5) - 1);
		expect(EventSourceStub.instances).toHaveLength(beforeRetry);
		vi.advanceTimersByTime(1);
		expect(EventSourceStub.instances).toHaveLength(beforeRetry + 1);
		vi.useRealTimers();
	});

	it("reconnects when the API base URL changes", () => {
		createNotificationsTransport(queryClient()).connect();
		const onBaseUrlChange = subscribeApiBaseUrlMock.mock.calls[0][0] as () => void;
		const first = EventSourceStub.instances[0];

		getApiBaseUrlMock.mockReturnValue("http://127.0.0.1:4555");
		onBaseUrlChange();

		expect(first.closed).toBe(true);
		expect(EventSourceStub.instances).toHaveLength(2);
		expect(EventSourceStub.instances[1].url).toBe("http://127.0.0.1:4555/api/v1/notifications/stream");
	});
});

describe("decision alert grouping", () => {
	const decision = (id: string, overrides: Partial<NotificationDTO> = {}): NotificationDTO => notification({
		id, type: "decision_needed", sessionId: "", projectId: "",
		title: "Decision needed · Shop", body: "Ship it?",
		target: { kind: "decision", sessionId: "", callId: "dec_1", originHostId: "h_origin" },
		...overrides,
	});

	it("keys one call by its call id and every other row by host and id", () => {
		expect(notificationGroupKey("local", decision("a"))).toBe("decision:dec_1");
		expect(notificationGroupKey("h_remote", decision("b"))).toBe("decision:dec_1");
		expect(notificationGroupKey("local", notification({ id: "n1" }))).toBe("local:n1");
		expect(notificationGroupKey("h_remote", notification({ id: "n1" }))).toBe("h_remote:n1");
		// An old or malformed decision row never shares one malformed key.
		expect(notificationGroupKey("local", decision("c", { target: { kind: "session", sessionId: "" } }))).toBe("local:c");
	});

	it("groups copies of one call with a local primary and deterministic sources", () => {
		const groups = groupNotifications([
			{ hostId: "h_remote", notification: decision("r1", { createdAt: "2026-11-18T10:00:05Z" }) },
			{ hostId: "local", notification: decision("l1", { status: "read" }) },
			{ hostId: "local", notification: notification({ id: "n1" }) },
			{ hostId: "h_remote", notification: notification({ id: "n1" }) },
		]);
		expect(groups.map((group) => group.key)).toEqual(["decision:dec_1", "local:n1", "h_remote:n1"]);
		expect(groups[0].primary).toMatchObject({ hostId: "local", notification: { id: "l1" } });
		expect(groups[0].sources.map((source) => `${source.hostId}:${source.notification.id}`)).toEqual(["h_remote:r1", "local:l1"]);
	});

	it("is unread while any copy is unread and resolved only when every copy is", () => {
		const state = decisionAlertStateByCall(groupNotifications([
			{ hostId: "local", notification: decision("l1", { status: "read", resolvedAt: "2026-11-18T11:00:00Z" }) },
			{ hostId: "h_remote", notification: decision("r1", { status: "unread" }) },
		])).get("dec_1");
		expect(state).toMatchObject({ unread: true, resolved: false });
		expect(state?.sources).toEqual([{ hostId: "h_remote", id: "r1" }, { hostId: "local", id: "l1" }]);
		const settled = decisionAlertStateByCall(groupNotifications([
			{ hostId: "local", notification: decision("l1", { status: "read", resolvedAt: "2026-11-18T11:00:00Z" }) },
		])).get("dec_1");
		expect(settled).toMatchObject({ unread: false, resolved: true });
	});

	it("is resolved once this computer's ledger says the call left Needs you", () => {
		const groups = groupNotifications([
			{ hostId: "h_remote", notification: decision("r1", { status: "unread" }) },
		]);
		expect(decisionAlertStateByCall(groups, new Map([["dec_1", "in_progress"]])).get("dec_1")).toMatchObject({ unread: false, resolved: true });
		expect(decisionAlertStateByCall(groups, new Map([["dec_1", "needs_you"]])).get("dec_1")).toMatchObject({ unread: true, resolved: false });
	});

	it("never manufactures alert state for a malformed decision row", () => {
		const state = decisionAlertStateByCall(groupNotifications([
			{ hostId: "local", notification: decision("x", { target: { kind: "session", sessionId: "" } }) },
		]));
		expect(state.size).toBe(0);
	});

	it("counts the extra unread copies of one call so the badge counts it once", () => {
		expect(decisionUnreadDuplicates([
			{ hostId: "local", notification: decision("l1") },
			{ hostId: "h_remote", notification: decision("r1") },
			{ hostId: "h_other", notification: decision("o1", { status: "read" }) },
			{ hostId: "local", notification: notification({ id: "n1" }) },
			{ hostId: "h_remote", notification: notification({ id: "n1" }) },
		])).toBe(1);
	});

	it("lets one toast through per call for the renderer's lifetime", () => {
		expect(claimDecisionToast("dec_claim")).toBe(true);
		expect(claimDecisionToast("dec_claim")).toBe(false);
		expect(claimDecisionToast("dec_other")).toBe(true);
	});

	it("announces each returned answer once across concurrent computers and replays", async () => {
		const show = vi.fn();
		let standingEntryId = "";
		const lookup = vi.fn(async () => standingEntryId ? { state: "needs_you" as const, delivery: "outdated" as const, standingEntryId } : { state: "needs_you" as const });
		const first = announceDecisionToast("dec_returns", lookup, show, { hostId: "local", id: "original" });
		expect(show).toHaveBeenCalledTimes(1);
		await first;
		standingEntryId = "answer-1";
		await Promise.all([announceDecisionToast("dec_returns", lookup, show, { hostId: "local", id: "return-1" }), announceDecisionToast("dec_returns", lookup, show, { hostId: "remote", id: "return-1" })]);
		expect(show).toHaveBeenCalledTimes(2);
		await announceDecisionToast("dec_returns", lookup, show, { hostId: "local", id: "return-1" });
		expect(show).toHaveBeenCalledTimes(2);
		standingEntryId = "answer-2";
		await announceDecisionToast("dec_returns", lookup, show, { hostId: "local", id: "return-2" });
		expect(show).toHaveBeenCalledTimes(3);
	});

	it("does not repeat a returned question first seen after startup", async () => {
		const show = vi.fn();
		const lookup = async () => ({ state: "needs_you" as const, delivery: "outdated" as const, standingEntryId: "answer-1" });
		await Promise.all([announceDecisionToast("dec_start_return", lookup, show, { hostId: "local", id: "return-1" }), announceDecisionToast("dec_start_return", lookup, show, { hostId: "remote", id: "return-1" })]);
		await announceDecisionToast("dec_start_return", lookup, show, { hostId: "local", id: "return-1" });
		expect(show).toHaveBeenCalledTimes(1);
	});

	it("announces returns from another computer after the initial lookup fails", async () => {
		const show = vi.fn();
		const failure = async () => { throw new Error("offline"); };
		const returned = (standingEntryId: string) => async () => ({ state: "needs_you" as const, delivery: "outdated" as const, standingEntryId });
		await announceDecisionToast("dec_lookup_failure", failure, show, { hostId: "local", id: "first" });
		await announceDecisionToast("dec_lookup_failure", failure, show, { hostId: "remote", id: "first" });
		await announceDecisionToast("dec_lookup_failure", returned("answer-1"), show, { hostId: "remote", id: "return-1" });
		expect(show).toHaveBeenCalledTimes(2);
		await announceDecisionToast("dec_lookup_failure", returned("answer-2"), show, { hostId: "local", id: "return-2" });
		expect(show).toHaveBeenCalledTimes(3);
	});

	it("announces a distinct return from the first computer after its lookup fails", async () => {
		const show = vi.fn();
		const failure = async () => { throw new Error("offline"); };
		const lookup = async () => ({ state: "needs_you" as const, delivery: "outdated" as const, standingEntryId: "answer-1" });
		await announceDecisionToast("dec_failed_first_new_return", failure, show, { hostId: "local", id: "original" });
		await announceDecisionToast("dec_failed_first_new_return", lookup, show, { hostId: "local", id: "return-1" });
		expect(show).toHaveBeenCalledTimes(2);
		await announceDecisionToast("dec_failed_first_new_return", lookup, show, { hostId: "remote", id: "return-1" });
		await announceDecisionToast("dec_failed_first_new_return", lookup, show, { hostId: "local", id: "return-1" });
		expect(show).toHaveBeenCalledTimes(2);
	});

	it("announces successive returns once across computers after a failed lookup", async () => {
		const show = vi.fn();
		const failure = async () => { throw new Error("offline"); };
		let standingEntryId = "answer-1";
		const lookup = async () => ({ state: "needs_you" as const, delivery: "outdated" as const, standingEntryId });
		await announceDecisionToast("dec_failed_cross_host", failure, show, { hostId: "local", id: "original" });
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "remote", id: "remote-1" });
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "remote", id: "remote-1" });
		expect(show).toHaveBeenCalledTimes(2);
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "local", id: "local-1" });
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "local", id: "local-1" });
		expect(show).toHaveBeenCalledTimes(2);
		standingEntryId = "answer-2";
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "local", id: "local-2" });
		await announceDecisionToast("dec_failed_cross_host", lookup, show, { hostId: "remote", id: "remote-2" });
		expect(show).toHaveBeenCalledTimes(3);
	});

	it.each([false, true])("announces a return found by the delayed first lookup (other computer first: %s)", async (otherComputer) => {
		const show = vi.fn();
		const call = { state: "needs_you" as const, delivery: "outdated" as const, standingEntryId: "answer-1" };
		let finish!: (value: typeof call) => void;
		const first = announceDecisionToast(`dec_delayed_${otherComputer}`, () => new Promise<typeof call>((resolve) => { finish = resolve; }), show, { hostId: "local", id: "original" });
		expect(show).toHaveBeenCalledTimes(1);
		await Promise.resolve();
		const other = otherComputer ? announceDecisionToast(`dec_delayed_${otherComputer}`, async () => call, show, { hostId: "remote", id: "return-remote" }) : undefined;
		const returned = announceDecisionToast(`dec_delayed_${otherComputer}`, async () => call, show, { hostId: "local", id: "return-local" });
		finish(call);
		await Promise.all([first, other, returned]);
		expect(show).toHaveBeenCalledTimes(2);
		await announceDecisionToast(`dec_delayed_${otherComputer}`, async () => call, show, { hostId: "local", id: "return-local" });
		expect(show).toHaveBeenCalledTimes(2);
	});

	it("keeps a toast lookup independent of the guarded detail query", async () => {
		const client = queryClient();
		const key = decisionKeys.detail("dec_guarded");
		const cached = { call: { id: "dec_guarded", state: "needs_you" } };
		const refreshed = { call: { id: "dec_guarded", state: "in_progress" } };
		const toast = { call: { id: "dec_guarded", state: "needs_you", delivery: "outdated", standingEntryId: "answer-1" } };
		const meta = { decisionAnswerView: "detail:dec_guarded" };
		client.setQueryData(key, cached);
		let finish!: (value: typeof refreshed) => void;
		const guarded = client.fetchQuery({ queryKey: key, meta, queryFn: () => new Promise<typeof refreshed>((resolve) => { finish = resolve; }) });
		apiGetMock.mockResolvedValue({ data: toast });
		const lookup = lookupDecisionToast("local", "dec_guarded");
		await Promise.resolve();
		await Promise.resolve();
		const before = { data: client.getQueryData(key), meta: client.getQueryCache().find({ queryKey: key })?.meta, fetchStatus: client.getQueryState(key)?.fetchStatus, requests: apiGetMock.mock.calls.length };
		finish(refreshed);
		const [result] = await Promise.all([lookup, guarded]);
		expect(before).toEqual({ data: cached, meta, fetchStatus: "fetching", requests: 1 });
		expect(result).toEqual(toast.call);
		expect(client.getQueryData(key)).toEqual(refreshed);
	});

	it("counts an open decision alert as unresolved in the caches", () => {
		const qc = queryClient();
		mergeUnreadNotification(qc, decision("live_dec", { target: { kind: "decision", sessionId: "", callId: "dec_live", originHostId: "h" } }));
		const page = qc.getQueryData<NotificationsCache>(unreadNotificationsQueryKey)?.pages[0];
		expect(page?.unresolvedCount).toBe(1);
	});

	it("raises one OS toast per call, keyed by the call", () => {
		const qc = queryClient();
		createNotificationsTransport(qc).connect();
		const source = EventSourceStub.instances[0];
		const first = decision("toast_1", { target: { kind: "decision", sessionId: "", callId: "dec_toast", originHostId: "h" } });
		source.dispatch("notification_created", first);
		source.dispatch("notification_created", { ...first, id: "toast_2" });
		expect(showNotificationMock).toHaveBeenCalledTimes(1);
		expect(showNotificationMock).toHaveBeenCalledWith({
			id: "decision:dec_toast", title: "Decision needed · Shop", body: "Ship it?", type: "decision_needed", watched: false, alertWhenFocused: false,
		});
	});
});
