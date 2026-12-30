import { readlink, realpath, symlink } from "node:fs/promises";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";

export async function waitForDesktopInstallDaemon(
	directory: string,
	release: string,
	cancelled: () => boolean,
): Promise<boolean> {
	const starter = path.join(directory, "daemon-starter");
	// The installer uses the same create-only symlink to claim the background start.
	try {
		await symlink("desktop", starter);
		return true;
	} catch (error) {
		const code = (error as NodeJS.ErrnoException).code;
		if (code !== "EEXIST" && code !== "ENOENT") return false;
	}

	const deadline = Date.now() + 5 * 60_000;
	while (!cancelled() && Date.now() < deadline) {
		try {
			const owner = await readlink(starter);
			if (owner === "desktop") return true;
			if (owner !== "launch-agent") return false;
		} catch (error) {
			if ((error as NodeJS.ErrnoException).code !== "ENOENT") return false;
			try {
				return await realpath(path.join(directory, "..", "current")) === await realpath(release);
			} catch {
				return false;
			}
		}
		await delay(250);
	}
	return false;
}
