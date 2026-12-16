import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// Fork-only: the opt-in personal iOS build (plugins/withPersonalIosBuild.js).
// These resolve the real project config the way `expo config --type introspect`
// does, so they cover the plugin's place in app.json and the mods of the
// plugins it has to follow (expo-notifications, expo-sharing, expo-updates).

type Entitlements = Record<string, unknown>;
type ExpoConfig = {
	ios?: { bundleIdentifier?: string; entitlements?: Entitlements; infoPlist?: Record<string, unknown> };
	updates?: Record<string, unknown>;
	plugins?: (string | [string, unknown])[];
	_internal?: { modResults?: { ios?: { expoPlist?: Record<string, unknown> } } };
};
type TargetConfig = { bundleIdentifier?: string; entitlements?: Entitlements };
type Plugin = ((config: ExpoConfig) => ExpoConfig) & {
	personalIosBuild(env: Record<string, string | undefined>): { bundleIdentifier: string; appGroups: boolean } | null;
	stripAppGroups(directory: string): void;
};

const require = createRequire(import.meta.url);
const projectRoot = fileURLToPath(new URL("..", import.meta.url));
const APP_GROUPS = "com.apple.security.application-groups";
const VARS = ["AO_IOS_BUNDLE_ID", "AO_IOS_NO_APP_GROUP"] as const;
type Vars = Partial<Record<(typeof VARS)[number], string>>;

const plugin = () => require("./withPersonalIosBuild") as Plugin;
const { getPrebuildConfigAsync } = require("@expo/prebuild-config") as {
	getPrebuildConfigAsync(root: string, options: { platforms: string[] }): Promise<{ exp: ExpoConfig }>;
};
const { compileModsAsync } = require("@expo/config-plugins/build/plugins/mod-compiler") as {
	compileModsAsync(config: ExpoConfig, options: Record<string, unknown>): Promise<ExpoConfig>;
};

function targetConfig(name: string, config: ExpoConfig): TargetConfig {
	const exported = require(path.join(projectRoot, "targets", name, "expo-target.config.js")) as TargetConfig | ((config: ExpoConfig) => TargetConfig);
	return typeof exported === "function" ? exported(config) : exported;
}

