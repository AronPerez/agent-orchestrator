import net from "node:net";
import { randomUUID } from "node:crypto";
import type { Duplex } from "node:stream";
import WebSocket, { createWebSocketStream } from "ws";
import { StringDecoder } from "node:string_decoder";
import { HANDSHAKE_CLOSED_BEFORE_ACCEPT } from "../shared/daemon-takeover";
import type { BrowserRuntimeState } from "./browser-view-host";

// v3 answers broker liveness pings. v4 adds the `run` command.
const PROTOCOL_VERSION = 4;
const FALLBACK_PROTOCOL_VERSION = 3;
const BACKOFF_INIT_MS = 200;
const BACKOFF_MAX_MS = 2_000;
const MAX_COMMAND_BYTES = 1 << 20;
const MAX_RESULT_BYTES = 8 << 20;

// Separate admission budget. The script retains its full execution timeout.
// Match the desktop run maximum and default. MCP sends 120000 for both
// omitted and explicit maximum timeouts; direct commands may omit the field.
const MAX_RUN_QUEUE_MS = 120_000;

type CommandJob = {
	command: BrowserRuntimeCommand;
	controller: AbortController;
	target: Duplex;
	epoch: number;
	enqueued: number;
	/** Wall-clock arrival, before the job waited behind its session's earlier commands. */
	receivedAt: number;
	started?: number;
	settled?: number;
	queueLimit?: number;
	timer?: ReturnType<typeof setTimeout>;
	cancelled?: number;
};

export type BrowserRuntimeCommand = {
	type: "command";
	requestId: string;
	sessionId: string;
	action: string;
	args?: Record<string, unknown>;
};

type BrowserRuntimeCancel = {
	type: "cancel";
	requestId: string;
};

export type BrowserRuntimeExecuteContext = {
	/** When the command arrived, before it waited behind its session's earlier commands. */
	receivedAt?: number;
};

type Handshake = {
	accept: () => void;
	refuse: (error: BrowserRuntimeCommandError | undefined) => void;
};

const CONNECTING: BrowserRuntimeState = { connected: false, connecting: true, rejected: false };
const CONNECTED: BrowserRuntimeState = { connected: true, connecting: false, rejected: false };
const REJECTED: BrowserRuntimeState = { connected: false, connecting: false, rejected: true };
export const BROWSER_RUNTIME_DISCONNECTED: BrowserRuntimeState = { connected: false, connecting: false, rejected: false };

export type BrowserRuntimeCommandError = {
	code: string;
	message: string;
};

export type BrowserRuntimeSessionState = {
	sessionId: string;
	connected: boolean;
	owned: boolean;
	error?: BrowserRuntimeCommandError;
};

type SessionStateMessage = {
	type: "session-state";
	sessionId: string;
	owned: boolean;
	revision: number;
	requestId?: string;
	error?: BrowserRuntimeCommandError;
};

export interface BrowserRuntimeLinkHandle {
	readonly state: BrowserRuntimeState;
	readonly runtimeId: string;
	readonly sessions: readonly string[];
	attachSession(sessionId: string, takeover: boolean): Promise<BrowserRuntimeSessionState>;
	sessionState(sessionId: string): BrowserRuntimeSessionState;
	readonly connected: boolean;
	reconnect(): void;
	/** Tears the link down without reporting a state; the caller publishes one. */
	dispose(): void;
	sendRows(rows: string[]): Promise<void>;
}

type BrowserRuntimeLinkOptions = {
	runtimeId?: string;
	sessions?: readonly string[];
	onSessionState?: (state: BrowserRuntimeSessionState) => void;
	execute: (command: BrowserRuntimeCommand, signal: AbortSignal, context?: BrowserRuntimeExecuteContext) => Promise<unknown>;
	token?: string;
	/** Whether this app can execute the `run` command. */
	run?: boolean;
	log?: (message: string) => void;
	onStateChange?: (state: BrowserRuntimeState) => void;
	onHandshakeRejected?: (reason: string) => void;
	dial?: () => Duplex;
	rows?: () => string[];
};

/**
 * The recovery decision's vocabulary, derived from the broker's stable error code
 * (backend/internal/browserruntime/broker.go). Only a rejected token is
 * unrecoverable by retrying; a protocol mismatch resolves once the app and the
 * daemon are upgraded together, so it keeps its own code.
 */
