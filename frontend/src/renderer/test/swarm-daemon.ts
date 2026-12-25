import type { createFeedService } from "../components/swarm/swarm-feed-service.fixtures";
import type { Swarm } from "../components/swarm/swarm-record";

// A stand-in for the daemon as a swarm uses it. It keeps the orchestrator chats
// it was sent, so a lost reply and a lost request can be told apart the way the
// real one would.

export type SwarmCall = { method: "GET" | "POST"; path: string; sessionId?: string; body?: Record<string, unknown> };
export type SwarmSendBehaviour = "accept" | "hold" | "lose-reply" | "lose-request" | { status: number; code: string; message: string };

export type SwarmDaemon = {
	calls: SwarmCall[];
	chats: Record<string, Array<Record<string, unknown>>>;
	/** The service's swarm record, by delivery id: the chat that first got the goal. */
	records: Record<string, string>;
	/** The records the service lists for a chat. */
	swarms: Swarm[];
	/** "gone" answers as a service too old to have the route. */
	recordRoute: "ok" | "gone" | "unreadable";
	/** The feed route, for a test that reads updates. */
	feed?: ReturnType<typeof createFeedService>;
	onRecordRead?: () => void;
	/** Paths handed out so far, so a second staging gets new ones. */
	staged: number;
	/** What a staged file's name starts with; the service's own start with "attachment". */
	stagedName: string;
	activities: Record<string, Array<Record<string, unknown>>>;
	turns: Record<string, Array<Record<string, unknown>>>;
	/** Every chat page says there is more history before it, as a very busy chat does. */
	endless: boolean;
	orchestratorId: string;
	spawnFails: boolean;
	/** The orchestrator start never answers. */
	holdSpawn: boolean;
	stageFails: boolean;
	/** The task route has not answered yet. */
	holdTask: boolean;
	/** Reads that fail, as "chat:<session>", "session:<session>" or "task". */
	unreadable: string[];
	terminated: string[];
	capabilities: string[];
	send: SwarmSendBehaviour;
	onSend?: () => void;
	/** Answers the held send; set while one is held. */
	answer?: () => void;
	/** The workers the service suggests; unset, it cannot be asked. */
	suggestions?: Array<{ agent: string; task: string }>;
	/** A suggestion run waits for `answer`. */
	holdSuggestions?: boolean;
	/** The task route's reply, and the refusal an older service gives instead. */
	task: { status: string; reason: string; sessionIds: string[] };
	taskRefusal?: { status: number; code: string };
};

export function resetSwarmDaemon(daemon: SwarmDaemon) {
	Object.assign(daemon, {
		calls: [], chats: {}, records: {}, swarms: [], recordRoute: "ok", feed: undefined, onRecordRead: undefined, staged: 0, stagedName: "new", activities: {}, turns: {}, endless: false, orchestratorId: "orch-1", spawnFails: false, holdSpawn: false, stageFails: false, holdTask: false, unreadable: [], terminated: [],
		capabilities: [], send: "accept", onSend: undefined, answer: undefined, suggestions: undefined, holdSuggestions: false,
		task: { status: "running", reason: "", sessionIds: ["orch-1"] }, taskRefusal: undefined,
	} satisfies { [K in keyof Required<SwarmDaemon>]: SwarmDaemon[K] });
}

export const swarmSends = (daemon: SwarmDaemon) => daemon.calls.filter((call) => call.path.endsWith("/conversation/messages"));

type Options = { params?: { path?: { sessionId?: string }; query?: { clientMessageId?: string; sessionId?: string; state?: string; cursor?: string } }; body?: Record<string, unknown>; signal?: AbortSignal };

