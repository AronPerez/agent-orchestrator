import { createHash } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";

const CLOUDFLARED_LICENSE_SHA256 = new Map([
	["2026.10.2", "58d1e17ffe5109a7ae296caafcadfdbe6a7d176f0bc4ab01e12a689b0499d8bd"],
]);

export async function prepareCloudflaredLicense(version, licensePath, download) {
	const expected = CLOUDFLARED_LICENSE_SHA256.get(version);
	if (!expected) throw new Error(`cloudflared ${version} has no pinned licence checksum`);
	const matches = (bytes) => createHash("sha256").update(bytes).digest("hex") === expected;
	try {
		if (matches(await readFile(licensePath))) return;
	} catch (error) {
		if (error?.code !== "ENOENT") throw error;
	}
	const license = await download(`https://raw.githubusercontent.com/cloudflare/cloudflared/${version}/LICENSE`);
	if (!matches(license)) throw new Error(`cloudflared ${version} licence checksum mismatch`);
	await writeFile(licensePath, license);
}