function handshakeRejectionReason(error: BrowserRuntimeCommandError | undefined): string {
	if (error?.code === "BROWSER_RUNTIME_TOKEN_REJECTED") return "invalid-token";
	return error?.code ?? "handshake-rejected";
}

export function connectBrowserRuntime(
	address: string | net.TcpNetConnectOpts | URL,
	options: BrowserRuntimeLinkOptions,
): BrowserRuntimeLinkHandle {
	const log = options.log ?? (() => undefined);
	let disposed = false;
	let connected = false;
	let state = CONNECTING;
	let unansweredStreak = 0;
	const runtimeId = options.runtimeId ?? randomUUID();
	const sessions = new Set(options.sessions);
	let helloSessions = new Set<string>();
	const sessionStates = new Map<string, SessionStateMessage>();
	let runtimeError: BrowserRuntimeCommandError | undefined;
	const claims = new Map<string, { sessionId: string; resolve: (state: BrowserRuntimeSessionState) => void; timer: ReturnType<typeof setTimeout> }>();
	const sessionState = (sessionId: string): BrowserRuntimeSessionState => {
		const state = sessionStates.get(sessionId);
		return { sessionId, connected, owned: connected && state?.owned === true, error: runtimeError ?? state?.error };
	};
	const publishSessions = () => {
		for (const sessionId of sessions) options.onSessionState?.(sessionState(sessionId));
	};
	const settleClaim = (requestId: string) => {
		const pending = claims.get(requestId);
		if (!pending) return;
		clearTimeout(pending.timer);
		claims.delete(requestId);
		pending.resolve(sessionState(pending.sessionId));
	};
	let socket: Duplex | null = null;
	let retryTimer: ReturnType<typeof setTimeout> | null = null;
	let backoff = BACKOFF_INIT_MS;
	let buffer = "";
	let decoder = new StringDecoder("utf8");
	let connectionEpoch = 0;
	let helloVersion = PROTOCOL_VERSION;
	// The head keeps the lane until execute actually settles, even after
	// cancellation or reconnection. Waiting entries can be removed in O(1).
	const lanes = new Map<string, { jobs: Set<CommandJob>; closing: boolean }>();
	const activeCommands = new Map<string, CommandJob>();
	const setState = (next: BrowserRuntimeState) => {
		if (disposed || state === next) return;
		state = next;
		options.onStateChange?.(state);
	};
	const setConnected = (value: boolean) => {
		if (connected === value) return;
		connected = value;
		if (!value) {
			for (const requestId of claims.keys()) settleClaim(requestId);
		}
		publishSessions();
	};

	const sendCancelledResultOnTarget = (command: BrowserRuntimeCommand, target: Duplex) => {
		if (target.destroyed) return;
		const frame = `${JSON.stringify({
			type: "result",
			requestId: command.requestId,
			ok: false,
			error: { code: "BROWSER_COMMAND_CANCELED", message: "Browser runtime link closed" },
		})}\n`;
		try {
			target.write(frame);
		} catch {
			// Socket already torn down; the daemon will observe disconnect.
		}
	};

	// Only the broker's opaque request ID and timing data. The engine's reported
	// wall time overlaps dispatchMs.
	const recordTiming = (job: CommandJob, outcome: string, result?: unknown) => {
		if (job.command.action !== "run") return;
		try {
			const now = job.settled ?? performance.now();
			const repl = result as { durationMs?: unknown; ok?: unknown } | undefined;
			log(`browser-runtime-link: run-timing ${JSON.stringify({
				requestId: job.command.requestId,
				outcome: outcome === "completed" && repl?.ok === false ? "script-error" : outcome,
				queueLimitMs: job.queueLimit,
				queueMs: Math.round((job.started ?? now) - job.enqueued),
				dispatchMs: job.started === undefined ? 0 : Math.round(now - job.started),
				replWallMs: typeof repl?.durationMs === "number" ? repl.durationMs : undefined,
				cancelToSettleMs: job.cancelled === undefined ? undefined : Math.round(now - job.cancelled),
			})}`);
		} catch {
			// Diagnostics must not block dispatch, cleanup or the next command.
		}
	};

	const cancelConnectionCommands = () => {
		for (const job of activeCommands.values()) {
			if (job.settled === undefined) sendCancelledResultOnTarget(job.command, job.target);
			clearTimeout(job.timer);
			if (job.started === undefined) {
				lanes.get(job.command.sessionId)?.jobs.delete(job);
				recordTiming(job, "disconnected-before-dispatch");
			} else if (job.settled === undefined) job.cancelled ??= performance.now();
			job.controller.abort();
		}
		activeCommands.clear();
	};

	const clearRetry = () => {
		if (retryTimer !== null) {
			clearTimeout(retryTimer);
			retryTimer = null;
		}
	};

	const destroySocket = () => {
		if (!socket) return;
		const target = socket;
		cancelConnectionCommands();
		connectionEpoch += 1;
		target.removeAllListeners();
		// A WebSocket stream can fail asynchronously when closed during its handshake.
		target.on("error", () => undefined);
		target.destroy();
		socket = null;
	};

	const send = async (message: unknown, target: Duplex, epoch: number): Promise<void> => {
		if (socket !== target || connectionEpoch !== epoch || target.destroyed) return;
		const frame = `${JSON.stringify(message)}\n`;
		if (Buffer.byteLength(frame, "utf8") > MAX_RESULT_BYTES) {
			throw Object.assign(new Error(`Browser result exceeds ${MAX_RESULT_BYTES} bytes`), {
				code: "BROWSER_RESULT_TOO_LARGE",
			});
		}
		await new Promise<void>((resolve, reject) => {
			const onError = (error: Error) => {
				target.off("error", onError);
				reject(error);
			};
			target.once("error", onError);
			target.write(frame, (error) => {
				target.off("error", onError);
				if (error) reject(error);
				else resolve();
			});
		});
	};

	const sendCancelledResult = async (
		command: BrowserRuntimeCommand,
		target: Duplex,
		epoch: number,
	) => {
		try {
			await send(
				{
					type: "result",
					requestId: command.requestId,
					ok: false,
					error: { code: "BROWSER_COMMAND_CANCELED", message: "Browser runtime link closed" },
				},
				target,
				epoch,
			);
		} catch {
			// Socket already torn down; the daemon will observe disconnect.
		}
	};

	const respond = async (job: CommandJob) => {
		const { command, target, epoch, controller } = job;
		let result: unknown;
		let outcome = "completed";
		try {
			controller.signal.throwIfAborted();
			result = await options.execute(command, controller.signal, { receivedAt: job.receivedAt });
			if (command.action === "__destroy-session") {
				sessions.delete(command.sessionId);
				sessionStates.delete(command.sessionId);
				for (const [requestId, claim] of claims) if (claim.sessionId === command.sessionId) settleClaim(requestId);
			}
			controller.signal.throwIfAborted();
			job.settled = performance.now();
			await send({ type: "result", requestId: command.requestId, ok: true, result }, target, epoch);
		} catch (error) {
			outcome = job.settled === undefined ? "dispatch-error" : "response-error";
			job.settled ??= performance.now();
			if (controller.signal.aborted) {
				outcome = "cancelled";
				if (activeCommands.get(command.requestId) === job) {
					await sendCancelledResult(command, target, epoch);
				}
				return;
			}
			const normalized = normalizeCommandError(error);
			try {
				await send({ type: "result", requestId: command.requestId, ok: false, error: normalized }, target, epoch);
			} catch (sendError) {
				log(`browser-runtime-link: response failed: ${String(sendError)}`);
				target.destroy();
			}
		} finally {
			if (activeCommands.get(command.requestId) === job) {
				activeCommands.delete(command.requestId);
			}
			recordTiming(job, outcome, result);
		}
	};

	const refuseQueued = (job: CommandJob, timedOut: boolean) => {
		const { command, target, epoch } = job;
		if (job.started !== undefined || activeCommands.get(command.requestId) !== job) return;
		clearTimeout(job.timer);
		lanes.get(command.sessionId)?.jobs.delete(job);
		activeCommands.delete(command.requestId);
		recordTiming(job, timedOut ? "queue-timeout" : "cancelled-before-dispatch");
		const error = timedOut
			? {
				code: "AGENT_BROWSER_TIMEOUT",
				message: `Browser run queue timeout after ${job.queueLimit} ms. This script did not start. Earlier work may still be active.`,
			}
			: { code: "BROWSER_COMMAND_CANCELED", message: "Browser command canceled before dispatch" };
		void send({ type: "result", requestId: command.requestId, ok: false, error }, target, epoch)
			.catch(() => target.destroy());
	};

	const cancelJob = (job: CommandJob) => {
		if (job.started === undefined) refuseQueued(job, false);
		else if (job.settled === undefined) {
			job.cancelled ??= performance.now();
			job.controller.abort();
		}
	};

	const drain = async (sessionId: string, lane: Set<CommandJob>) => {
		// Let a cancel later in the same socket chunk withdraw the command.
		await Promise.resolve();
		for (const job of lane) {
			const now = performance.now();
			if (job.queueLimit !== undefined && now - job.enqueued >= job.queueLimit) {
				refuseQueued(job, true);
				continue;
			}
			clearTimeout(job.timer);
			job.started = now;
			await respond(job);
			lane.delete(job);
		}
		lanes.delete(sessionId);
	};

	const enqueue = (command: BrowserRuntimeCommand, target: Duplex, epoch: number) => {
		const { sessionId, requestId } = command;
		if (activeCommands.has(requestId)) return;
		const existing = lanes.get(sessionId);
		const lane = existing ?? { jobs: new Set<CommandJob>(), closing: false };
		const job: CommandJob = {
			command, target, epoch, controller: new AbortController(), enqueued: performance.now(), receivedAt: Date.now(),
		};
		activeCommands.set(requestId, job);
		if (lane.closing) {
			refuseQueued(job, false);
			return;
		}
		if (command.action === "__destroy-session") {
			// Do not wait behind running work or execute stale writes.
			lane.closing = true;
			for (const prior of lane.jobs) cancelJob(prior);
		}
		if (command.action === "run" && lane.jobs.size) {
			const requested = command.args?.timeoutMs;
			job.queueLimit = typeof requested === "number" && Number.isFinite(requested) && requested >= 1
				? Math.min(Math.trunc(requested), MAX_RUN_QUEUE_MS) : MAX_RUN_QUEUE_MS;
			job.timer = setTimeout(() => refuseQueued(job, true), job.queueLimit);
		}
		lane.jobs.add(job);
		if (!existing) {
			lanes.set(sessionId, lane);
			void drain(sessionId, lane.jobs);
		}
	};

	const consumeLine = (line: string, target: Duplex, epoch: number, handshake: Handshake) => {
		if (!line.trim()) return;
		let message: BrowserRuntimeCommand | BrowserRuntimeCancel | SessionStateMessage | { type: "hello-ok" | "hello-rejected" | "rejected" | "ping"; error?: BrowserRuntimeCommandError };
		try {
			message = JSON.parse(line);
		} catch {
			return;
		}
		if (!message || typeof message !== "object") return;
		if (message.type === "hello-ok") {
			runtimeError = undefined;
			handshake.accept();
			if (!connected) return;
			for (const sessionId of sessions) {
				if (!helloSessions.has(sessionId) && ![...claims.values()].some((claim) => claim.sessionId === sessionId)) void attachSession(sessionId, false);
			}
			backoff = BACKOFF_INIT_MS;
			return;
		}
		if (message.type === "hello-rejected" || message.type === "rejected") {
			runtimeError = isCommandError(message.error) ? message.error : { code: "BROWSER_RUNTIME_REJECTED", message: "Browser runtime registration was rejected" };
			setConnected(false);
			publishSessions();
			handshake.refuse(runtimeError);
			target.destroy();
			return;
		}
		if (message.type === "session-state") {
			if (typeof message.sessionId !== "string" || typeof message.owned !== "boolean" || !Number.isSafeInteger(message.revision) || !sessions.has(message.sessionId)) return;
			const previous = sessionStates.get(message.sessionId);
			if (!previous || message.revision >= previous.revision) {
				sessionStates.set(message.sessionId, { ...message, error: isCommandError(message.error) ? message.error : undefined });
				options.onSessionState?.(sessionState(message.sessionId));
			}
			if (message.requestId && claims.get(message.requestId)?.sessionId === message.sessionId) settleClaim(message.requestId);
			return;
		}
		if (message.type === "ping") {
			// Liveness is answered outside the per-session command chains so a
			// wedged operation can never starve the heartbeat.
			void send({ type: "pong" }, target, epoch).catch(() => target.destroy());
			return;
		}
		if (message.type === "cancel" && typeof message.requestId === "string") {
			const job = activeCommands.get(message.requestId);
			if (job) cancelJob(job);
			return;
		}
		const command = message as BrowserRuntimeCommand;
		command.sessionId ??= "";
		if (
			command.type !== "command" ||
			typeof command.requestId !== "string" ||
			typeof command.sessionId !== "string" ||
			typeof command.action !== "string"
		) {
			return;
		}
		if (!command.action.startsWith("__")) {
			sessions.add(command.sessionId);
			if (!sessionStates.has(command.sessionId)) {
				sessionStates.set(command.sessionId, { type: "session-state", sessionId: command.sessionId, owned: true, revision: 0 });
				options.onSessionState?.(sessionState(command.sessionId));
			}
		}
		enqueue(command, target, epoch);
	};

	const consume = (chunk: Buffer, target: Duplex, epoch: number, handshake: Handshake) => {
		if (socket !== target || connectionEpoch !== epoch) return;
		buffer += decoder.write(chunk);
		for (;;) {
			const newline = buffer.indexOf("\n");
			if (newline < 0) {
				if (Buffer.byteLength(buffer, "utf8") > MAX_COMMAND_BYTES) {
					log("browser-runtime-link: oversized command frame; reconnecting");
					target.destroy();
				}
				return;
			}
			const line = buffer.slice(0, newline);
			buffer = buffer.slice(newline + 1);
			if (Buffer.byteLength(line, "utf8") > MAX_COMMAND_BYTES) {
				log("browser-runtime-link: oversized command frame; reconnecting");
				target.destroy();
				return;
			}
			consumeLine(line, target, epoch, handshake);
		}
	};

	const scheduleReconnect = () => {
		if (disposed) return;
		clearRetry();
		const delay = backoff;
		backoff = Math.min(backoff * 2, BACKOFF_MAX_MS);
		retryTimer = setTimeout(connect, delay);
	};

	function connect() {
		if (disposed) return;
		destroySocket();
		sessionStates.clear();
		buffer = "";
		decoder = new StringDecoder("utf8");
		const epoch = ++connectionEpoch;
		const ws = address instanceof URL ? new WebSocket(address, { handshakeTimeout: 8_000, maxPayload: MAX_COMMAND_BYTES }) : null;
		const next: Duplex = options.dial ? options.dial() : ws ? createWebSocketStream(ws, { decodeStrings: false }) : typeof address === "string" ? net.connect(address) : net.connect(address as net.TcpNetConnectOpts);
		socket = next;
		let opened = false;
		let accepted = false;
		let refused = false;
		let downgraded = false;
		// A TCP connect is not an accepted link: only the daemon's answer to the
		// hello settles the handshake. Treating connect as success flipped the state
		// and reset the backoff on every refused attempt (#6466).
		const handshake: Handshake = {
			accept: () => {
				if (accepted || refused || socket !== next || connectionEpoch !== epoch) return;
				accepted = true;
				unansweredStreak = 0;
				backoff = BACKOFF_INIT_MS;
				setConnected(true);
				setState(CONNECTED);
				log("browser-runtime-link: connected");
			},
			refuse: (error) => {
				if (accepted || refused || socket !== next || connectionEpoch !== epoch) return;
				if (error?.code === "BROWSER_RUNTIME_PROTOCOL_MISMATCH" && helloVersion === PROTOCOL_VERSION) {
					helloVersion = FALLBACK_PROTOCOL_VERSION;
					downgraded = true;
					log(`browser-runtime-link: ${error.message}; retrying as v${FALLBACK_PROTOCOL_VERSION}`);
					next.destroy();
					return;
				}
				refused = true;
				// Keep the daemon's reason: a stale token, a protocol mismatch and a
				// malformed hello are all refusals, with different causes.
				const reason = error ? `${error.code}: ${error.message}` : "no reason given";
				log(
					`browser-runtime-link: the Orchestrator daemon refused this app's browser runtime (${reason}); ` +
						"run `ao stop`, then reopen Orchestrator.",
				);
				setState({ ...REJECTED, rejectionCode: error?.code });
				// A refused token cannot be retried into acceptance, so the caller may
				// have to retire the daemon it adopted instead of waiting for a redial.
				options.onHandshakeRejected?.(handshakeRejectionReason(error));
			},
		};
		const ready = () => {
			if (disposed) {
				next.destroy();
				return;
			}
			opened = true;
			// Both transports must acknowledge the v4 registration before accepting claims.
			helloSessions = new Set(sessions);
			void send({ type: "hello", version: helloVersion, runtimeId, sessions: [...helloSessions], token: options.token, run: options.run, ...(options.rows ? { rows: options.rows() } : {}) }, next, epoch).catch((error) => {
				log(`browser-runtime-link: hello failed: ${String(error)}`);
				next.destroy();
			});
		};
		if (options.dial) ready();
		else if (ws) ws.on("open", ready);
		else next.on("connect", ready);
		next.on("data", (chunk) => consume(chunk, next, epoch, handshake));
		next.on("error", (error) => log(`browser-runtime-link: error: ${error.message}`));
		let connectionTornDown = false;
		const tearDownConnection = () => {
			if (connectionTornDown || socket !== next || connectionEpoch !== epoch) return;
			connectionTornDown = true;
			setConnected(false);
			cancelConnectionCommands();
			socket = null;
			connectionEpoch += 1;
			// The same token would be refused again. Stay down until the user asks to
			// reconnect or the daemon changes, both of which build a new link.
			if (refused) return;
			if (downgraded) {
				scheduleReconnect();
				return;
			}
			// The next dial may reach an upgraded daemon.
			helloVersion = PROTOCOL_VERSION;
			if (accepted) {
				// A daemon restart or replaced link. Redial at once, and report a
				// disconnect only if that attempt fails too.
				setState(CONNECTING);
			} else {
				// An unreachable daemon, a transport error, or an older daemon closing on
				// a hello it refused. None of these proves a refusal, so keep retrying
				// without resetting the backoff.
				unansweredStreak += 1;
				if (unansweredStreak === 1) log("browser-runtime-link: link closed before the daemon answered the hello; retrying");
				// A daemon predating hello-rejected refuses a stale token by simply
				// hanging up, so this is the only signal the recovery path gets for it.
				// An accepted link that drops is an ordinary disconnect, reported above
				// instead, and must never retire a healthy daemon.
				if (opened) options.onHandshakeRejected?.(HANDSHAKE_CLOSED_BEFORE_ACCEPT);
				setState(BROWSER_RUNTIME_DISCONNECTED);
			}
			if (!disposed) scheduleReconnect();
		};
		// Cancel while the socket may still accept writes; 'close' can arrive too late.
		next.on("end", tearDownConnection);
		next.on("close", tearDownConnection);
	}

	function attachSession(sessionId: string, takeover: boolean): Promise<BrowserRuntimeSessionState> {
		if (disposed) return Promise.resolve(sessionState(sessionId));
		sessions.add(sessionId);
		if (!connected || !socket) return Promise.resolve(sessionState(sessionId));
		const target = socket, epoch = connectionEpoch, requestId = randomUUID();
		const previous = sessionStates.get(sessionId);
		return new Promise((resolve) => {
			const timer = setTimeout(() => {
				if (sessionStates.get(sessionId) === previous) {
					sessionStates.set(sessionId, { type: "session-state", sessionId, owned: false, revision: previous?.revision ?? 0, error: { code: "BROWSER_RUNTIME_TIMEOUT", message: "Browser ownership request timed out" } });
					options.onSessionState?.(sessionState(sessionId));
				}
				settleClaim(requestId);
			}, 8_000);
			claims.set(requestId, { sessionId, resolve, timer });
			void send({ type: "attach-session", requestId, sessionId, takeover }, target, epoch).catch(() => target.destroy());
		});
	}

	options.onStateChange?.(state);
	connect();
	return {
		get state() { return state; },
		runtimeId,
		get sessions() { return [...sessions]; },
		sessionState,
		attachSession,

		get connected() {
			return connected;
		},
		reconnect() {
			if (disposed) return;
			setConnected(false);
			setState(CONNECTING);
			clearRetry();
			connect();
		},
		dispose() {
			disposed = true;
			setConnected(false);
			clearRetry();
			destroySocket();
		},
		async sendRows(rows: string[]) {
			if (!socket) return;
			await send({ type: "rows", rows }, socket, connectionEpoch).catch(() => undefined);
		},
	};
}

function normalizeCommandError(error: unknown): BrowserRuntimeCommandError {
	if (isCommandError(error)) {
		return { code: error.code, message: error.message };
	}
	return {
		code: "BROWSER_COMMAND_FAILED",
		message: error instanceof Error ? error.message : "Browser command failed",
	};
}

function isCommandError(error: unknown): error is BrowserRuntimeCommandError {
	return Boolean(
		error &&
		typeof error === "object" &&
		typeof (error as BrowserRuntimeCommandError).code === "string" &&
		typeof (error as BrowserRuntimeCommandError).message === "string",
	);
}
