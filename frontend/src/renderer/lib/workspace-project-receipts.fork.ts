import { type QueryClient, replaceEqualDeep } from "@tanstack/react-query";
import { useMemo, useRef, type RefObject } from "react";
import { optimisticProjectRemovalsVersion } from "../hooks/optimistic-project-removals";
import { CLOUD_PROJECT_KIND, type WorkspaceSummary } from "../types/workspace";
import { clientForHost, connectedHosts } from "./host-clients";
import { hiddenProjectKey } from "./sidebar-order";
import type { CloudOrderOrigin, ProjectGroupSnapshot } from "./sidebar-order.fork";

type ProjectRead = {
	kind: "local" | "remote" | "cloud" | "shared";
	ids: readonly string[];
	ordinaryIds?: readonly string[];
	generation: number;
	startedAt: number;
	complete: boolean;
	scope?: string;
	connection?: ReturnType<typeof clientForHost>;
};

type CloudReadScope = { enabled: boolean; ready: boolean; orgId?: string; scope: string; sharedScope: string };
type ProjectGroupQueryKeys = { local: readonly unknown[]; own: readonly unknown[]; shared: readonly unknown[]; org: readonly unknown[] };
export type ProjectGroupConfirmation = {
	client: QueryClient;
	local: readonly unknown[];
	cloud?: { orgId: string; own: readonly unknown[]; shared: readonly unknown[]; org: readonly unknown[]; scope: string; sharedScope: string; current: RefObject<CloudReadScope> };
};
export type RemoteProjectGroupConfirmations = ReadonlyMap<string, readonly unknown[]>;

const projectReads = new WeakMap<object, ProjectRead>();
const cloudWorkspaceOrigins = new WeakMap<WorkspaceSummary, { confirmation: ProjectGroupConfirmation; origin: CloudOrderOrigin } | null>();
let projectReadSequence = 0;

export function beginProjectRead(): { generation: number; startedAt: number } {
	return { generation: optimisticProjectRemovalsVersion(), startedAt: ++projectReadSequence };
}

export function projectReadBoundary(): number {
	return projectReadSequence;
}

export function stampProjectRead<T extends object>(data: T, read: ProjectRead): T {
	if (read.generation === optimisticProjectRemovalsVersion()) projectReads.set(data, read);
	else projectReads.delete(data);
	return data;
}

export function transferProjectRead(next: unknown, shared: unknown): unknown {
	const read = next && typeof next === "object" ? projectReads.get(next) : undefined;
	if (shared && typeof shared === "object") {
		if (read && read.generation === optimisticProjectRemovalsVersion()) projectReads.set(shared, read);
		else projectReads.delete(shared);
	}
	return shared;
}

export function withProjectReadSharing(share: (previous: unknown, next: unknown) => unknown) {
	return (previous: unknown, next: unknown): unknown => transferProjectRead(next, share(previous, next));
}

export const shareProjectRead = withProjectReadSharing(replaceEqualDeep);

export function cloudProjectReadKeys(projects: readonly { id: string; orgId: string }[]): string[] {
	return projects.map((project) => hiddenProjectKey({ id: project.id, cloudOrgId: project.orgId, kind: CLOUD_PROJECT_KIND }));
}

function currentProjectRead(client: QueryClient, queryKey: readonly unknown[], kind: ProjectRead["kind"], scope?: string, complete = true): ProjectRead | undefined {
	const state = client.getQueryState(queryKey);
	if (state?.status !== "success" || state.fetchStatus !== "idle" || state.isInvalidated || !state.data || typeof state.data !== "object") return undefined;
	const read = projectReads.get(state.data);
	if (!read || read.kind !== kind || read.scope !== scope || read.generation !== optimisticProjectRemovalsVersion() || (complete && !read.complete)) return undefined;
	if (kind === "remote" && (!scope || !connectedHosts().includes(scope) || read.connection !== clientForHost(scope))) return undefined;
	return read;
}

