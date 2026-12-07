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

// What the daemon puts in place of a value it hides from another machine.
const HIDDEN = "***";

// Path words that name an MCP endpoint and cannot be a key. Keys come in every length and
// alphabet, so anything else typed into a path is taken to be one.
const PUBLIC_SEGMENTS = new Set(["", "mcp", "sse", "v1", "v2", "api", "http", "stream", HIDDEN]);

/** Whether the text reads as a whole server address. */
export function isServerAddress(address: string): boolean {
	try {
		const parsed = new URL(address.trim());
		return (parsed.protocol === "https:" || parsed.protocol === "http:") && parsed.hostname !== "";
	} catch {
		return false;
	}
}

/**
 * Whether a server address could carry a key, so that it must not be sent over a plain
 * link. Only an address that provably cannot is let through: no user, query or fragment
 * that was typed, and a path of standard endpoint words. Text that does not read as an
 * address could be anything and counts. `shown` is the address the host itself sent for a
 * connector being edited: left as it is, nothing new is typed.
 */
export function addressMayHoldKey(address: string, shown?: string): boolean {
	const typed = address.trim();
	if (shown !== undefined && typed === shown) return false;
	if (!isServerAddress(typed)) return true;
	const parsed = new URL(typed);
	if (parsed.username || parsed.password || parsed.hash) return true;
	if (parsed.search && ![...parsed.searchParams.values()].every((value) => value === HIDDEN)) return true;
	return !parsed.pathname.split("/").every((segment) => PUBLIC_SEGMENTS.has(segment.toLowerCase()));
}
