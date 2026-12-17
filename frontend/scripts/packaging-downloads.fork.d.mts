export declare const SOURCE_ONLY_NATIVE_REBUILD: Readonly<{ buildFromSource: true; useCache: false }>;
export declare function sourceOnlyNativeCacheRoot(env?: NodeJS.ProcessEnv): string;
export declare function prepareCloudflaredLicense(
	version: string,
	licensePath: string,
	download: (url: string) => Promise<Uint8Array>,
): Promise<void>;