export function useProjectGroupConfirmation(client: QueryClient, scope: CloudReadScope, keys: ProjectGroupQueryKeys): ProjectGroupConfirmation {
	const current = useRef(scope);
	current.current = scope;
	const keySignature = JSON.stringify(keys);
	return useMemo(() => ({
		client,
		local: keys.local,
		cloud: scope.enabled && scope.ready && scope.orgId
			? { orgId: scope.orgId, own: keys.own, shared: keys.shared, org: keys.org, scope: scope.scope, sharedScope: scope.sharedScope, current }
			: undefined,
	}), [client, keySignature, scope.enabled, scope.ready, scope.orgId, scope.scope, scope.sharedScope]);
}

export function remoteProjectGroupConfirmations(hostIds: readonly string[], connected: readonly string[], queryKey: (hostId: string) => readonly unknown[]): RemoteProjectGroupConfirmations {
	return new Map(hostIds.filter((hostId) => connected.includes(hostId)).map((hostId) => [hostId, queryKey(hostId)]));
}

function projectGroupQueryKeys(confirmation: ProjectGroupConfirmation | undefined, remotes: RemoteProjectGroupConfirmations | undefined): readonly (readonly unknown[])[] {
	if (!confirmation) return [];
	const cloud = confirmation.cloud;
	return [confirmation.local, ...(cloud ? [cloud.own, cloud.shared, cloud.org] : []), ...(remotes?.values() ?? [])];
}

export function observeProjectGroupPruning(confirmation: ProjectGroupConfirmation | undefined, remotes: RemoteProjectGroupConfirmations | undefined, prune: (snapshot: ProjectGroupSnapshot) => void): (() => void) | undefined {
	if (!confirmation) return undefined;
	let disposed = false;
	const apply = () => {
		if (!disposed) prune(confirmedProjectGroupSnapshot(confirmation, remotes));
	};
	const keys = new Set(projectGroupQueryKeys(confirmation, remotes).map((key) => JSON.stringify(key)));
	const unsubscribe = confirmation.client.getQueryCache().subscribe((event) => {
		if (event.type === "updated" && event.action.type === "success" && !event.action.manual && keys.has(JSON.stringify(event.query.queryKey))) apply();
	});
	apply();
	return () => { disposed = true; unsubscribe(); };
}

function currentCloudContext(confirmation: ProjectGroupConfirmation, settled = true): NonNullable<ProjectGroupConfirmation["cloud"]> | undefined {
	const cloud = confirmation.cloud;
	const scope = cloud?.current.current;
	const org = cloud ? confirmation.client.getQueryState<{ id: string }>(cloud.org) : undefined;
	return cloud && scope?.enabled && scope.ready && scope.orgId === cloud.orgId && scope.scope === cloud.scope && org?.status === "success" && (!settled || (org.fetchStatus === "idle" && !org.isInvalidated)) && org.data?.id === cloud.orgId ? cloud : undefined;
}

export function ordinaryCloudProjectReadKeys(projects: readonly { id: string; orgId: string; standaloneAgent?: boolean; privateOrchestrator?: boolean }[]): string[] {
	const protectedKeys = new Set(cloudProjectReadKeys(projects.filter((project) => project.standaloneAgent || project.privateOrchestrator)));
	return cloudProjectReadKeys(projects).filter((key) => !protectedKeys.has(key));
}

