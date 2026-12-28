import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { canChangeSessionManager, changeSessionManager } from "./api";

vi.mock("@react-native-async-storage/async-storage", () => ({ default: { getItem: vi.fn(), setItem: vi.fn(), removeItem: vi.fn() } }));
vi.mock("expo-secure-store", () => ({ getItemAsync: vi.fn(), setItemAsync: vi.fn(), deleteItemAsync: vi.fn() }));

const config = { host: "ao.test", httpPort: "3011", muxPort: "3011", password: "secret" };
const answer = (status: number, body: unknown) => vi.mocked(fetch).mockImplementation(async () => new Response(JSON.stringify(body), { status }));
const sent = () => {
	const [url, init] = vi.mocked(fetch).mock.lastCall!;
	return { path: new URL(String(url)).pathname, method: init!.method, body: JSON.parse(String(init!.body)) };
};
beforeEach(() => { vi.stubGlobal("fetch", vi.fn()); });
afterEach(() => { vi.unstubAllGlobals(); });

describe("canChangeSessionManager", () => {
	it("asks the machine about the route for this session", async () => {
		answer(200, { allowed: true });
		expect(await canChangeSessionManager(config, "s 1")).toBe(true);
		expect(sent()).toEqual({ path: "/api/v1/access/check", method: "POST", body: { method: "PUT", path: "/api/v1/sessions/s%201/manager" } });
	});

	it("says no when this phone may not, when the route is not there, and when the machine cannot be asked", async () => {
		answer(200, { allowed: false, reason: "catalog" });
		expect(await canChangeSessionManager(config, "s-1")).toBe(false);
		answer(404, { code: "CHECK_ROUTE_NOT_FOUND" });
		expect(await canChangeSessionManager(config, "s-1")).toBe(false);
		answer(404, { code: "ROUTE_NOT_FOUND" });
		expect(await canChangeSessionManager(config, "s-1")).toBe(false);
	});

	it("does not take a failure for an answer", async () => {
		answer(500, { message: "Broken" });
		await expect(canChangeSessionManager(config, "s-1")).rejects.toMatchObject({ status: 500 });
	});
});

describe("changeSessionManager", () => {
	it("sends the manager, or null for as started, and answers the stored one", async () => {
		answer(200, { managerSessionId: "lead", previousManagerSessionId: null });
		expect(await changeSessionManager(config, "s-1", "lead")).toBe("lead");
		expect(sent()).toEqual({ path: "/api/v1/sessions/s-1/manager", method: "PUT", body: { managerSessionId: "lead" } });
		answer(200, { managerSessionId: null, previousManagerSessionId: "lead" });
		expect(await changeSessionManager(config, "s-1", null)).toBeUndefined();
		expect(sent().body).toEqual({ managerSessionId: null });
	});
});
