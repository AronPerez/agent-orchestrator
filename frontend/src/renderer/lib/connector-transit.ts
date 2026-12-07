import { connectedHost } from "./host-clients";
import type { HostId } from "./hosts";

const LOOPBACK_NAMES = new Set(["localhost", "::1", "[::1]"]);

function isLoopbackName(hostname: string): boolean {
	return LOOPBACK_NAMES.has(hostname) || hostname.endsWith(".localhost") || /^127\.\d+\.\d+\.\d+$/.test(hostname);
}

/**
 * Whether what this computer sends to a connected host travels without encryption:
 * plain `http://` to anything but this computer. An `https://` address (a fixed
 * account address, a tunnel) is not plain, whatever stands behind it. A host whose
 * address is not known counts as plain, so nothing typed is sent to it by mistake.
 *
 * This protects the person typing, not the host: the daemon cannot tell a tunnelled
 * request from a plain one.
 */
export function hostLinkIsPlain(hostId: HostId): boolean {
	const url = connectedHost(hostId)?.url;
	if (!url) return true;
	try {
		const address = new URL(url.includes("://") ? url : `http://${url}`);
		return address.protocol !== "https:" && !isLoopbackName(address.hostname);
	} catch {
		return true;
	}
}

// The daemon hides a path segment that looks like a key (20 or more printable characters,
// no space, with a digit or both letter cases). The same rule here tells a key being typed
// in an address from one the host hid and sent back.
const HIDDEN = "***";

function keyLike(escapedSegment: string): boolean {
	let segment = escapedSegment;
	try {
		segment = decodeURIComponent(escapedSegment);
	} catch {
		return escapedSegment.length >= 20;
	}
	if (segment.length < 20 || segment === HIDDEN) return false;
	let digit = false;
	let upper = false;
	let lower = false;
	for (const char of segment) {
		if (char <= " " || char > "~") return false;
		if (char >= "0" && char <= "9") digit = true;
		else if (char >= "A" && char <= "Z") upper = true;
		else if (char >= "a" && char <= "z") lower = true;
	}
	return digit || (upper && lower);
}

/**
 * Whether a server address holds a key someone typed: a query value, or a path segment
 * that reads as a key. A value the host hid and sent back (`***`) is not typed.
 */
export function addressHoldsTypedKey(address: string): boolean {
	let parsed: URL;
	try {
		parsed = new URL(address.trim());
	} catch {
		return false;
	}
	for (const [, value] of parsed.searchParams) {
		if (value !== "" && value !== HIDDEN) return true;
	}
	return parsed.pathname.split("/").some(keyLike);
}
