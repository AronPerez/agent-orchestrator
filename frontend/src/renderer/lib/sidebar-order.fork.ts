import { CLOUD_PROJECT_KIND, CLOUD_STANDALONE_WORKSPACE_ID, STANDALONE_WORKSPACE_ID } from "../types/workspace";
import { isLocal, parseRefKey } from "./hosts";
import type { GroupOrder, HiddenProjectsSnapshot } from "./sidebar-order";

export function reconcileProjectGroupOrders(groupOrders: Record<string, GroupOrder>, snapshot: HiddenProjectsSnapshot): Record<string, GroupOrder> {
	const localIds = snapshot.projects && new Set(snapshot.projects.filter((project) => (!project.hostId || isLocal(project.hostId)) && project.kind !== CLOUD_PROJECT_KIND).map((project) => project.id));
	let next = groupOrders;
	for (const key of Object.keys(groupOrders)) {
		if (key.startsWith("cloud:") || key === STANDALONE_WORKSPACE_ID || key === CLOUD_STANDALONE_WORKSPACE_ID || localIds?.has(key)) continue;
		if (key.startsWith("remote:")) {
			try {
				const ref = parseRefKey(key.slice("remote:".length));
				const ids = snapshot.remote.get(ref.host);
				if (!ids || ref.id === STANDALONE_WORKSPACE_ID || ref.id === CLOUD_STANDALONE_WORKSPACE_ID || ids.includes(ref.id)) continue;
			} catch {
				continue;
			}
		} else if (!localIds) {
			continue;
		}
		if (next === groupOrders) next = { ...groupOrders };
		delete next[key];
	}
	return next;
}
