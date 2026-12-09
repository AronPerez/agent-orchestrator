import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// Fork policy for the phone: no PostHog client without a key, and off until a
// paired desktop that is opted in says otherwise.

const { storage, postHogCreated, sentryConsent } = vi.hoisted(() => ({
	storage: new Map<string, string>(),
	postHogCreated: vi.fn(),
	sentryConsent: vi.fn(),
}));

vi.mock("@react-native-async-storage/async-storage", () => ({
	default: {
		getItem: async (key: string) => storage.get(key) ?? null,
		setItem: async (key: string, value: string) => void storage.set(key, value),
		removeItem: async (key: string) => void storage.delete(key),
	},
}));
vi.mock("expo-constants", () => ({ default: { expoConfig: { version: "1.0.0" } } }));
vi.mock("expo-crypto", () => ({ randomUUID: () => "00000000-0000-4000-8000-000000000000" }));
vi.mock("expo-device", () => ({ isDevice: true, totalMemory: 1 }));
vi.mock("expo-updates", () => ({ isEnabled: false }));
vi.mock("react-native", () => ({ Platform: { OS: "ios" } }));
vi.mock("posthog-react-native", () => ({
	default: class {
		constructor() {
			postHogCreated();
		}
		capture() {}
		register() {}
		unregister() {}
		identify() {}
		reset() {}
		optOut() {}
		optIn() {}
	},
}));
vi.mock("../api", () => ({ getTelemetryIdentity: async () => null }));
vi.mock("../installId", () => ({ cachedInstallId: () => null, installIdCreatedThisLaunch: () => false, primeInstallId: async () => {} }));
vi.mock("./firstAppVersion", () => ({ cachedFirstAppVersion: () => null, primeFirstAppVersion: async () => {} }));
vi.mock("../sentry", () => ({
	mobileSentryConfigured: () => Boolean(process.env.EXPO_PUBLIC_SENTRY_DSN),
	setMobileDaemonVersions: () => {},
	setMobileSentryConsent: sentryConsent,
	setMobileSentryPairedInstallId: () => {},
}));

async function launch() {
	vi.resetModules();
	const runtime = await import("./runtime");
	const telemetry = runtime.initMobileTelemetry();
	await runtime.loadMobileOptOut();
	return telemetry;
}

beforeEach(() => {
	vi.stubGlobal("__DEV__", false);
	vi.useFakeTimers();
	storage.clear();
	postHogCreated.mockClear();
	sentryConsent.mockClear();
});
afterEach(() => {
	vi.useRealTimers();
	vi.unstubAllEnvs();
	vi.unstubAllGlobals();
});

describe("fork mobile telemetry", () => {
	// An upstream sync that restores a baked-in key or DSN must fail here.
	it("ships no default PostHog key or Sentry DSN", async () => {
		expect((await import("./config")).MOBILE_POSTHOG_KEY).toBe("");
		expect((await import("../sentry-config")).DEFAULT_SENTRY_DSN).toBe("");
	});

	it("builds nothing when the build has no key and no DSN", async () => {
		expect(await launch()).toBeNull();
		expect(postHogCreated).not.toHaveBeenCalled();
		expect(storage.size).toBe(0);
	});

	it("builds no PostHog client for a build with only a Sentry DSN", async () => {
		vi.stubEnv("EXPO_PUBLIC_SENTRY_DSN", "https://public@example.test/1");
		expect(await launch()).not.toBeNull();
		expect(postHogCreated).not.toHaveBeenCalled();
	});

	it("is opted out until a choice is recorded", async () => {
		vi.stubEnv("EXPO_PUBLIC_POSTHOG_KEY", "test-key");
		vi.stubEnv("EXPO_PUBLIC_AO_OFFICIAL_BUILD", "true");
		const telemetry = await launch();
		expect(sentryConsent).toHaveBeenLastCalledWith(false);

		// A paired desktop that is opted in turns it on, and that survives a relaunch.
		telemetry?.adoptDesktopIdentity({ optedOut: false });
		expect(sentryConsent).toHaveBeenLastCalledWith(true);
		sentryConsent.mockClear();
		await launch();
		expect(sentryConsent).toHaveBeenLastCalledWith(true);
	});
});
