import { useCallback, useEffect, useRef, useState } from "react";
import { isCloudHost } from "./cloud/mapping";
import { forgetClosedParent, readClosedParents, rememberClosedParents } from "./closedParentsStore";
import { hostedRowKey, hostedSessionKey, type HostedSession } from "./hostedRows";

/** The closed parents each paired machine had when it was last reached, for a list opened while it is off. */
export function useClosedParents(hosts: readonly { hostId: string; name: string }[]) {
	const [saved, setSaved] = useState<ReadonlyMap<string, HostedSession>>(() => new Map());
	const readHosts = useRef(new Set<string>());
	const remembered = useRef(new Map<string, HostedSession>());
	const dropped = useRef(new Set<string>());

	useEffect(() => {
		for (const { hostId, name } of hosts) {
			if (isCloudHost(hostId) || readHosts.current.has(hostId)) continue;
			readHosts.current.add(hostId);
			void readClosedParents(hostId).then((rows) => {
				const read = rows.map((row) => [hostedRowKey(hostId, row.id), { ...row, hostId, hostName: name }] as const)
					// The machine's answer can come before what is stored is read.
					.filter(([key]) => !dropped.current.has(key));
				if (read.length) setSaved((current) => new Map([...current, ...read]));
			});
		}
	}, [hosts]);

	const remember = useCallback((parents: readonly HostedSession[]) => {
		for (const { hostId } of hosts) {
			if (isCloudHost(hostId)) continue;
			const changed = parents.filter((session) =>
				session.hostId === hostId && remembered.current.get(hostedSessionKey(session)) !== session);
			if (!changed.length) continue;
			for (const session of changed) {
				remembered.current.set(hostedSessionKey(session), session);
				dropped.current.delete(hostedSessionKey(session));
			}
			void rememberClosedParents(hostId, changed);
		}
	}, [hosts]);

	/** Lets those seen since the app opened stand in too, once the list lets go of what it looked up. */
	const recall = useCallback(() => {
		const known = [...remembered.current].filter(([key]) => !dropped.current.has(key));
		if (known.length) setSaved((current) => new Map([...current, ...known]));
	}, []);

	/** For a session that is gone, or open again. */
	const drop = useCallback((hostId: string, sessionId: string) => {
		const key = hostedRowKey(hostId, sessionId);
		dropped.current.add(key);
		setSaved((current) => current.has(key) ? new Map([...current].filter(([other]) => other !== key)) : current);
		void forgetClosedParent(hostId, sessionId);
	}, []);

	return { saved, remember, recall, drop };
}
