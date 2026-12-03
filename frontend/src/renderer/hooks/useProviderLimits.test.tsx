import { beforeEach, describe, expect, it, vi } from "vitest";
import { fetchProviderLimits, providerLimitsQueryKeyFor } from "./useProviderLimits";

const { getMock, hostsAsked } = vi.hoisted(() => ({ getMock: vi.fn(), hostsAsked: [] as Array<string | undefined> }));

vi.mock("../lib/host-clients", () => ({
	clientForSessionHost: (hostId?: string) => {
		hostsAsked.push(hostId);
		return { GET: getMock };
	},
}));

describe("fetchProviderLimits", () => {
	beforeEach(() => {
		getMock.mockReset();
		hostsAsked.length = 0;
	});

	it("reads the limits, asking the daemon to read again only on a refresh", async () => {
		getMock.mockResolvedValue({ data: { providers: [{ harness: "agy", state: "ok", windows: [] }] }, response: { status: 200 } });

		await expect(fetchProviderLimits()).resolves.toEqual([{ harness: "agy", state: "ok", windows: [] }]);
		await fetchProviderLimits(true, "host-1");

		expect(getMock.mock.calls.map(([, options]) => options.params.query)).toEqual([{}, { refresh: true }]);
		expect(hostsAsked).toEqual([undefined, "host-1"]);
	});

	it.each([404, 501])("has nothing to show for a daemon that answers %i", async (status) => {
		getMock.mockResolvedValue({ error: { message: "no such route" }, response: { status } });

		await expect(fetchProviderLimits()).resolves.toEqual([]);
	});

	it("fails on any other error", async () => {
		getMock.mockResolvedValue({ error: { message: "boom" }, response: { status: 500 } });

		await expect(fetchProviderLimits()).rejects.toThrow("boom");
	});

	it("keeps each host's limits apart", () => {
		expect(providerLimitsQueryKeyFor()).toEqual(["provider-limits"]);
		expect(providerLimitsQueryKeyFor("host-1")).toEqual(["provider-limits", "host", "host-1"]);
	});
});
