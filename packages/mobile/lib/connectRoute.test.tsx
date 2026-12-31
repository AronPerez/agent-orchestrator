import { act, create, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { ServerConfig } from "./config";
import type { ManualConnectProps } from "./useManualConnect";

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true, IS_REACT_NATIVE_TEST_ENVIRONMENT: true });

const fixtures = vi.hoisted(() => ({
	params: {} as { resultKey?: string; hostId?: string; from?: string },
	focused: true,
	reloadConfig: vi.fn(async () => null),
	backOr: vi.fn(),
	host: { id: "host-1", name: "Studio Mac", token: "secret", endpoints: [{ kind: "lan", host: "192.168.1.24", port: 3011, secure: false }] },
}));

vi.mock("react-native", () => ({ StyleSheet: { create: (styles: unknown) => styles }, View: "View" }));
vi.mock("expo-router", () => ({
	Stack: { Screen: "StackScreen" },
	useLocalSearchParams: () => fixtures.params,
	useNavigation: () => ({ isFocused: () => fixtures.focused, setOptions: vi.fn() }),
	useRouter: () => ({}),
}));
vi.mock("./ManualConnectSheet", () => ({ ManualConnectSheet: "ManualConnectSheet" }));
vi.mock("./hosts", () => ({ activeHost: async () => fixtures.host, findHost: async () => fixtures.host }));
vi.mock("./account", () => ({ loadAccount: async () => null }));
vi.mock("./accountHosts", () => ({ shareHostName: vi.fn(), unignoreAccountHost: vi.fn() }));
vi.mock("./backNavigation", () => ({ backOr: fixtures.backOr }));
vi.mock("./push", () => ({ registerForPush: vi.fn(async () => {}) }));
vi.mock("./LoadingState", () => ({ LoadingState: "LoadingState" }));
vi.mock("./store", () => ({ useApp: () => ({ config: null, currentHostId: null, reloadConfig: fixtures.reloadConfig }) }));
vi.mock("./telemetry/runtime", () => ({ mobileTelemetry: () => null }));
vi.mock("./ui", () => ({ EmptyState: "EmptyState" }));
vi.mock("./RouteErrorBoundary", () => ({ RouteErrorBoundary: "RouteErrorBoundary" }));

import ConnectRoute from "../app/connect";
import { parkSheetResult, releaseSheetResult } from "./sheetResult";

const connection: ServerConfig = { host: "192.168.1.24", httpPort: "3011", muxPort: "14801", secure: false, password: "secret" };

let renderer: ReactTestRenderer | undefined;

beforeEach(() => {
	fixtures.params = {};
	fixtures.focused = true;
	fixtures.reloadConfig.mockClear();
	fixtures.backOr.mockClear();
});
afterEach(() => {
	act(() => renderer?.unmount());
	renderer = undefined;
});

/** Opens the page and has its form report a finished connect or save. */
async function connected(made?: ServerConfig) {
	await act(async () => { renderer = create(<ConnectRoute />); });
	const form = renderer!.root.findByType("ManualConnectSheet" as never).props as ManualConnectProps;
	await act(async () => form.onConnected(made));
}

it("connects to a new machine when no page waits for the answer", async () => {
	await connected(connection);
	expect(fixtures.reloadConfig).toHaveBeenCalledTimes(1);
	expect(fixtures.backOr).toHaveBeenCalledTimes(1);
});

it("connects to a new machine after the person left while it was connecting", async () => {
	const done = vi.fn();
	const resultKey = parkSheetResult(done);
	fixtures.params = { resultKey };
	// Leaving the page releases what its opener parked.
	releaseSheetResult(resultKey);
	fixtures.focused = false;
	await connected(connection);
	expect(fixtures.reloadConfig).toHaveBeenCalledTimes(1);
	expect(fixtures.backOr).not.toHaveBeenCalled();
	expect(done).not.toHaveBeenCalled();
});

it("goes back and tells the page that opened it", async () => {
	const done = vi.fn();
	fixtures.params = { resultKey: parkSheetResult(done) };
	await connected(connection);
	expect(fixtures.backOr).toHaveBeenCalledTimes(1);
	expect(done).toHaveBeenCalledTimes(1);
});

it("reads the machines again after an edit", async () => {
	fixtures.params = { hostId: "host-1" };
	await connected();
	expect(fixtures.reloadConfig).toHaveBeenCalledTimes(1);
	expect(fixtures.backOr).toHaveBeenCalledTimes(1);
});
