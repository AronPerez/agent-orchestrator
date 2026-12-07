import { afterEach, describe, expect, it, vi } from "vitest";

const { hosts } = vi.hoisted(() => ({ hosts: new Map<string, { url: string }>() }));
vi.mock("./host-clients", () => ({ connectedHost: (hostId: string) => hosts.get(hostId) }));

import { connectorPresets } from "../components/settings/connectorCatalog";
import { addressMayHoldKey, hostLinkIsPlain } from "./connector-transit";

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

describe("addressMayHoldKey", () => {
	it.each([
		// Standard endpoints, which cannot be keys.
		["https://mcp.linear.app/mcp", false],
		["https://mcp.atlassian.com/v1/mcp", false],
		["https://mcp.vercel.com", false],
		["https://mcp.example.com/MCP/sse/", false],
		// What the host itself hid and sent back.
		["https://actions.example.com/mcp/***/sse?api_key=***", false],
		// Keys of any length and alphabet, in the path, the query, the user or the fragment.
		["https://example.com/mcp/AbCdEfGhIjKlMnOp", true],
		["https://example.com/mcp/abcdefghijklmnopqrstuvwxyz", true],
		["https://example.com/k9", true],
		["https://actions.example.com/mcp/X%6b3pQ9aLmN2vB7cD4eF8gH1j/sse", true],
		["https://mcp.example.com/mcp?api_key=s3cret", true],
		["https://mcp.example.com/mcp?s3cret", true],
		["https://user:pass@mcp.example.com/mcp", true],
		["https://mcp.example.com/mcp#s3cret", true],
		// A slug that is probably not a key still could be one.
		["https://mcp.example.com/team/mcp", true],
		// Text that does not read as an address could be anything.
		["mcp.example.com/mcp?api_key=secret", true],
		["localhost:3000/mcp", true],
		["not an address", true],
	])("%s may hold a key: %s", (address, may) => {
		expect(addressMayHoldKey(address)).toBe(may);
	});

	it("lets every server of the catalog through, so a preset can be added over any link", () => {
		for (const preset of connectorPresets) expect(addressMayHoldKey(preset.url), preset.url).toBe(false);
	});

	it("takes an address left as the host showed it to hold nothing new", () => {
		const shown = "https://mcp.example.com/team-workspace/mcp?team=***";
		expect(addressMayHoldKey(shown, shown)).toBe(false);
		expect(addressMayHoldKey(`${shown}&k=s3cret`, shown)).toBe(true);
	});
});
