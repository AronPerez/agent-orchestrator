import { version } from "./package.json";
import { sourceIdentity } from "./scripts/build-identity.mjs";

export function desktopBuildIdentity(): string {
	return `${version}:${appBuildIdentity()}:${process.env.AO_DESKTOP_BUILD_ID ?? "web"}`;
}

/** Source identity shared by the app and scripted daemon builds. */
export function appBuildIdentity(): string {
	return sourceIdentity();
}
