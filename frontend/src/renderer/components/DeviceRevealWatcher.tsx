import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { deviceRevealStep, type DeviceBaseline } from "../lib/device-reveal";
import { deviceSupportQueryKey, sessionDeviceQueryKey, useSessionDevice } from "./DevicePanel";

/**
 * Opens the Device tab when an agent's `ao device open` gives the session a
 * device while it is on screen, as `ao preview` reveals Browser; entering a
 * session that already holds one does not. A component of its own so the lease
 * poll re-renders this, not the whole session view.
 */
export function DeviceRevealWatcher({
	enabled,
	onGone,
	onReveal,
	sessionId,
	terminated,
	uiSessionId,
}: {
	enabled: boolean;
	/** The session holds no device, or has ended; called again on later answers. */
	onGone: () => void;
	onReveal: () => void;
	sessionId: string;
	terminated: boolean;
	uiSessionId: string;
}) {
	const queryClient = useQueryClient();
	const lease = useSessionDevice(sessionId, enabled && !terminated);
	const key = lease.data ? `${lease.data.device.id}:${lease.data.openedAt}` : "";
	const baselineRef = useRef<DeviceBaseline | null>(null);
	const answers = queryClient.getQueryState(sessionDeviceQueryKey(sessionId))?.dataUpdateCount ?? 0;
	// The lease answer already cached when this session was entered: it is from
	// an earlier visit, not what the session holds now.
	const enteredRef = useRef({ sessionId: "", cachedAnswers: 0 });
	// Entering a session starts over: the baseline kept from another session,
	// or from an earlier visit here, would make a lease opened while away read
	// as news when this session's (possibly stale) answer arrives.
	if (enteredRef.current.sessionId !== uiSessionId) {
		enteredRef.current = { sessionId: uiSessionId, cachedAnswers: answers };
		baselineRef.current = null;
	}
	const onRevealRef = useRef(onReveal);
	onRevealRef.current = onReveal;
	const onGoneRef = useRef(onGone);
	onGoneRef.current = onGone;
	const pending = lease.isPending;
	// A failed support check reads as no device, but the session may still hold one.
	const supportUnknown = queryClient.getQueryState(deviceSupportQueryKey)?.status === "error";
	// Read so each poll's end re-renders this, even one answering as before in
	// the same millisecond, which a changed answer count alone would not.
	const fetching = lease.isFetching;
	useEffect(() => {
		if (!enabled || pending) return;
		const step = deviceRevealStep(baselineRef.current, { sessionId: uiSessionId, key, answers, cachedAnswers: enteredRef.current.cachedAnswers });
		baselineRef.current = step.baseline;
		if (step.reveal && !terminated) onRevealRef.current();
		if (terminated || (step.baseline?.key === "" && !supportUnknown)) onGoneRef.current();
	}, [answers, enabled, fetching, key, pending, supportUnknown, terminated, uiSessionId]);
	return null;
}
