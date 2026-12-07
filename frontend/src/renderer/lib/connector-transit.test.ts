import { afterEach, describe, expect, it, vi } from "vitest";

const { hosts } = vi.hoisted(() => ({ hosts: new Map<string, { url: string }>() }));
vi.mock("./host-clients", () => ({ connectedHost: (hostId: string) => hosts.get(hostId) }));

import { addressHoldsTypedKey, hostLinkIsPlain } from "./connector-transit";

afterEach(() => hosts.clear());

describe("hostLinkIsPlain", () => {
	it.each([
		["http://192.168.1.20:3011", true],
		["http://m4-mini.local:3011", true],
		["http://100.101.102.103:3011", true],
		["m4-mini:3011", true],
		["https://h-abc123.useao.dev", false],
		["https://box.example.com:8443", false],
		["http://127.0.0.1:3011", false],
		["http://localhost:3011", false],
		["http://[::1]:3011", false],
	])("%s is plain: %s", (url, plain) => {
		hosts.set("box", { url });
		expect(hostLinkIsPlain("box")).toBe(plain);
	});

	it("treats a host it does not know as plain", () => {
		expect(hostLinkIsPlain("gone")).toBe(true);
	});
});

describe("addressHoldsTypedKey", () => {
	it.each([
		["https://mcp.linear.app/mcp", false],
		["https://mcp.example.com/team-workspace-integration/mcp", false],
		["https://mcp.example.com/mcp?api_key=s3cret", true],
		["https://mcp.example.com/mcp?team=7", true],
		["https://mcp.example.com/mcp?api_key=***", false],
		["https://actions.example.com/mcp/Xk3pQ9aLmN2vB7cD4eF8gH1j/sse", true],
		["https://actions.example.com/mcp/X%6b3pQ9aLmN2vB7cD4eF8gH1j/sse", true],
		["https://actions.example.com/mcp/***/sse?api_key=***", false],
		["not an address", false],
	])("%s holds a typed key: %s", (address, holds) => {
		expect(addressHoldsTypedKey(address)).toBe(holds);
	});
});
