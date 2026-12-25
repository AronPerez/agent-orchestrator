// A stand-in for the daemon as a swarm uses it. It keeps the orchestrator chats
// it was sent, so a lost reply and a lost request can be told apart the way the
// real one would.

export type SwarmCall = { method: "GET" | "POST"; path: string; sessionId?: string; body?: Record<string, unknown> };
export type SwarmSendBehaviour = "accept" | "hold" | "lose-reply" | "lose-request" | { status: number; code: string; message: string };

export type SwarmDaemon = {
	calls: SwarmCall[];
	chats: Record<string, Array<Record<string, unknown>>>;
	activities: Record<string, Array<Record<string, unknown>>>;
	/** Every chat page says there is more history before it, as a very busy chat does. */
	endless: boolean;
	orchestratorId: string;
	spawnFails: boolean;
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
	/** The task route's reply, and the refusal an older service gives instead. */
	task: { status: string; reason: string; sessionIds: string[] };
	taskRefusal?: { status: number; code: string };
};

export function resetSwarmDaemon(daemon: SwarmDaemon) {
	Object.assign(daemon, {
		calls: [], chats: {}, activities: {}, endless: false, orchestratorId: "orch-1", spawnFails: false, stageFails: false, holdTask: false, unreadable: [], terminated: [],
		capabilities: [], send: "accept", onSend: undefined, answer: undefined,
		task: { status: "running", reason: "", sessionIds: ["orch-1"] }, taskRefusal: undefined,
	} satisfies { [K in keyof Required<SwarmDaemon>]: SwarmDaemon[K] });
}

export const swarmSends = (daemon: SwarmDaemon) => daemon.calls.filter((call) => call.path.endsWith("/conversation/messages"));

type Options = { params?: { path?: { sessionId?: string } }; body?: Record<string, unknown>; signal?: AbortSignal };

export function swarmClient(daemon: SwarmDaemon) {
	return {
		GET: async (path: string, options: Options) => {
			const sessionId = options.params?.path?.sessionId ?? "";
			daemon.calls.push({ method: "GET", path, sessionId });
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
			return { data: { messages: daemon.chats[sessionId] ?? [], activities: daemon.activities[sessionId] ?? [], ...history, capabilities: daemon.capabilities }, response: { status: 200 } };
		},
		POST: async (path: string, options: Options) => {
			const sessionId = options.params?.path?.sessionId;
			const body = options.body ?? {};
			daemon.calls.push({ method: "POST", path, sessionId, body });
			if (path === "/api/v1/orchestrators") {
				if (daemon.spawnFails) return { error: { code: "CHAT_AUTH_REQUIRED", message: "Sign in to the agent first" }, response: { status: 409 } };
				return { data: { orchestrator: { id: daemon.orchestratorId } }, response: { status: 200 } };
			}
			if (path === "/api/v1/sessions/{sessionId}/attachments") {
				if (daemon.stageFails) return { error: { code: "ATTACHMENT_TOO_LARGE", message: "Too large" }, response: { status: 413 } };
				const files = body.attachments as unknown[];
				return { data: { paths: files.map((_, index) => `.ao/attachments/new-${index + 1}.png`) }, response: { status: 200 } };
			}
			if (path === "/api/v1/sessions/{sessionId}/attachments/leases") return { data: { missing: [] }, response: { status: 200 } };
			daemon.onSend?.();
			const behaviour = daemon.send;
			if (behaviour === "hold") await new Promise<void>((resolve, reject) => {
				daemon.answer = resolve;
				options.signal?.addEventListener("abort", () => reject(options.signal!.reason));
			});
			if (typeof behaviour === "object") return { error: { code: behaviour.code, message: behaviour.message }, response: { status: behaviour.status } };
			if (behaviour !== "lose-request") {
				const chat = (daemon.chats[sessionId!] ??= []);
				chat.push({ clientMessageId: body.clientMessageId, turnId: "turn-1", createdAt: new Date().toISOString(), text: body.text });
			}
			if (behaviour === "lose-reply" || behaviour === "lose-request") throw new TypeError("Failed to fetch");
			return { data: { duplicate: false, turnId: "turn-1" }, response: { status: 202 } };
		},
	};
}
