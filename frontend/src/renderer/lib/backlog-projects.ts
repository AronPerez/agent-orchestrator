import { CLOUD_PROJECT_KIND, isScratchpadWorkspace, type WorkspaceSummary } from "../types/workspace";

/** A project with a queue: on a machine's own daemon, not Cloud, scratch or shared. */
export function canQueue(workspace: WorkspaceSummary | undefined): workspace is WorkspaceSummary {
	return Boolean(workspace) && workspace!.kind !== CLOUD_PROJECT_KIND && workspace!.kind !== "scratch" && !isScratchpadWorkspace(workspace) && !workspace!.shared;
}
