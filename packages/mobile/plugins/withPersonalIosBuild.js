// Fork-only. An opt-in personal iOS build: the iPhone app and its Apple Watch app,
// signed with your own Apple ID, including a free "personal team". Environment
// variables switch it on; with AO_IOS_BUNDLE_ID unset this plugin returns the config
// it was given and registers no mods, so the official build is unchanged.
//
//   AO_IOS_BUNDLE_ID=com.example.ao  The phone's bundle id. The share extension
//                                    (<id>.expo-sharing-extension), the Watch app
//                                    (<id>.watch), its widget (<id>.watch.attention),
//                                    the Watch's companion id and the app groups
//                                    (group.<id>, group.<id>.watch) all follow it.
//   AO_IOS_NO_APP_GROUP=1            Also drop every App Groups entitlement, for a
//                                    team that cannot sign them.
//
// A personal build also drops the Push Notifications entitlement (personal teams
// cannot sign it, and push credentials live in upstream's EAS project) and turns
// expo-updates off, so it never downloads upstream's over-the-air JavaScript.
//
// Keep it before "@bacons/apple-targets" in app.json. apple-targets evaluates
// targets/*/expo-target.config.js, and expo-sharing derives its app group, when
// they run, so the bundle id has to be set first. Mods of earlier plugins run
// later, so the entitlements mod below also runs after expo-notifications'.
const fs = require("fs");
const path = require("path");
const plist = require("@expo/plist").default;
const { withEntitlementsPlist, withFinalizedMod } = require("@expo/config-plugins");

const APP_GROUPS = "com.apple.security.application-groups";
const BUNDLE_ID = /^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$/;

/** The environment asks for a personal build this plugin cannot make; the code says why. */
class PersonalIosBuildError extends Error {
	constructor(code, message) {
		super(`withPersonalIosBuild: ${message}`);
		this.name = "PersonalIosBuildError";
		this.code = code;
	}
}

/** The personal build the environment asks for, or null for the official build. */
function personalIosBuild(env = process.env) {
	const bundleIdentifier = (env.AO_IOS_BUNDLE_ID ?? "").trim();
	const dropAppGroups = (env.AO_IOS_NO_APP_GROUP ?? "").trim() === "1";
	if (!bundleIdentifier) {
		if (dropAppGroups) throw new PersonalIosBuildError("PERSONAL_IOS_NO_BUNDLE_ID", "AO_IOS_NO_APP_GROUP applies only to a personal build; set AO_IOS_BUNDLE_ID too");
		return null;
	}
	if (!BUNDLE_ID.test(bundleIdentifier)) {
		throw new PersonalIosBuildError("PERSONAL_IOS_BAD_BUNDLE_ID", `AO_IOS_BUNDLE_ID must be a reverse-DNS id such as com.example.ao, not "${bundleIdentifier}"`);
	}
	return { bundleIdentifier, appGroups: !dropAppGroups };
}

/**
 * Entitlements for the Watch app and its widget: the one app group they share,
 * group.<phone bundle id>.watch. None when a personal build drops app groups.
 */
function watchEntitlements(config, env = process.env) {
	const build = personalIosBuild(env);
	if (build && !build.appGroups) return undefined;
	return { [APP_GROUPS]: [`group.${config.ios.bundleIdentifier}.watch`] };
}

/** Removes app groups from every entitlements file under `directory`, CocoaPods' aside. */
function stripAppGroups(directory) {
	for (const entry of fs.readdirSync(directory, { withFileTypes: true })) {
		const file = path.join(directory, entry.name);
		if (entry.isDirectory()) {
			if (entry.name !== "Pods" && entry.name !== "build") stripAppGroups(file);
			continue;
		}
		if (!entry.name.endsWith(".entitlements")) continue;
		const entitlements = plist.parse(fs.readFileSync(file, "utf8"));
		if (!(APP_GROUPS in entitlements)) continue;
		delete entitlements[APP_GROUPS];
		fs.writeFileSync(file, plist.build(entitlements));
	}
}

function withPersonalIosBuild(config) {
	const build = personalIosBuild();
	if (!build) return config;
	const { url: _upstreamUpdates, ...updates } = config.updates ?? {};
	let personal = {
		...config,
		ios: { ...config.ios, bundleIdentifier: build.bundleIdentifier },
		updates: { ...updates, enabled: false },
	};
	personal = withEntitlementsPlist(personal, (mod) => {
		delete mod.modResults["aps-environment"];
		if (!build.appGroups) delete mod.modResults[APP_GROUPS];
		return mod;
	});
	if (!build.appGroups) {
		// The share extension writes its own entitlements file; finalized mods run last.
		personal = withFinalizedMod(personal, [
			"ios",
			async (mod) => {
				stripAppGroups(mod.modRequest.platformProjectRoot);
				return mod;
			},
		]);
	}
	return personal;
}

module.exports = withPersonalIosBuild;
module.exports.personalIosBuild = personalIosBuild;
module.exports.watchEntitlements = watchEntitlements;
module.exports.stripAppGroups = stripAppGroups;
