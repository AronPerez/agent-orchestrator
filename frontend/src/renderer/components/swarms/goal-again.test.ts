import { afterEach, describe, expect, it, vi } from "vitest";
import { rememberAttachmentName } from "../../lib/chat-attachment-names";
import { withAttachmentReferences } from "../chat/messageAttachments";
import { REQUESTED_WORKERS_HEADING } from "../swarm/swarm-request";
import { goalFileName, placeGoalPictures, readGoalAgain } from "./goal-again";

const PICTURE = ".ao/attachments/image-a1.png";
const LOG = ".ao/attachments/attachment-b2.log";
const asked = `${REQUESTED_WORKERS_HEADING}\n1. Codex: Check narrow windows`;
const record = (body: string, paths: string[], sentToSessionId = "lead-1") => ({ goal: withAttachmentReferences(body, paths), sentToSessionId });

/** The staged files each session still has, by path. */
function serve(sessions: Record<string, Record<string, string>>) {
	const fetch = vi.fn(async (input: RequestInfo | URL) => {
		const found = /\/sessions\/([^/]+)\/preview\/files\/(.+)\?raw=true$/.exec(String(input));
		const contents = found ? sessions[found[1]!]?.[found[2]!] : undefined;
		return contents === undefined ? new Response("", { status: 404 }) : new Response(contents, { headers: { "Content-Type": "text/plain" } });
	});
	vi.stubGlobal("fetch", fetch);
	return fetch;
}

const read = async (files: { path: string; file: File }[]) =>
	Promise.all(files.map(async ({ path, file }) => ({ path, name: file.name, contents: await file.text() })));

afterEach(() => vi.unstubAllGlobals());

describe("readGoalAgain", () => {
	it("reads the files from the session the goal was first sent to, and leaves the words", async () => {
		const fetch = serve({ "lead-1": { [PICTURE]: "pixels", [LOG]: "failed once" } });
		const again = await readGoalAgain(record(`Fix ${PICTURE} please.\n\n${asked}`, [PICTURE, LOG]), "http://127.0.0.1:1");

		expect(again.text).toBe(`Fix ${PICTURE} please.`);
		expect(again.missing).toEqual([]);
		expect(await read(again.files)).toEqual([
			{ path: PICTURE, name: "image-a1.png", contents: "pixels" },
			{ path: LOG, name: "attachment-b2.log", contents: "failed once" },
		]);
		expect(fetch).toHaveBeenCalledWith(`http://127.0.0.1:1/api/v1/sessions/lead-1/preview/files/${LOG}?raw=true`);
	});

	it("gives a file the name it was attached under, where this app knows it", async () => {
		serve({ "lead-1": { [LOG]: "failed once" } });
		rememberAttachmentName(LOG, "size-filter.test.log");
		rememberAttachmentName(PICTURE, "header.png");
		const again = await readGoalAgain(record("Fix the filter.", [PICTURE, LOG]), "");

		expect(again.files.map(({ file }) => file.name)).toEqual(["size-filter.test.log"]);
		expect(again.missing.map(goalFileName)).toEqual(["header.png"]);
		window.localStorage.clear();
	});

	// The service saves a file under the type it is attached with.
	it.each([
		["markdown", "text/plain; charset=utf-8", "text/markdown"],
		["md", "text/plain; charset=utf-8", "text/md"],
		["yaml", "text/plain; charset=utf-8", "text/yaml"],
		["x-sqlite3", "application/octet-stream", "application/x-sqlite3"],
		["txt", "text/plain; charset=utf-8", "text/plain"],
		["csv", "text/csv; charset=utf-8", "text/csv"],
		["png", "image/png", "image/png"],
	])("keeps a .%s file's extension on its copy", async (ext, served, expected) => {
		vi.stubGlobal("fetch", vi.fn(async () => new Response("x", { headers: { "Content-Type": served } })));
		const again = await readGoalAgain(record("Read it.", [`.ao/attachments/attachment-c3.${ext}`]), "");

		expect(again.files.map(({ file }) => file.type)).toEqual([expected]);
	});

	it("lists a file it cannot read and keeps the rest", async () => {
		serve({ "lead-1": { [LOG]: "failed once" } });
		const again = await readGoalAgain(record("Fix the filter.", [PICTURE, LOG]), "");

		expect(again.files.map((file) => file.path)).toEqual([LOG]);
		expect(again.missing).toEqual([PICTURE]);
	});

	it("lists every file when that chat cannot be reached", async () => {
		vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("offline")));

		await expect(readGoalAgain(record("Fix the filter.", [PICTURE, LOG]), "")).resolves.toEqual({
			text: "Fix the filter.",
			files: [],
			missing: [PICTURE, LOG],
		});
	});

	it("asks for nothing when no session is recorded", async () => {
		const fetch = serve({});
		const again = await readGoalAgain(record("Fix the filter.", [LOG], ""), "");

		expect(again.missing).toEqual([LOG]);
		expect(fetch).not.toHaveBeenCalled();
	});

	it("keeps the pictures of a goal that had no words as its words", async () => {
		serve({ "lead-1": { [PICTURE]: "pixels" } });

		expect((await readGoalAgain(record("", [PICTURE]), "")).text).toBe(PICTURE);
		expect((await readGoalAgain(record(asked, [PICTURE]), "")).text).toBe(PICTURE);
	});
});

describe("placeGoalPictures", () => {
	const second = ".ao/attachments/image-c3.png";

	it("points each picture at its new copy, and names one that did not come", () => {
		const moved = new Map([[PICTURE, ".ao/attachments/image-z9.png"]]);

		expect(placeGoalPictures(`Match ${second} to ${PICTURE}.`, [PICTURE, second], moved)).toBe(
			"Match [Image 2] to .ao/attachments/image-z9.png.",
		);
	});

	it("leaves a path the goal did not attach", () => {
		expect(placeGoalPictures(`Read ${PICTURE}.`, [], new Map())).toBe(`Read ${PICTURE}.`);
	});
});
