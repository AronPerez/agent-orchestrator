import type { prepareBetterSqlite3 as prepareCachedBetterSqlite3 } from "./native-module-cache.mjs";

export declare const SOURCE_ONLY_NATIVE_REBUILD: Readonly<{ buildFromSource: true; useCache: false }>;
export declare function sourceOnlyNativeCacheRoot(env?: NodeJS.ProcessEnv): string;
export declare function prepareBetterSqlite3(
	options: Parameters<typeof prepareCachedBetterSqlite3>[0],
	prepareHeaders?: (version: string) => Promise<string>,
): ReturnType<typeof prepareCachedBetterSqlite3>;
export declare function extractPinnedElectronHeaders(archive: Uint8Array, expected: string, root: string): Promise<string>;
export declare function preparePinnedElectronHeaders(
	version: string,
	options?: { cacheRoot?: string; download?: (url: string) => Promise<Uint8Array> },
): Promise<string>;
export declare function prepareCloudflaredLicense(
	version: string,
	licensePath: string,
	download: (url: string) => Promise<Uint8Array>,
): Promise<void>;
