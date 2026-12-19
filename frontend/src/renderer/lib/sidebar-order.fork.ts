import { isOptimisticallyRemovedProject } from "../hooks/optimistic-project-removals";
import { CLOUD_STANDALONE_WORKSPACE_ID, STANDALONE_WORKSPACE_ID } from "../types/workspace";
import { parseRefKey } from "./hosts";
import { EMPTY_GROUP_ORDER, type GroupOrder } from "./sidebar-order";

export type CloudOrderOrigin = { key: string; context: string; proof: "unknown" | "pending" | "owned" | "conflict" };

export type ProjectGroupSnapshot = {
	local?: readonly string[];
	remote: ReadonlyMap<string, readonly string[]>;
	cloud?: { orgId: string; context: string; keys: readonly string[]; startedAt: number };
	protectedCloudKeys?: readonly string[];
};

const cloudOrderOrigins = new WeakMap<GroupOrder, CloudOrderOrigin | null>();
const successfulCloudRemovals = new WeakMap<GroupOrder, { origin: CloudOrderOrigin; afterRead: number }>();

export function rememberGroupOrderOrigin(key: string, current: GroupOrder | undefined, next: GroupOrder, candidate: CloudOrderOrigin | null | undefined): void {
	if (next === EMPTY_GROUP_ORDER || !key.startsWith("cloud:")) return;
	const previous = current ? cloudOrderOrigins.get(current) ?? null : null;
	if (previous?.proof === "pending" && candidate?.proof === "owned" && previous.key === key && candidate.key === key && previous.context === candidate.context) previous.proof = "owned";
	const origin = candidate?.key === key
		? current ? previous?.key === key && previous.context === candidate.context ? previous : null : candidate
		: candidate === undefined && current === next ? previous : null;
	const saved = cloudOrderOrigins.get(next);
	if (cloudOrderOrigins.has(next) && (!saved || !origin || saved.key !== key || saved.context !== origin.context)) cloudOrderOrigins.set(next, null);
	else cloudOrderOrigins.set(next, origin);
}

export function captureCloudOrderRemoval(key: string, order: GroupOrder | undefined, candidate: CloudOrderOrigin | null | undefined, orgId: string | undefined): { order: WeakRef<GroupOrder>; origin: CloudOrderOrigin } | undefined {
	const origin = order && cloudOrderOrigins.get(order);
	if (!order || order === EMPTY_GROUP_ORDER || !origin || !candidate || candidate.proof === "conflict" || origin.key !== key || candidate.key !== key || origin.context !== candidate.context) return undefined;
	try {
		if (!key.startsWith("cloud:") || parseRefKey(key.slice("cloud:".length)).host !== orgId) return undefined;
	} catch {
		return undefined;
	}
	if (origin.proof === "pending" && candidate.proof === "owned") origin.proof = "owned";
	if (origin.proof !== "owned") return undefined;
	return { order: new WeakRef(order), origin };
}

export function confirmCloudOrderRemoval(removal: ReturnType<typeof captureCloudOrderRemoval>, afterRead: number): void {
	if (!removal) return;
	const order = removal.order.deref();
	if (order && cloudOrderOrigins.get(order) === removal.origin) successfulCloudRemovals.set(order, { origin: removal.origin, afterRead });
}

export function reconcileProjectGroupOrders(groupOrders: Record<string, GroupOrder>, snapshot: ProjectGroupSnapshot): Record<string, GroupOrder> {
	const localIds = snapshot.local && new Set(snapshot.local);
	let next = groupOrders;
	for (const key of Object.keys(groupOrders)) {
		if (key === STANDALONE_WORKSPACE_ID || key === CLOUD_STANDALONE_WORKSPACE_ID || localIds?.has(key)) continue;
		if (key.startsWith("cloud:")) {
			if (groupOrders[key] !== EMPTY_GROUP_ORDER && snapshot.protectedCloudKeys?.includes(key)) cloudOrderOrigins.set(groupOrders[key]!, null);
			const origin = cloudOrderOrigins.get(groupOrders[key]!);
			const cloud = snapshot.cloud;
			if (!cloud || !origin || origin.proof !== "owned" || origin.key !== key || origin.context !== cloud.context || cloud.keys.includes(key)) continue;
			try {
				const ref = parseRefKey(key.slice("cloud:".length));
				if (ref.host !== cloud.orgId) continue;
				const removal = successfulCloudRemovals.get(groupOrders[key]!);
				if (removal?.origin !== origin || cloud.startedAt <= removal.afterRead) continue;
			} catch {
				continue;
			}
		} else if (key.startsWith("remote:")) {
			try {
				const ref = parseRefKey(key.slice("remote:".length));
				const ids = snapshot.remote.get(ref.host);
				if (!ids || ref.id === STANDALONE_WORKSPACE_ID || ref.id === CLOUD_STANDALONE_WORKSPACE_ID || ids.includes(ref.id) || isOptimisticallyRemovedProject(ref.id, ref.host)) continue;
			} catch {
				continue;
			}
		} else if (!localIds || isOptimisticallyRemovedProject(key)) {
			continue;
		}
		if (next === groupOrders) next = { ...groupOrders };
		delete next[key];
	}
	return next;
}
