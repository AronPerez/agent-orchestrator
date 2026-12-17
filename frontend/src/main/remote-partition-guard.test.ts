// @vitest-environment node
import { describe, expect, it } from "vitest";
import { createLoopbackTunnels, type RoutedSession } from "./loopback-tunnel";
import { guardRemotePartition, type GuardedSession } from "./remote-partition-guard";

type Listener = Parameters<RoutedSession["webRequest"]["onBeforeRequest"]>[1];

const OWN_ADDRESSES = ["127.0.0.1", "::1", "fe80::1%lo0", "192.168.1.10", "fe80::4c1:9b80:1013:6aaa%en0", "2001:db8::10"];

const DNS: Record<string, string[]> = {
	"loopback-v4.test": ["127.0.0.1"],
	"loopback-v6.test": ["::1"],
	"own-lan.test": ["93.184.216.34", "192.168.1.10"],
	"mixed-loopback.test": ["93.184.216.34", "127.0.0.1"],
	"unparseable.test": ["not-an-address"],
	"public.test": ["93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"],
	"empty.test": [],
};

const route = createLoopbackTunnels(async () => {
	throw new Error("no tunnel in unit tests");
});

async function guardedPartition() {
	const state: { listeners: number; urls?: string[]; listener?: Listener; resolved: string[] } = { listeners: 0, resolved: [] };
	const session: GuardedSession = {
		setProxy: async () => undefined,
		resolveHost: async (host) => {
			state.resolved.push(host);
			const addresses = DNS[host];
			if (!addresses) throw new Error("net::ERR_NAME_NOT_RESOLVED");
			return { endpoints: addresses.map((address) => ({ address })) };
		},
		webRequest: {
			onBeforeRequest: (filter, listener) => {
				state.listeners++;
				state.urls = filter.urls;
				state.listener = listener;
			},
		},
	};
	const wrapper = guardRemotePartition(session, () => OWN_ADDRESSES);
	await route(wrapper, "host-a");
	const request = (url: string) => new Promise<Electron.CallbackResponse>((resolve) => state.listener!({ url }, resolve));
	return { session, wrapper, state, request };
}

describe("remote machine browser partition guard", () => {
	it.each([
		["a name that resolves to 127.0.0.1", "http://loopback-v4.test:3000/"],
		["a name that resolves to ::1", "https://loopback-v6.test/"],
		["a name that resolves to this computer's LAN address", "http://own-lan.test:8080/x"],
		["a name with a public and a loopback address", "http://mixed-loopback.test/"],
		["a name with an address that cannot be parsed", "http://unparseable.test/"],
		["a WebSocket to a name that resolves to loopback", "ws://loopback-v4.test:3000/socket"],
		["this computer's LAN IPv4", "http://192.168.1.10:3000/"],
		["this computer's IPv6", "http://[2001:db8::10]:3000/"],
		["this computer's LAN IPv4 in ::ffff: form", "http://[::ffff:192.168.1.10]:3000/"],
		["this computer's IPv4 with a trailing dot", "http://192.168.1.10.:3000/"],
	])("cancels %s", async (_name, url) => {
		const { request } = await guardedPartition();
		expect(await request(url)).toEqual({ cancel: true });
	});

	it.each([
		"http://localhost:5173/",
		"http://sub.localhost:5173/",
		"http://localhost.:5173/",
		"https://ao-preview-0123456789abcdef0123456789abcdef.localhost:4443/app/",
		"http://127.0.0.1:5173/",
		"http://127.0.0.2:5173/",
		"http://[::1]:5173/",
		"http://[::ffff:127.0.0.1]:5173/",
		"ws://localhost:5173/socket",
		"http://192.168.1.20:8080/",
		"https://93.184.216.34/",
	])("passes %s without resolving it", async (url) => {
		const { request, state } = await guardedPartition();
		expect(await request(url)).toEqual({});
		expect(state.resolved).toEqual([]);
	});

	it("passes a name that resolves to another machine", async () => {
		const { request, state } = await guardedPartition();
		expect(await request("https://public.test/page")).toEqual({});
		expect(await request("wss://public.test./socket")).toEqual({});
		expect(state.resolved).toEqual(["public.test", "public.test"]);
	});

	it.each([
		["a name that does not resolve", "missing.test"],
		["a name with no addresses", "empty.test"],
	])("passes %s, so Chromium shows its own error", async (_name, host) => {
		const { request, state } = await guardedPartition();
		expect(await request(`http://${host}/`)).toEqual({});
		expect(state.resolved).toEqual([host]);
	});

	it("cancels the unspecified address in ::ffff: form, which the tunnel does not redirect", async () => {
		const { request, state } = await guardedPartition();
		expect(await request("http://[::ffff:0:0]:3000/")).toEqual({ cancel: true });
		expect(await request("ws://[::ffff:0.0.0.0]:3000/socket")).toEqual({ cancel: true });
		expect(state.resolved).toEqual([]);
	});

	it("keeps the tunnel's own redirect of unspecified addresses", async () => {
		const { request, state } = await guardedPartition();
		expect(await request("http://0.0.0.0:3000/app")).toEqual({ redirectURL: "http://localhost:3000/app" });
		expect(await request("http://[::]:3000/app")).toEqual({ redirectURL: "http://localhost:3000/app" });
		expect(await request("http://0:3000/app")).toEqual({ redirectURL: "http://localhost:3000/app" });
		expect(await request("ws://0.0.0.0:3000/socket")).toEqual({ cancel: true });
		expect(state.resolved).toEqual([]);
	});

	it("registers one listener for http, https, ws and wss when routed twice", async () => {
		const { session, wrapper, state } = await guardedPartition();
		expect(guardRemotePartition(session, () => OWN_ADDRESSES)).toBe(wrapper);
		await route(guardRemotePartition(session, () => OWN_ADDRESSES), "host-a");
		expect(state.listeners).toBe(1);
		expect(state.urls).toEqual(["*://*/*", "ws://*/*", "wss://*/*"]);
	});
});
