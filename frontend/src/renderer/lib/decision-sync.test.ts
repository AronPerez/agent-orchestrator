import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { components } from "../../api/schema";
import {
	endSwitchLink,
	footerParts,
	linkNoticeKey,
	linksToAnnounce,
	originFreshness,
	peerAddress,
	readShownLinks,
	rememberShownLinks,
	startSwitchLink,
	type DecisionSyncStatus,
} from "./decision-sync";

const now = new Date("2026-11-19T12:00:00Z");
const ago = (ms: number) => new Date(now.getTime() - ms).toISOString();

function status(peers: Partial<DecisionSyncStatus["peers"][number]>[] = [], origins: DecisionSyncStatus["origins"] = []): DecisionSyncStatus {
	return {
		hostId: "h_me", machineLabel: "laptop", conflicts: [], origins,
		peers: peers.map((p) => ({ hostId: "h_x", label: "x", direction: "outbound", inSync: false, clockAheadMs: 0, state: "linked_behind", ...p })),
	};
}

describe("footerParts", () => {
	it("says this computer only when nothing is linked", () => {
		expect(footerParts(status(), now)).toEqual([{ kind: "local-only" }]);
	});

	it("lists fresh peers together and names stale ones", () => {
		const parts = footerParts(status([
			{ hostId: "h_a", label: "mac-mini", state: "linked_in_sync", inSync: true, lastSuccessAt: ago(30_000) },
			{ hostId: "h_b", label: "vm-2", state: "linked_in_sync", inSync: true, lastSuccessAt: ago(3 * 3_600_000) },
			{ hostId: "h_c", label: "desk", state: "inbound", lastSuccessAt: ago(60_000) },
		]), now);
		expect(parts).toEqual([
			{ kind: "in-sync", machines: ["mac-mini", "desk"] },
			{ kind: "behind", machine: "vm-2", lastSuccessAt: ago(3 * 3_600_000) },
		]);
	});

	it("puts problems first, each naming the machine", () => {
		const parts = footerParts(status([
			{ hostId: "h_a", label: "mac-mini", state: "linked_in_sync", lastSuccessAt: ago(1_000) },
			{ hostId: "h_b", label: "vm-2", state: "revoked" },
			{ hostId: "h_c", label: "old", state: "incompatible" },
			{ hostId: "h_d", label: "away", state: "unreachable", lastSuccessAt: ago(7_200_000) },
			{ hostId: "h_e", label: "copy", state: "identity_conflict" },
			{ hostId: "h_f", label: "fast", state: "linked_in_sync", clockAheadMs: 420_000, lastSuccessAt: ago(1_000) },
		]), now);
		expect(parts.map((p) => p.kind === "problem" ? `${p.reason}:${p.machine}` : p.kind)).toEqual([
			"revoked:vm-2", "incompatible:old", "unreachable:away", "identity_conflict:copy", "clock_ahead:fast", "in-sync",
		]);
	});
});

describe("originFreshness", () => {
	const s = status([{ hostId: "h_a", label: "mini (desk)" }], [
		{ hostId: "h_a", machineLabel: "mac-mini", lastHeardAt: ago(60_000) },
		{ hostId: "h_far", machineLabel: "vm-2", lastHeardAt: ago(2 * 60_000 + 1) },
	]);

	it("is fresh within two minutes and prefers the person's name for a peer", () => {
		expect(originFreshness("h_a", s, now)).toEqual({ machine: "mini (desk)", lastHeardAt: ago(60_000), stale: false });
	});

	it("is stale past two minutes, or never heard", () => {
		expect(originFreshness("h_far", s, now).stale).toBe(true);
		expect(originFreshness("h_unknown", s, now)).toEqual({ machine: "h_unknown", lastHeardAt: undefined, stale: true });
		expect(originFreshness("h_a", undefined, now).stale).toBe(true);
	});
});

type DecisionPeer = components["schemas"]["DecisionPeer"];

const SHOWN_LINKS = "ao.decisionSync.shownLinks.v1";
const link = (peer: Partial<DecisionPeer> = {}): DecisionPeer => ({
	hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443", direction: "outbound",
	state: "linked_in_sync", inSync: true, clockAheadMs: 0, linkedAt: "2026-12-14T15:41:00Z", ...peer,
});
const studio = link();
const buildBox = link({ hostId: "h_build", label: "Build Box", url: "http://192.0.2.4:3011", unencrypted: true });
const laptop = link({ hostId: "h_laptop", label: "Test Laptop", url: undefined, direction: "inbound", state: "inbound" });

