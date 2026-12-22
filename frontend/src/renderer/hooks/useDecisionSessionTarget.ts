import {
	decisionSessionTarget,
	resolveDecisionMachine,
	type DecisionMachine,
	type DecisionSessionTarget,
	type DecisionWorkspaceSource,
} from "../lib/decision-session-target";
import type { DecisionCall } from "../lib/decision-inbox";
import { useDecisionBoard } from "./useDecisionInbox";
import { useConnectedHosts } from "./useHostConnection";
import { useRemoteHostWorkspacesQuery, useWorkspaceQuery } from "./useWorkspaceQuery";

/** The machine that holds the call's sessions, as its workspaces load. */
export function useDecisionMachine(call: Pick<DecisionCall, "hostId" | "machineLabel">): DecisionMachine {
	const servingHostId = useDecisionBoard().data?.servingHostId;
	const connectedHosts = useConnectedHosts();
	const localQuery = useWorkspaceQuery({ includeCloud: false, enabled: servingHostId !== undefined && call.hostId === servingHostId });
	const local: DecisionWorkspaceSource = {
		status: localQuery.isSuccess ? "ready" : localQuery.isError ? "error" : "loading",
		workspaces: localQuery.data ?? [],
	};
	// A call from a connected machine reads that machine's workspace list, in
	// the same cache its other views use, and starts the read itself: no other
	// view may have loaded it yet. Called every render, whichever machine the
	// call belongs to, so the hook order never changes.
	const remoteHost = servingHostId !== undefined && call.hostId !== servingHostId && connectedHosts.includes(call.hostId);
	const remoteQuery = useRemoteHostWorkspacesQuery(call.hostId, { enabled: remoteHost });
	const remote: DecisionWorkspaceSource = {
		status: remoteQuery.isSuccess ? "ready" : remoteQuery.isError ? "error" : "loading",
		workspaces: remoteQuery.data ?? [],
	};
	return resolveDecisionMachine({ call, servingHostId, connectedHosts, local, remote });
}

/** Resolves the call's owning session on its own machine, as the workspaces load. */
export function useDecisionSessionTarget(call: DecisionCall): DecisionSessionTarget {
	return decisionSessionTarget(useDecisionMachine(call), call.ownerSessionId);
}
