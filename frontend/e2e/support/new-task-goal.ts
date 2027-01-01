import { expect, type Page } from "@playwright/test";
import type { components } from "../../src/api/schema";
import { agentReadiness } from "../../src/renderer/test/agent-readiness-fixtures";
import { installFakeAgent } from "./fake-bridge";

const workerId = "goal-worker";
const at = "2026-08-26T06:00:00Z";

/** The new sidebar, with which New task has a folder picker. Called after the page's other routes. */
export const showNewSidebar = (page: Page) => page.route("http://127.0.0.1:8080/api/v1/settings", (route) =>
	route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"], orchestratorMode: "v2" } }));

/** Has New task start its session in a new folder. */
export async function startInNewFolder(page: Page, name: string) {
	await page.getByRole("button", { name: "Folder: No folder" }).click();
	await page.getByRole("menuitem", { name: "New folder" }).click();
	await page.getByRole("textbox", { name: "Folder name" }).fill(name);
	await page.keyboard.press("Enter");
	await expect(page.getByRole("button", { name: `Folder: ${name}`, exact: true })).toBeEnabled();
}

/** A New task page for one local project, with its chat session once a task starts. */
export async function openNewTask(page: Page, { projectId = "storefront", refusal, loseFirstAnswer, lookup, terminalRecovery, ordinaryReadiness, holdProject, swarm, firstGoal, goalRecorded, workspace, cloudWithoutFiles }: {
	projectId?: string;
	/** The first start gets no answer at all, so nobody knows whether it went through. */
	loseFirstAnswer?: boolean;
	/** What the service says a lost start became, read at each ask. Without it, the service is too old to say. */
	lookup?: () => "started" | "none" | "unreachable";
	/** What the first start is refused with; later ones go through. */
	refusal?: { code: string; message: string };
	terminalRecovery?: { failure: "lost" | "server"; baseURL: string };
	ordinaryReadiness?: { baseURL: string };
	/** Keeps the project's read waiting until `releaseProject`, so a send has to wait for it. */
	holdProject?: boolean;
	/** The project takes a swarm; what its orchestrator is given is in `staged`. */
	swarm?: boolean;
	/** How the first swarm goal ends once `releaseGoal` is called: its files or its message are refused, its answer is lost, or it is taken. */
	firstGoal?: "files refused" | "refused" | "lost" | "taken";
	/** Whether the service's record has the goal, read at each ask. */
	goalRecorded?: () => boolean;
	/** Each load of the page, and each project opened in it, gets a workspace of its own, which takes the files attached to the box. */
	workspace?: boolean;
	/** Signed in to a Cloud whose tasks take no files. */
	cloudWithoutFiles?: boolean;
} = {}) {
	const blocked: string[] = [];
	const pageErrors: string[] = [];
	if (terminalRecovery || ordinaryReadiness) {
		expect(await page.context().storageState()).toEqual({ cookies: [], origins: [] });
		await page.context().route("**/*", async (route) => {
			const url = new URL(route.request().url());
			if (url.origin === new URL((terminalRecovery ?? ordinaryReadiness)!.baseURL).origin && ["GET", "HEAD"].includes(route.request().method())) return route.continue();
			blocked.push(`${route.request().method()} ${url.origin}${url.pathname}`);
			return route.abort("blockedbyclient");
		});
		await page.routeWebSocket(/.*/, (socket) => socket.close());
		page.on("pageerror", (error) => pageErrors.push(error.message));
	}
	// A held picture's name in the box means nothing to a service, whatever the page asks it for.
	page.on("request", (request) => {
		if (/attachments(?:\/|%2F)image-/i.test(request.url() + (request.postData() ?? ""))) pageErrors.push(`${request.url()} names a held picture`);
	});
	await page.emulateMedia({ reducedMotion: "reduce" });
	await installFakeAgent(page, { projectId, projectName: projectId, workers: [] });
	if (cloudWithoutFiles) {
		await page.addInitScript(() => {
			const ao = (window as unknown as { ao: Record<string, Record<string, unknown>> }).ao;
			const user = { id: "user_e2e", email: "e2e@example.test", displayName: "E2E" };
			ao.cloud.getSession = async () => ({ user, organizations: [] });
			ao.cloudCp.request = async ({ path }: { path: string }) => {
				const me = { user, organizations: [{ id: "org-e2e", displayName: "Example", offering: { kind: "b2c", providers: ["freestyle"], defaultProvider: "freestyle", billingMode: "off", features: [] } }] };
				return path.split("?")[0]!.endsWith("/me")
					? { status: 200, headers: { "content-type": "application/json" }, body: JSON.stringify(me) }
					: { status: 404, headers: { "content-type": "application/json" }, body: "{}" };
			};
		});
	}
	const requests: Record<string, unknown>[] = [];
	const rawRequests: string[] = [];
	const staged: { upload: components["schemas"]["AttachmentInput"]; path: string }[] = [];
	const goals: Record<string, unknown>[] = [];
	let goalWaits = false;
	let releaseGoal = () => {};
	const goalAnswer = new Promise<void>((resolve) => { releaseGoal = resolve; });
	const workspaces: Record<string, { path: string; mimeType: string; body: Buffer }[]> = {};
	const uploads: { bytes: number; uploadId: string }[] = [];
	let preparations = 0;
	let preparationReads = 0;
	let releasePreparation = () => {};
	const preparation = new Promise<void>((resolve) => { releasePreparation = resolve; });
	let releasePermissions = () => {};
	const permissions = new Promise<void>((resolve) => { releasePermissions = resolve; });
	let permissionsReleased = false;
	let permissionReads = 0;
	let projectLoaded = false;
	let releaseProject = () => {};
	const projectRead = new Promise<void>((resolve) => { releaseProject = resolve; });
	await page.route("http://127.0.0.1:8080/api/v1/**", async (route) => {
		const pathname = new URL(route.request().url()).pathname;
		if (workspace && /^\/api\/v1\/projects\/[^/]+\/tasks\/prepare$/.test(pathname)) {
			const token = `goal-workspace-${Object.keys(workspaces).length + 1}`;
			workspaces[token] = [];
			return route.fulfill({ json: { taskPreparation: token } });
		}
		const [, token, rest] = /^\/api\/v1\/sessions\/(goal-workspace-\d+)\/(.+)$/.exec(pathname) ?? [];
		if (token && rest === "workspace/paths") return route.fulfill({ json: { paths: [], truncated: false } });
		if (token && rest === "attachments") {
			const { attachments } = route.request().postDataJSON() as { attachments: { mimeType: string; data: string }[] };
			const added = attachments.map(({ mimeType, data }, index) => ({
				path: `.ao/attachments/attachment-${token}-${workspaces[token].length + index + 1}.${mimeType === "image/png" ? "png" : "txt"}`,
				mimeType,
				body: Buffer.from(data, "base64"),
			}));
			workspaces[token].push(...added);
			return route.fulfill({ json: { paths: added.map(({ path }) => path) } });
		}
		if (token && rest?.startsWith("preview/files/")) {
			const file = workspaces[token].find(({ path }) => rest === `preview/files/${path}`);
			return file ? route.fulfill({ contentType: file.mimeType, body: file.body }) : route.fulfill({ status: 404, json: { code: "NOT_FOUND" } });
		}
		if (terminalRecovery && pathname === `/api/v1/projects/${projectId}/tasks/prepare`) {
			const token = `goal-prepared-${++preparations}`;
			await preparation;
			return route.fulfill({ json: { taskPreparation: token } });
		}
		if (terminalRecovery && /^\/api\/v1\/sessions\/goal-prepared-\d+\/workspace\/paths$/.test(pathname)) {
			preparationReads++;
			return route.fulfill({ json: { paths: [], truncated: false } });
		}
		if ((terminalRecovery || ordinaryReadiness) && pathname === "/api/v1/attachment-uploads") {
			const uploadId = `goal-upload-${uploads.length + 1}`;
			uploads.push({ bytes: route.request().postDataBuffer()?.length ?? 0, uploadId });
			return route.fulfill({ json: { uploadId } });
		}
		if (swarm && pathname === "/api/v1/swarms") return route.fulfill({ json: { swarms: goalRecorded?.() && route.request().url().includes("clientMessageId=") ? [{ id: "goal-swarm" }] : [] } });
		if (swarm && pathname === "/api/v1/orchestrators") return route.fulfill({ json: { orchestrator: { id: `${projectId}-orchestrator` } } });
		if (swarm && pathname === `/api/v1/sessions/${projectId}-orchestrator/attachments`) {
			const { attachments } = route.request().postDataJSON() as components["schemas"]["StageSessionAttachmentsRequest"];
			if (firstGoal === "files refused" && !goalWaits) {
				goalWaits = true;
				await goalAnswer;
				return route.fulfill({ status: 400, json: { code: "VALIDATION", message: "The files were refused" } }).catch(() => undefined);
			}
			const added = attachments.map((upload, index) => ({
				upload,
				path: `.ao/attachments/attachment-goal-${staged.length + index + 1}.${upload.mimeType === "image/png" ? "png" : "txt"}`,
			}));
			staged.push(...added);
			return route.fulfill({
				status: 201,
				json: { paths: added.map(({ path }) => path), sessionId: `${projectId}-orchestrator` } satisfies components["schemas"]["StageSessionAttachmentsResponse"],
			});
		}
		if (swarm && pathname === `/api/v1/sessions/${projectId}-orchestrator/conversation/messages`) {
			goals.push(route.request().postDataJSON() as Record<string, unknown>);
			if (firstGoal && firstGoal !== "files refused" && !goalWaits) {
				goalWaits = true;
				await goalAnswer;
				if (firstGoal === "lost") return route.abort("connectionreset").catch(() => undefined);
				if (firstGoal === "refused") return route.fulfill({ status: 400, json: { code: "VALIDATION", message: "The goal was refused" } }).catch(() => undefined);
			}
		}
		if (pathname === "/api/v1/session-requests") {
			const found = lookup?.();
			if (found === "unreachable") return route.abort("connectionrefused");
			if (!found) return route.fulfill({ status: 404, json: { code: "NOT_FOUND" } });
			return route.fulfill({ json: found === "started" ? { state: "started", session: { id: workerId, projectId, displayName: "Size filter for the product list" } } : { state: "none" } });
		}
		if (pathname === "/api/v1/settings") return route.fulfill({ json: { defaultSessionMode: "chat", chatHarnesses: ["codex"], ...(cloudWithoutFiles ? { cloudEnabled: true, localEnabled: true, cloudControlPlaneUrl: "https://cloud.e2e.test" } : {}) } });
		if (pathname === "/api/v1/agents/chat/permission-modes") {
			permissionReads++;
			if (ordinaryReadiness && !permissionsReleased) await permissions;
			return route.fulfill({ json: { agents: [{ agent: "codex", modes: ["default", "accept-edits", "auto", "bypass-permissions"] }] } });
		}
		if (pathname.startsWith("/api/v1/agents/readiness")) return route.fulfill({ json: { agents: [agentReadiness("codex", "Codex")] } });
		if ((terminalRecovery || ordinaryReadiness) && /^\/api\/v1\/agents\/codex\/models(?:\/refresh)?$/.test(pathname)) {
			return route.fulfill({ json: { agent: "codex", selectionMode: "catalog", models: [{ id: "default", label: "Default", isDefault: true }], allowCustom: false } });
		}
		const [, readId] = /^\/api\/v1\/projects\/([^/]+)$/.exec(pathname) ?? [];
		if (readId === projectId || (workspace && readId)) {
			projectLoaded = true;
			if (holdProject) await projectRead;
			return route.fulfill({ json: { status: "ok", project: { id: readId, agent: "codex", config: { worker: { agent: "codex" } } } } });
		}
		if (pathname === "/api/v1/orchestrators/delegate") {
			requests.push(route.request().postDataJSON() as Record<string, unknown>);
			rawRequests.push(route.request().postData()!);
			if (terminalRecovery) {
				if (requests.length === 1) return route.fulfill({ status: 400, json: { code: "CHAT_DRIVER_UNAVAILABLE", message: "Chat is unavailable in this proof" } });
				if (requests.length === 2) return terminalRecovery.failure === "lost" ? route.abort("connectionreset") : route.fulfill({ status: 500, json: { code: "INTERNAL_ERROR", message: "The launch outcome is unknown" } });
				if (requests.length === 3) return route.fulfill({ status: 400, json: { code: "INVALID_WORKER_CONTRACT", message: "The retry was refused; the original outcome is unknown" } });
				if (requests.length === 4) return route.fulfill({ status: 400, json: { code: "MODEL_CAPABILITIES_UNAVAILABLE", message: "Refresh the model catalog" } });
				return route.abort("connectionreset");
			}
			if (ordinaryReadiness) return route.abort("connectionreset");
			if (loseFirstAnswer && requests.length === 1) return route.abort("connectionreset");
			if (refusal && requests.length === 1) return route.fulfill({ status: 400, json: { error: "validation", ...refusal } });
			await page.evaluate((id) => (window as unknown as { __aoFakeAgent: { createWorker: (worker: unknown) => void } }).__aoFakeAgent
				.createWorker({ id, provider: "codex", title: "Add a size filter", mode: "chat" }), workerId);
			return route.fulfill({ json: { workerId } });
		}
		if (pathname === `/api/v1/sessions/${workerId}/conversation`) {
			return route.fulfill({ json: {
				conversationId: "goal-conversation", sessionId: workerId, harness: "codex", mode: "chat", controller: "ready",
				latestSequence: 1, oldestSequence: 1, hasMoreBefore: false,
				turns: [{ id: "t1", state: "running", requestedAt: at, startedAt: at }],
				messages: [{ kind: "message", id: "m1", turnId: "t1", sequence: 1, revision: 0, role: "user", origin: "human", text: "Add a size filter", streaming: false, createdAt: at }],
				activities: [], settings: {},
			} });
		}
		return route.fulfill({ json: { status: "ok" } });
	});
	await page.goto(`/#/new?project=${projectId}`);
	const task = page.getByRole("combobox", { name: "Message the agent" });
	await expect(task).toBeVisible();
	return {
		get permissionReads() { return permissionReads; },
		get projectLoaded() { return projectLoaded; },
		releaseProject: () => releaseProject(),
		releasePermissions: () => { permissionsReleased = true; releasePermissions(); },
		requests,
		rawRequests,
		uploads,
		staged,
		goals,
		get goalWaits() { return goalWaits; },
		releaseGoal: () => releaseGoal(),
		workspaces,
		blocked,
		pageErrors,
		releasePreparation: async () => {
			await expect.poll(() => preparations).toBeGreaterThan(0);
			releasePreparation();
			await expect.poll(() => preparationReads).toBeGreaterThan(0);
		},
		workerId,
		task,
		goalButton: page.getByRole("button", { name: "Goal", exact: true }),
		goal: page.getByRole("textbox", { name: "Goal" }),
		limit: page.getByRole("combobox", { name: "Time limit" }),
		sendButton: page.getByRole("button", { name: "Send message", exact: true }),
	};
}
