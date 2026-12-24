export declare function prepareCloudflaredLicense(
	version: string,
	licensePath: string,
	download: (url: string) => Promise<Uint8Array>,
): Promise<void>;
