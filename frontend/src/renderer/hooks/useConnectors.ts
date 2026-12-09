import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import { apiErrorException } from "../lib/api-error-exception";
import { clientForSessionHost } from "../lib/host-clients";
import { classifyHostError, hostErrorCode, type HostErrorKind } from "../lib/host-error";
import { isLocal, type HostId } from "../lib/hosts";
import { usesPreviewWorkspaceData } from "../lib/preview-mode";
import { useConnectedHosts } from "./useHostConnection";
import { recheckRemoteHost } from "./useWorkspaceQuery";

export type Connector = components["schemas"]["ConnectorResponse"];
export type ConnectorInput = components["schemas"]["ConnectorRequest"];
export type ConnectorImportCandidate = components["schemas"]["ConnectorImportCandidateResponse"];
export type ConnectorSignIn = components["schemas"]["ConnectorSignInResponse"];
export type SessionConnector = components["schemas"]["SessionConnectorResponse"];
export type ConnectorProposal = components["schemas"]["ConnectorProposalResponse"];

/**
 * Every call below takes the host that owns the connectors. Left out (or "local"), it is
 * this computer's daemon, as before. Connectors are one machine's configuration: a key,
 * a sign-in and a status belong to the daemon that holds them, so a request never names
 * two hosts and a bare connector id is never looked up across hosts.
 */
type ConnectorHost = HostId | undefined;

const remoteHost = (hostId: ConnectorHost): HostId | undefined => (hostId && !isLocal(hostId) ? hostId : undefined);

export const connectorsQueryKey = ["connectors"] as const;
/** A host's own list, apart from this computer's so that no invalidation or write reaches the wrong one. */
export const remoteConnectorsQueryKey = (hostId: HostId) => ["remote-connectors", hostId] as const;
export const connectorsQueryKeyForHost = (hostId?: ConnectorHost) => {
	const remote = remoteHost(hostId);
	return remote ? remoteConnectorsQueryKey(remote) : connectorsQueryKey;
};
export const connectorImportQueryKey = ["connectors", "import"] as const;
export const sessionConnectorsQueryKey = (sessionId: string, hostId?: string) => ["connectors", "session", hostId ?? "local", sessionId] as const;
export const sessionProposalsQueryKey = (sessionId: string, hostId?: string) => ["connectors", "proposals", hostId ?? "local", sessionId] as const;

const previewStamp = new Date(0).toISOString();