async function withEnv<T>(vars: Vars, run: () => Promise<T> | T): Promise<T> {
	const saved = VARS.map((name) => [name, process.env[name]] as const);
	for (const name of VARS) {
		if (vars[name] === undefined) delete process.env[name];
		else process.env[name] = vars[name];
	}
	try {
		return await run();
	} finally {
		for (const [name, value] of saved) {
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	}
}

/** The introspected iOS config plus both Watch target configs, under `vars`. */
function resolveIos(vars: Vars) {
	return withEnv(vars, async () => {
		const { exp } = await getPrebuildConfigAsync(projectRoot, { platforms: ["ios"] });
		const watch = targetConfig("watch", exp);
		const widget = targetConfig("watch-widget", exp);
		const config = await compileModsAsync(exp, { projectRoot, introspect: true, platforms: ["ios"], assertMissingModProviders: false });
		return { config, watch, widget, expoPlist: config._internal?.modResults?.ios?.expoPlist ?? {} };
	});
}

const SLOW = 60_000;

describe("personal iOS build", () => {
	it("leaves the official build untouched when AO_IOS_BUNDLE_ID is unset", async () => {
		const official = { ios: { bundleIdentifier: "aoagents.ao" }, updates: { url: "https://u.expo.dev/x" } };
		expect(await withEnv({}, () => plugin()(official))).toBe(official);

		const { config, watch, widget, expoPlist } = await resolveIos({});
		expect(config.ios?.bundleIdentifier).toBe("aoagents.ao");
		expect(config.ios?.entitlements?.["aps-environment"]).toBe("development");
		expect(config.ios?.entitlements?.[APP_GROUPS]).toEqual(["group.aoagents.ao"]);
		expect(expoPlist.EXUpdatesEnabled).toBe(true);
		expect(expoPlist.EXUpdatesURL).toBe("https://u.expo.dev/2d7dec61-2206-4943-8582-a37e160907ea");
		expect(watch.bundleIdentifier).toBe(".watch");
		expect(widget.bundleIdentifier).toBe(".watch.attention");
		expect(watch.entitlements?.[APP_GROUPS]).toEqual(["group.aoagents.ao.watch"]);
		expect(widget.entitlements?.[APP_GROUPS]).toEqual(["group.aoagents.ao.watch"]);
	}, SLOW);

	it("derives every bundle id and app group from AO_IOS_BUNDLE_ID", async () => {
		const { config, watch, widget } = await resolveIos({ AO_IOS_BUNDLE_ID: "com.example.ao" });
		expect(config.ios?.bundleIdentifier).toBe("com.example.ao");
		// Relative ids: apple-targets appends them to the phone's bundle id.
		expect(watch.bundleIdentifier).toBe(".watch");
		expect(widget.bundleIdentifier).toBe(".watch.attention");
		expect(watch.entitlements?.[APP_GROUPS]).toEqual(["group.com.example.ao.watch"]);
		expect(widget.entitlements?.[APP_GROUPS]).toEqual(["group.com.example.ao.watch"]);
		// expo-sharing's share extension group follows the phone's bundle id too.
		expect(config.ios?.entitlements?.[APP_GROUPS]).toEqual(["group.com.example.ao"]);
		expect(config.ios?.infoPlist?.ExpoShareIntoAppGroupId).toBe("group.com.example.ao");
	}, SLOW);

	it("lets the Watch app's companion id follow the phone's bundle id", () => {
		// apple-targets sets INFOPLIST_KEY_WKCompanionAppBundleIdentifier from the phone
		// target's PRODUCT_BUNDLE_IDENTIFIER; a value in the Watch Info.plist would pin it.
		const watchInfoPlist = readFileSync(path.join(projectRoot, "targets/watch/Info.plist"), "utf8");
		expect(watchInfoPlist).not.toContain("WKCompanionAppBundleIdentifier");
		const appleTargets = readFileSync(require.resolve("@bacons/apple-targets/build/configuration-list.js"), "utf8");
		expect(appleTargets).toContain("INFOPLIST_KEY_WKCompanionAppBundleIdentifier: mainAppTarget.props.buildSettings.PRODUCT_BUNDLE_IDENTIFIER");
	});

	it("drops push notifications and over-the-air updates from a personal build", async () => {
		const { config, expoPlist } = await resolveIos({ AO_IOS_BUNDLE_ID: "com.example.ao" });
		expect(config.ios?.entitlements).not.toHaveProperty("aps-environment");
		expect(config.updates?.enabled).toBe(false);
		expect(config.updates).not.toHaveProperty("url");
		expect(expoPlist.EXUpdatesEnabled).toBe(false);
		expect(expoPlist).not.toHaveProperty("EXUpdatesURL");
	}, SLOW);

	it("drops every app group with AO_IOS_NO_APP_GROUP=1", async () => {
		const { config, watch, widget } = await resolveIos({ AO_IOS_BUNDLE_ID: "com.example.ao", AO_IOS_NO_APP_GROUP: "1" });
		expect(config.ios?.bundleIdentifier).toBe("com.example.ao");
		expect(config.ios?.entitlements).not.toHaveProperty(APP_GROUPS);
		expect(watch.entitlements).toBeUndefined();
		expect(widget.entitlements).toBeUndefined();
	}, SLOW);

	it("strips app groups from every generated entitlements file but CocoaPods'", () => {
		const ios = mkdtempSync(path.join(tmpdir(), "ao-personal-ios-"));
		const plist = (body: string) => `<?xml version="1.0" encoding="UTF-8"?>\n<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n<plist version="1.0"><dict>${body}</dict></plist>\n`;
		const groups = `<key>${APP_GROUPS}</key><array><string>group.com.example.ao</string></array>`;
		const files = {
			share: path.join(ios, "expo-sharing-extension/expo-sharing-extension.entitlements"),
			watch: path.join(ios, ".targets/AOWatch/generated.entitlements"),
			pods: path.join(ios, "Pods/Some/Some.entitlements"),
		};
		try {
			for (const file of Object.values(files)) {
				mkdirSync(path.dirname(file), { recursive: true });
				writeFileSync(file, plist(`${groups}<key>keychain-access-groups</key><array><string>x</string></array>`));
			}
			plugin().stripAppGroups(ios);
			for (const file of [files.share, files.watch]) {
				const text = readFileSync(file, "utf8");
				expect(text).not.toContain(APP_GROUPS);
				expect(text).toContain("keychain-access-groups");
			}
			expect(readFileSync(files.pods, "utf8")).toContain(APP_GROUPS);
		} finally {
			if (existsSync(ios)) rmSync(ios, { recursive: true, force: true });
		}
	});

	it("refuses AO_IOS_NO_APP_GROUP without AO_IOS_BUNDLE_ID", () => {
		expect(() => plugin().personalIosBuild({ AO_IOS_NO_APP_GROUP: "1" })).toThrow(/AO_IOS_BUNDLE_ID/);
	});

	it("refuses a bundle id that is not reverse-DNS", () => {
		for (const bundleIdentifier of ["ao", "com example.ao", "com.example.ao.", "com/example/ao"]) {
			expect(() => plugin().personalIosBuild({ AO_IOS_BUNDLE_ID: bundleIdentifier })).toThrow(/AO_IOS_BUNDLE_ID/);
		}
		expect(plugin().personalIosBuild({ AO_IOS_BUNDLE_ID: " com.example.ao " })).toEqual({ bundleIdentifier: "com.example.ao", appGroups: true });
	});

	it("runs before the plugins that read the bundle id or add entitlements", () => {
		const appJson = JSON.parse(readFileSync(path.join(projectRoot, "app.json"), "utf8")) as { expo: ExpoConfig };
		const names = (appJson.expo.plugins ?? []).map((entry) => (Array.isArray(entry) ? entry[0] : entry));
		const personal = names.indexOf("./plugins/withPersonalIosBuild");
		expect(personal).toBeGreaterThanOrEqual(0);
		// apple-targets evaluates the Watch target configs and expo-sharing derives its
		// group when they run, so the bundle id must already be set. Mods of earlier
		// plugins run later, so this one's entitlements mod follows expo-notifications'.
		for (const later of ["@bacons/apple-targets", "./plugins/withShareIntoTask", "expo-notifications"]) {
			expect(names.indexOf(later)).toBeGreaterThan(personal);
		}
	});
});