describe("decision link notices", () => {
	beforeEach(() => window.localStorage.clear());
	afterEach(() => vi.restoreAllMocks());

	it("tells links apart by direction, machine, address and link time", () => {
		expect(linkNoticeKey(link())).toBe(linkNoticeKey(studio));
		expect(linkNoticeKey(link({ url: "https://studio-2.example:8443" }))).not.toBe(linkNoticeKey(studio));
		expect(linkNoticeKey(link({ linkedAt: "2026-12-15T09:00:00Z" }))).not.toBe(linkNoticeKey(studio));
		expect(linkNoticeKey(link({ direction: "inbound", url: undefined }))).not.toBe(linkNoticeKey(link({ url: undefined })));
		expect(linkNoticeKey(link({ hostId: "h_other" }))).not.toBe(linkNoticeKey(studio));
	});

	it("shows an address as scheme, host and port only", () => {
		expect(peerAddress("https://studio.example:8443/a/b")).toBe("https://studio.example:8443");
		expect(peerAddress("http://ops:secret-pw@198.51.100.7:3011/x?token=abc#frag")).toBe("http://198.51.100.7:3011");
		expect(peerAddress("http://build.example")).toBe("http://build.example");
		expect(peerAddress("not an address")).toBe("");
		expect(peerAddress("")).toBe("");
		expect(peerAddress(undefined)).toBe("");
	});

	it("announces every link when the shown list is missing, unreadable or the wrong shape", () => {
		const peers = [studio, buildBox, laptop];
		expect(linksToAnnounce(peers)).toEqual(peers);
		for (const stored of ["{", "null", JSON.stringify({ keys: [linkNoticeKey(studio)] }), JSON.stringify([linkNoticeKey(studio), 7]), JSON.stringify(linkNoticeKey(studio))]) {
			window.localStorage.setItem(SHOWN_LINKS, stored);
			expect(readShownLinks().size, stored).toBe(0);
			expect(linksToAnnounce(peers), stored).toEqual(peers);
		}
	});

	it("announces only links not shown before", () => {
		rememberShownLinks([studio, laptop], [studio, laptop]);
		expect(JSON.parse(window.localStorage.getItem(SHOWN_LINKS) ?? "[]")).toEqual([linkNoticeKey(studio), linkNoticeKey(laptop)]);
		expect(linksToAnnounce([studio, buildBox, laptop])).toEqual([buildBox]);
		expect(linksToAnnounce([link({ linkedAt: "2026-12-16T08:00:00Z" })])).toHaveLength(1);
	});

	it("never throws when storage refuses to read or write", () => {
		const read = vi.spyOn(window.localStorage, "getItem").mockImplementation(() => { throw new Error("blocked"); });
		const write = vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new Error("full"); });
		expect(readShownLinks().size).toBe(0);
		expect(linksToAnnounce([studio])).toEqual([studio]);
		expect(() => rememberShownLinks([studio], [studio])).not.toThrow();
		expect(read).toHaveBeenCalledWith(SHOWN_LINKS);
		expect(write).toHaveBeenCalledWith(SHOWN_LINKS, expect.any(String));
	});

	it("keeps only keys of current links when saving", () => {
		rememberShownLinks([studio, buildBox], [studio, buildBox]);
		rememberShownLinks([laptop], [studio, laptop]);
		expect(JSON.parse(window.localStorage.getItem(SHOWN_LINKS) ?? "[]")).toEqual([linkNoticeKey(studio), linkNoticeKey(laptop)]);
	});

	it("does not announce a link the person is making with the switch", () => {
		startSwitchLink("h_studio");
		try {
			expect(linksToAnnounce([studio, laptop])).toEqual([laptop]);
			// Only the outbound link the switch makes is its own.
			expect(linksToAnnounce([link({ direction: "inbound", url: undefined })])).toHaveLength(1);
		} finally {
			endSwitchLink("h_studio");
		}
		expect(linksToAnnounce([studio])).toEqual([studio]);
	});
});