const previewConnectors: Connector[] = [
	{ id: "p1", key: "linear", name: "Linear", transport: "http", url: "https://mcp.linear.app/mcp", args: [], envKeys: [], headerKeys: [], auth: "oauth", signedIn: true, enabled: true, status: "connected", tools: ["list_issues", "create_issue", "update_issue"], createdAt: previewStamp, updatedAt: previewStamp },
	{ id: "p2", key: "sentry", name: "Sentry", transport: "http", url: "https://mcp.sentry.dev/mcp", args: [], envKeys: [], headerKeys: [], auth: "oauth", signedIn: false, enabled: true, status: "needs_signin", tools: [], createdAt: previewStamp, updatedAt: previewStamp },
	{ id: "p3", key: "files", name: "files", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-filesystem", "~/notes"], envKeys: [], headerKeys: [], auth: "none", signedIn: false, enabled: false, status: "unchecked", tools: [], createdAt: previewStamp, updatedAt: previewStamp },
];

/** A failed request to a connector route, with what a caller needs to react to it. */
export type ConnectorRequestError = Error & { code?: string; status?: number; hostId?: HostId };

/**
 * What a connector request failure means for the person looking at it: the shared host
 * kinds, plus the refusals a host gives a caller on another machine for a connector that
 * only its own machine may hold (a command, a server on the machine itself, a sign-in
 * whose page carries a key from the address).
 */
export type ConnectorErrorKind = HostErrorKind | "onHostOnly";

/** The code of a host whose answers do not say that they hide secrets from another machine. */
export const HOST_OUTDATED_CODE = "CONNECTOR_HOST_OUTDATED";

const ON_HOST_ONLY_CODES: ReadonlySet<string | undefined> = new Set([
	"CONNECTOR_COMMAND_LOOPBACK_REQUIRED",
	"CONNECTOR_LOOPBACK_REQUIRED",
	"CONNECTOR_SIGNIN_ON_THIS_MACHINE",
]);

export function classifyConnectorError(error: unknown): ConnectorErrorKind {
	const code = hostErrorCode(error);
	if (code === HOST_OUTDATED_CODE) return "unsupported";
	return ON_HOST_ONLY_CODES.has(code) ? "onHostOnly" : classifyHostError(error);
}

/**
 * A failure of a request to `hostId`'s daemon. A request that never got an answer, or one
 * a gateway or credential refused, asks the app to check that host again, as its project
 * and session reads do.
 */
function requestFailure(hostId: ConnectorHost, error: unknown, response?: Response): ConnectorRequestError {
	const remote = remoteHost(hostId);
	if (remote) recheckRemoteHost(remote, response?.status);
	return Object.assign(apiErrorException(error), { code: hostErrorCode(error), status: response?.status, hostId: remote });
}

/** A request that rejected without an answer (the host is unreachable). */
function networkFailure(hostId: ConnectorHost, cause: unknown): never {
	const remote = remoteHost(hostId);
	if (remote) recheckRemoteHost(remote);
	throw cause;
}

/** The host answered with success but with nothing where a body belongs. */
function emptyAnswer(): AoError {
	return new AoError("CONNECTOR_RESPONSE_EMPTY", "The host's answer had no content");
}

/** Sends one request to the host's daemon and returns its body, or throws the sorted failure. */
async function settle<D>(hostId: ConnectorHost, request: Promise<{ data?: D; error?: unknown; response: Response }>): Promise<D> {
	const { data, error, response } = await request.catch((cause: unknown) => networkFailure(hostId, cause));
	if (error) throw requestFailure(hostId, error, response);
	if (data === undefined) throw emptyAnswer();
	return data;
}

/** The same for a request whose success has no body (a removal). */
async function settleVoid(hostId: ConnectorHost, request: Promise<{ error?: unknown; response: Response }>): Promise<void> {
	const { error, response } = await request.catch((cause: unknown) => networkFailure(hostId, cause));
	if (error) throw requestFailure(hostId, error, response);
}

/**
 * A host's daemon from before connectors were hidden from other machines answers a
 * command's arguments and the keys in an address as they are stored. It cannot be told
 * from a newer one by any route, so a host's answer must say it was redacted. One that
 * does not is refused here, before it reaches the cache or the page.
 */
function requireRedacted<T extends { redacted?: boolean }>(hostId: ConnectorHost, answers: readonly T[]): void {
	const remote = remoteHost(hostId);
	if (remote && answers.some((answer) => answer.redacted !== true)) {
		throw Object.assign(new AoError(HOST_OUTDATED_CODE, "The host's answer does not hide secrets from other machines"), { hostId: remote });
	}
}

async function one(hostId: ConnectorHost, request: Promise<{ data?: { connector: Connector }; error?: unknown; response: Response }>): Promise<Connector> {
	const { connector } = await settle(hostId, request);
	requireRedacted(hostId, [connector]);
	return connector;
}

export const connectorsApi = {
	async list(hostId?: ConnectorHost): Promise<Connector[]> {
		if (usesPreviewWorkspaceData) return previewConnectors;
		const data = await settle(hostId, clientForSessionHost(hostId).GET("/api/v1/connectors"));
		requireRedacted(hostId, data.connectors);
		return data.connectors;
	},
	get: (connectorId: string, hostId?: ConnectorHost) =>
		one(hostId, clientForSessionHost(hostId).GET("/api/v1/connectors/{connectorId}", { params: { path: { connectorId } } })),
	create: (body: ConnectorInput, hostId?: ConnectorHost) => one(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors", { body })),
	update: (connectorId: string, body: ConnectorInput, hostId?: ConnectorHost) =>
		one(hostId, clientForSessionHost(hostId).PATCH("/api/v1/connectors/{connectorId}", { params: { path: { connectorId } }, body })),
	test: (connectorId: string, hostId?: ConnectorHost) =>
		one(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/{connectorId}/test", { params: { path: { connectorId } } })),
	signOut: (connectorId: string, hostId?: ConnectorHost) =>
		one(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/{connectorId}/disconnect", { params: { path: { connectorId } } })),
	async startOwnSignIn(sessionId: string, server: string, hostId?: ConnectorHost): Promise<components["schemas"]["ConversationMCPSignInResponse"]> {
		const data = await settle(hostId, clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/mcp/sign-in", { params: { path: { sessionId } }, body: { server } }));
		return data;
	},
	async finishOwnSignIn(sessionId: string, server: string, callbackUrl: string, hostId?: ConnectorHost): Promise<void> {
		await settleVoid(hostId, clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/mcp/sign-in/finish", { params: { path: { sessionId } }, body: { server, callbackUrl } }));
	},
	async setOwnEnabled(sessionId: string, server: string, enabled: boolean, hostId?: ConnectorHost): Promise<void> {
		await settleVoid(hostId, clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/mcp/enabled", { params: { path: { sessionId } }, body: { server, enabled } }));
	},
	finishSignIn: (connectorId: string, callbackUrl: string, hostId?: ConnectorHost) =>
		one(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/{connectorId}/connect/finish", { params: { path: { connectorId } }, body: { callbackUrl } })),
	async remove(connectorId: string, hostId?: ConnectorHost): Promise<void> {
		await settleVoid(hostId, clientForSessionHost(hostId).DELETE("/api/v1/connectors/{connectorId}", { params: { path: { connectorId } } }));
	},
	async startSignIn(connectorId: string, hostId?: ConnectorHost): Promise<ConnectorSignIn> {
		if (usesPreviewWorkspaceData) {
			const connector = previewConnectors.find((one) => one.id === connectorId) ?? (previewConnectors[0] as Connector);
			return { authorizationUrl: "https://mcp.example.com/authorize", callbackUrl: "http://127.0.0.1:3011/oauth/mcp/callback", connector };
		}
		const data = await settle(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/{connectorId}/connect", { params: { path: { connectorId } } }));
		requireRedacted(hostId, [data.connector]);
		return data;
	},
	// Reading the agents' configuration files is a thing only this computer does: a host refuses it from another machine.
	async importCandidates(): Promise<ConnectorImportCandidate[]> {
		if (usesPreviewWorkspaceData) return [];
		const data = await settle(undefined, clientForSessionHost().GET("/api/v1/connectors/import"));
		return data.candidates;
	},
	async importChosen(ids: string[], values: Record<string, Record<string, string>>): Promise<Connector[]> {
		const data = await settle(undefined, clientForSessionHost().POST("/api/v1/connectors/import", { body: { ids, values } }));
		return data.connectors;
	},
	async sessionProposals(sessionId: string, hostId?: ConnectorHost): Promise<ConnectorProposal[]> {
		if (usesPreviewWorkspaceData) return [];
		const data = await settle(hostId, clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/connectors/proposals", { params: { path: { sessionId } } }));
		requireRedacted(hostId, data.proposals);
		return data.proposals;
	},
	async approveProposal(proposalId: string, body: { projectId?: string; values?: Record<string, string> }, hostId?: ConnectorHost): Promise<Connector> {
		const data = await settle(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/proposals/{proposalId}/approve", { params: { path: { proposalId } }, body }));
		requireRedacted(hostId, [data.connector]);
		return data.connector;
	},
	async declineProposal(proposalId: string, hostId?: ConnectorHost): Promise<void> {
		await settleVoid(hostId, clientForSessionHost(hostId).POST("/api/v1/connectors/proposals/{proposalId}/decline", { params: { path: { proposalId } } }));
	},
	async forSession(sessionId: string, hostId?: ConnectorHost): Promise<SessionConnector[]> {
		if (usesPreviewWorkspaceData) return [];
		const data = await settle(hostId, clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/connectors", { params: { path: { sessionId } } }));
		return data.connectors;
	},
};

// This computer's daemon answers at once, so its list follows closely; a host is read less often.
const LOCAL_POLL_MS = 3_000;
const REMOTE_POLL_MS = 10_000;

function connectorsQueryOptions(hostId: ConnectorHost, connected = true) {
	const remote = remoteHost(hostId);
	return {
		queryKey: connectorsQueryKeyForHost(hostId),
		queryFn: () => connectorsApi.list(hostId),
		refetchInterval: remote ? REMOTE_POLL_MS : LOCAL_POLL_MS,
		// A host's last list is kept for the whole session (it is small), so reopening the page while the host is away still shows it.
		...(remote ? { retry: 1, enabled: connected, gcTime: Number.POSITIVE_INFINITY } : {}),
	};
}

export function useConnectors(hostId?: HostId) {
	const connected = useConnectedHosts();
	const remote = remoteHost(hostId);
	// A host that is not connected is not asked; whatever was read from it stays.
	return useQuery(connectorsQueryOptions(hostId, !remote || connected.includes(remote)));
}

// What a request holds can be a secret value (a header, a key in an address). The
// mutation is dropped when its page lets go of it, and a caller resets it after a save.
const SECRET_BEARING = { gcTime: 0 } as const;

function replaceIn(connector: Connector) {
	return (current: Connector[] | undefined) => current?.map((item) => (item.id === connector.id ? connector : item));
}

/**
 * Each mutation carries the host it was started for, and its request and every cache
 * write use that one. The options of a pending mutation are replaced on every render, so
 * a host held by the hook could change (the user picks another host) before the answer
 * comes back, and the answer would then land in the other host's list.
 */
type OnHost = { hostId?: HostId };
export type CreateConnectorVariables = OnHost & { body: ConnectorInput };
export type UpdateConnectorVariables = OnHost & { id: string; body: ConnectorInput };
export type ConnectorIdVariables = OnHost & { id: string };

export function useCreateConnector() {
	const client = useQueryClient();
	return useMutation({
		...SECRET_BEARING,
		mutationFn: ({ hostId, body }: CreateConnectorVariables) => connectorsApi.create(body, hostId),
		onSuccess: (connector, { hostId }) => client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), (current) => current && [...current, connector]),
	});
}

export function useUpdateConnector() {
	const client = useQueryClient();
	return useMutation({
		...SECRET_BEARING,
		mutationFn: ({ hostId, id, body }: UpdateConnectorVariables) => connectorsApi.update(id, body, hostId),
		onMutate: async ({ hostId, id, body }) => {
			// Only a switch is shown at once. Anything else may hold secret values and waits for the host's answer.
			const onlyEnabled = body.enabled !== undefined && Object.keys(body).length === 1;
			if (!onlyEnabled) return { previousEnabled: undefined };
			const key = connectorsQueryKeyForHost(hostId);
			await client.cancelQueries({ queryKey: key });
			const previousEnabled = client.getQueryData<Connector[]>(key)?.find((item) => item.id === id)?.enabled;
			client.setQueryData<Connector[]>(key, (current) => current?.map((item) => (item.id === id ? { ...item, enabled: body.enabled as boolean } : item)));
			return { previousEnabled };
		},
		// Put back only this connector's switch. Another connector may have changed or gone while this one was pending.
		onError: (_error, { hostId, id }, context) => {
			if (context?.previousEnabled === undefined) return;
			client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), (current) => current?.map((item) => (item.id === id ? { ...item, enabled: context.previousEnabled as boolean } : item)));
		},
		onSuccess: (connector, { hostId }) => client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), replaceIn(connector)),
	});
}

export function useTestConnector() {
	const client = useQueryClient();
	return useMutation({
		mutationFn: ({ hostId, id }: ConnectorIdVariables) => connectorsApi.test(id, hostId),
		onSuccess: (connector, { hostId }) => client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), replaceIn(connector)),
	});
}

export function useSignOutConnector() {
	const client = useQueryClient();
	return useMutation({
		mutationFn: ({ hostId, id }: ConnectorIdVariables) => connectorsApi.signOut(id, hostId),
		onSuccess: (connector, { hostId }) => client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), replaceIn(connector)),
	});
}

export function useRemoveConnector() {
	const client = useQueryClient();
	return useMutation({
		mutationFn: ({ hostId, id }: ConnectorIdVariables) => connectorsApi.remove(id, hostId),
		onSuccess: (_removed, { hostId, id }) => client.setQueryData<Connector[]>(connectorsQueryKeyForHost(hostId), (current) => current?.filter((item) => item.id !== id)),
	});
}

export function splitCommandLine(line: string): string[] {
	const out: string[] = [];
	let word = "";
	let quote = "";
	let open = false;
	for (let i = 0; i < line.length; i += 1) {
		const ch = line[i] as string;
		const next = line[i + 1];
		if (quote) {
			if (ch === quote) quote = "";
			else if (quote === '"' && ch === "\\" && (next === '"' || next === "\\")) {
				word += next;
				i += 1;
			} else word += ch;
		} else if (ch === '"' || ch === "'") {
			quote = ch;
			open = true;
		} else if (ch === "\\" && next !== undefined && /[\s"'\\]/.test(next)) {
			word += next;
			open = true;
			i += 1;
		} else if (/\s/.test(ch)) {
			if (open || word) out.push(word);
			word = "";
			open = false;
		} else {
			word += ch;
		}
	}
	if (open || word) out.push(word);
	return out;
}

export function joinCommandLine(words: readonly string[]): string {
	return words
		.map((word) => (word !== "" && !/[\s"'\\]/.test(word) ? word : `"${word.replace(/[\\"]/g, "\\$&")}"`))
		.join(" ");
}

export function connectorKeyFrom(name: string): string {
	return name.toLowerCase().replace(/[^a-z0-9_-]+/g, "-").replace(/_{2,}/g, "_").replace(/^[-_]+|-+$/g, "").slice(0, 32);
}
