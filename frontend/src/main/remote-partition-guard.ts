import { isIP } from "node:net";
import { networkInterfaces } from "node:os";
import ipaddr from "ipaddr.js";
import type { RoutedSession } from "./loopback-tunnel";

// In a remote machine's browser partition, loopback goes through that
// machine's tunnel (loopback-tunnel.ts) and other hosts are browsed from this
// computer. This guard cancels requests that would reach this computer itself.

export type GuardedSession = RoutedSession & {
	resolveHost(host: string): Promise<{ endpoints: Array<{ address: string }> }>;
};

type Address = ipaddr.IPv4 | ipaddr.IPv6;

const GUARDED_URLS = ["*://*/*", "ws://*/*", "wss://*/*"];
const wrappers = new WeakMap<GuardedSession, RoutedSession>();

function interfaceAddresses(): string[] {
	return Object.values(networkInterfaces()).flatMap((rows) => (rows ?? []).map((row) => row.address));
}

function parseAddress(address: string): Address | undefined {
	const bare = address.split("%", 1)[0]!;
	return ipaddr.isValid(bare) ? ipaddr.process(bare) : undefined;
}

// The one check for "this computer". Other machines' private addresses are
// not included; a range for them would be added here.
function isThisComputer(address: Address, ownAddresses: () => Iterable<string>): boolean {
	const range = address.range();
	if (range === "loopback" || range === "unspecified") return true;
	const normalized = address.toNormalizedString();
	for (const own of ownAddresses()) {
		if (parseAddress(own)?.toNormalizedString() === normalized) return true;
	}
	return false;
}

async function reachesThisComputer(url: string, session: GuardedSession, ownAddresses: () => Iterable<string>): Promise<boolean> {
	let host = new URL(url).hostname;
	if (host.endsWith(".")) host = host.slice(0, -1);
	if (host.startsWith("[") && host.endsWith("]")) host = host.slice(1, -1);
	// Chromium sends these through the tunnel to the remote machine.
	if (host === "localhost" || host.endsWith(".localhost")) return false;
	if (isIP(host)) {
		const address = ipaddr.process(host);
		return address.range() !== "loopback" && isThisComputer(address, ownAddresses);
	}
	// Other names connect directly with this same resolver, so a name it cannot
	// resolve fails to load anyway; Chromium then shows its own error.
	const endpoints = await session.resolveHost(host).then(({ endpoints }) => endpoints, () => []);
	return endpoints.some(({ address }) => {
		const parsed = parseAddress(address);
		return !parsed || isThisComputer(parsed, ownAddresses);
	});
}

/**
 * Wrap a remote machine's browser partition before it is routed. The wrapper
 * installs one request listener on the real session: the tunnel's own listener
 * answers first, then requests that would reach this computer are cancelled.
 */
export function guardRemotePartition(session: GuardedSession, ownAddresses: () => Iterable<string> = interfaceAddresses): RoutedSession {
	const existing = wrappers.get(session);
	if (existing) return existing;
	const wrapper: RoutedSession = {
		setProxy: (config) => session.setProxy(config),
		webRequest: {
			onBeforeRequest: (_filter, tunnelListener) => {
				session.webRequest.onBeforeRequest({ urls: GUARDED_URLS }, (details, callback) => {
					tunnelListener(details, (response) => {
						if (response.cancel || response.redirectURL) {
							callback(response);
							return;
						}
						reachesThisComputer(details.url, session, ownAddresses).then(
							(cancel) => callback(cancel ? { cancel: true } : {}),
							() => callback({ cancel: true }),
						);
					});
				});
			},
		},
	};
	wrappers.set(session, wrapper);
	return wrapper;
}