export function rememberCloudWorkspaceOrigins(workspaces: readonly WorkspaceSummary[] | undefined, confirmation: ProjectGroupConfirmation): void {
	const cloud = currentCloudContext(confirmation, false);
	const own = cloud && currentProjectRead(confirmation.client, cloud.own, "cloud", cloud.scope);
	const shared = cloud && currentProjectRead(confirmation.client, cloud.shared, "shared", cloud.sharedScope);
	for (const workspace of workspaces ?? []) {
		if (workspace.kind !== CLOUD_PROJECT_KIND) continue;
		const key = hiddenProjectKey(workspace);
		const evidence = cloudWorkspaceOrigins.get(workspace);
		if (workspace.shared || workspace.standaloneAgent || (own?.ids.includes(key) && !own.ordinaryIds?.includes(key)) || shared?.ids.includes(key) || (evidence && (evidence.origin.proof === "conflict" || evidence.origin.key !== key || (cloud && evidence.origin.context !== cloud.scope)))) {
			if (evidence) evidence.origin.proof = "conflict";
			cloudWorkspaceOrigins.set(workspace, null);
		} else if (cloud && evidence !== null) {
			const origin: CloudOrderOrigin = !evidence || (evidence.origin.proof === "unknown" && own?.ordinaryIds?.includes(key))
				? { key, context: cloud.scope, proof: own?.ordinaryIds?.includes(key) ? "pending" : "unknown" }
				: evidence.origin;
			if (own?.ordinaryIds?.includes(key) && shared) origin.proof = "owned";
			cloudWorkspaceOrigins.set(workspace, { confirmation, origin });
		}
	}
}

export function cloudWorkspaceOrderOrigin(workspace: WorkspaceSummary | undefined): CloudOrderOrigin | null | undefined {
	if (!workspace) return undefined;
	if (workspace.kind !== CLOUD_PROJECT_KIND) return null;
	if (workspace.shared || workspace.standaloneAgent) return null;
	const evidence = cloudWorkspaceOrigins.get(workspace);
	if (!evidence) return evidence;
	let { origin } = evidence;
	if (evidence.confirmation.cloud?.current.current.scope !== origin.context) origin.proof = "conflict";
	if (origin.proof === "conflict") return null;
	const cloud = currentCloudContext(evidence.confirmation, false);
	const own = cloud && currentProjectRead(evidence.confirmation.client, cloud.own, "cloud", cloud.scope);
	const shared = cloud && currentProjectRead(evidence.confirmation.client, cloud.shared, "shared", cloud.sharedScope);
	if ((own?.ids.includes(origin.key) && !own.ordinaryIds?.includes(origin.key)) || shared?.ids.includes(origin.key)) {
		origin.proof = "conflict";
		return null;
	}
	if (own?.ordinaryIds?.includes(origin.key)) {
		if (origin.proof === "unknown") {
			origin = { key: origin.key, context: origin.context, proof: "pending" };
			cloudWorkspaceOrigins.set(workspace, { confirmation: evidence.confirmation, origin });
		}
		if (shared) origin.proof = "owned";
	}
	return cloud ? origin : undefined;
}

export function confirmedProjectGroupSnapshot(confirmation: ProjectGroupConfirmation, remotes: RemoteProjectGroupConfirmations = new Map()): ProjectGroupSnapshot {
	const remote = new Map([...remotes].flatMap(([hostId, queryKey]) => {
		const read = currentProjectRead(confirmation.client, queryKey, "remote", hostId);
		return read ? [[hostId, read.ids] as const] : [];
	}));
	const cloud = currentCloudContext(confirmation);
	const own = cloud && currentProjectRead(confirmation.client, cloud.own, "cloud", cloud.scope, false);
	const shared = cloud && currentProjectRead(confirmation.client, cloud.shared, "shared", cloud.sharedScope, false);
	return {
		local: currentProjectRead(confirmation.client, confirmation.local, "local")?.ids,
		remote,
		cloud: cloud && own?.complete && shared?.complete ? { orgId: cloud.orgId, context: cloud.scope, keys: [...own.ids, ...shared.ids], startedAt: Math.min(own.startedAt, shared.startedAt) } : undefined,
		protectedCloudKeys: [...(own?.ids.filter((key) => !own.ordinaryIds?.includes(key)) ?? []), ...(shared?.ids ?? [])],
	};
}