export function swarmClient(daemon: SwarmDaemon) {
	return {
		GET: async (path: string, options: Options) => {
			const sessionId = options.params?.path?.sessionId ?? "";
			daemon.calls.push({ method: "GET", path, sessionId });
			if (path === "/api/v1/swarms") {
				daemon.onRecordRead?.();
				if (daemon.recordRoute === "unreadable") throw new TypeError("Failed to fetch");
				if (daemon.recordRoute === "gone") return { error: { code: "ROUTE_NOT_FOUND", message: "route not found" }, response: { status: 404 } };
				const { clientMessageId = "", sessionId: chat, state } = options.params?.query ?? {};
				if (chat) {
					const own = daemon.swarms.filter((swarm) => [swarm.startedInSessionId, swarm.recipientSessionId, swarm.sentToSessionId].includes(chat));
					const live = (swarm: Swarm) => swarm.state === "open" || swarm.workers.some((worker) => worker.state === "working");
					const asked = own.filter((swarm) => (!state || (state === "active" ? live(swarm) : swarm.state === state)) && (!clientMessageId || swarm.clientMessageId === clientMessageId));
					return { data: { swarms: asked }, response: { status: 200 } };
				}
				const holder = daemon.records[clientMessageId];
				return { data: { swarms: holder ? [{ clientMessageId, orchestratorSessionId: holder }] : [] }, response: { status: 200 } };
			}
			if (path === "/api/v1/swarms/{swarmId}/feed" && daemon.feed) return daemon.feed.get(options.params?.query ?? {});
			if (path === "/api/v1/sessions/{sessionId}/task") {
				if (daemon.holdTask) await new Promise<never>(() => undefined);
				if (daemon.unreadable.includes("task")) throw new TypeError("Failed to fetch");
				const refusal = daemon.taskRefusal;
				if (refusal) return { error: { code: refusal.code, message: refusal.code }, response: { status: refusal.status } };
				if (!sessionId.startsWith("orch-")) return { error: { code: "SESSION_NOT_FOUND", message: "session not found" }, response: { status: 404 } };
				return { data: daemon.task, response: { status: 200 } };
			}
			const kind = path === "/api/v1/sessions/{sessionId}" ? "session" : "chat";
			if (daemon.unreadable.includes(`${kind}:${sessionId}`)) throw new TypeError("Failed to fetch");
			if (kind === "session") return { data: { session: { id: sessionId, isTerminated: daemon.terminated.includes(sessionId) } }, response: { status: 200 } };
			const history = daemon.endless ? { hasMoreBefore: true, oldestSequence: 1 } : { hasMoreBefore: false };
			return { data: { messages: daemon.chats[sessionId] ?? [], activities: daemon.activities[sessionId] ?? [], turns: daemon.turns[sessionId] ?? [], ...history, capabilities: daemon.capabilities }, response: { status: 200 } };
		},
		POST: async (path: string, options: Options) => {
			const sessionId = options.params?.path?.sessionId;
			const body = options.body ?? {};
			daemon.calls.push({ method: "POST", path, sessionId, body });
			if (path === "/api/v1/orchestrators") {
				if (daemon.holdSpawn) await new Promise<never>(() => undefined);
				if (daemon.spawnFails) return { error: { code: "CHAT_AUTH_REQUIRED", message: "Sign in to the agent first" }, response: { status: 409 } };
				return { data: { orchestrator: { id: daemon.orchestratorId } }, response: { status: 200 } };
			}
			if (path === "/api/v1/sessions/{sessionId}/attachments") {
				if (daemon.stageFails) return { error: { code: "ATTACHMENT_TOO_LARGE", message: "Too large" }, response: { status: 413 } };
				const files = body.attachments as unknown[];
				return { data: { paths: files.map(() => `.ao/attachments/${daemon.stagedName}-${++daemon.staged}.png`) }, response: { status: 200 } };
			}
			if (path === "/api/v1/sessions/{sessionId}/attachments/leases") return { data: { missing: [] }, response: { status: 200 } };
			if (path === "/api/v1/projects/{id}/worker-suggestions") {
				if (daemon.holdSuggestions) await new Promise<void>((resolve) => { daemon.answer = resolve; });
				return { data: { workers: daemon.suggestions ?? [] }, response: { status: 200 } };
			}
			daemon.onSend?.();
			const behaviour = daemon.send;
			if (behaviour === "hold") await new Promise<void>((resolve, reject) => {
				daemon.answer = resolve;
				options.signal?.addEventListener("abort", () => reject(options.signal!.reason));
			});
			if (typeof behaviour === "object") return { error: { code: behaviour.code, message: behaviour.message }, response: { status: behaviour.status } };
			// As the real one: a repeated id in one chat adds nothing, and the record keeps the first chat.
			const chat = (daemon.chats[sessionId!] ??= []);
			const duplicate = chat.some((message) => message.clientMessageId === body.clientMessageId);
			if (behaviour !== "lose-request" && !duplicate) {
				chat.push({ clientMessageId: body.clientMessageId, turnId: "turn-1", createdAt: new Date().toISOString(), text: body.text });
				daemon.records[body.clientMessageId as string] ??= sessionId!;
			}
			if (behaviour === "lose-reply" || behaviour === "lose-request") throw new TypeError("Failed to fetch");
			return { data: { duplicate, turnId: "turn-1" }, response: { status: 202 } };
		},
	};
}
