import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { CloudCpError } from "../lib/cloud-cp/errors";
import { CloudProjectEnvironmentSettings, ProjectEnvironmentSettings } from "./ProjectEnvironmentSettings";
import { TooltipProvider } from "./ui/tooltip";

const { getMock, putMock, cloudGet, cloudPut } = vi.hoisted(() => ({ getMock: vi.fn(), putMock: vi.fn(), cloudGet: vi.fn(), cloudPut: vi.fn() }));
vi.mock("../lib/api-client", () => ({ apiClient: { GET: getMock, PUT: putMock }, apiErrorCode: (error: { code?: string }) => error?.code, apiErrorMessage: () => "request failed" }));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ client: { getProjectEnvironment: cloudGet, putProjectEnvironment: cloudPut }, ready: true, baseUrl: "https://cloud.test" }) }));

beforeEach(() => {
	getMock.mockReset().mockImplementation(async (path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { data: { status: "ok", project: { id: "p", name: "Example", config: { env: { EXISTING: "[REDACTED]" }, autoReview: true } } } });
	putMock.mockReset().mockResolvedValue({ data: { status: "ok" } });
});

it("saves validated variables without dropping other project settings", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	expect(value).toHaveAttribute("type", "password");
	await userEvent.clear(value);
	await userEvent.type(value, "new");
	await userEvent.click(screen.getByRole("button", { name: "Add variable" }));
	await userEvent.type(screen.getByLabelText("Name 2"), "SECOND");
	await userEvent.type(screen.getByLabelText("Value 2"), "another");
	getMock.mockImplementation(async (path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { data: { status: "ok", project: { id: "p", name: "Example", configRevision: "r2", config: { env: { EXISTING: "[REDACTED]" }, autoReview: true } } } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
	expect(putMock.mock.calls[0][1].body).toEqual({ displayName: "Example", baseRevision: "r2", config: { env: { EXISTING: "new", SECOND: "another" }, autoReview: true } });
});

it("blocks an older daemon before reading or saving its project environment", async () => {
	getMock.mockImplementation(async (path: string) => path === "/api/v1/projects"
		? { data: { projects: [] } }
		: { data: { status: "ok", project: { id: "p", name: "Example", config: { env: { SYNTHETIC: "violet-orchard-7341" } } } } });
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	client.setQueryData(["project", "p"], { id: "p", name: "Example", config: { env: { SYNTHETIC: "violet-orchard-7341" } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	expect(await screen.findByRole("alert")).toHaveTextContent("Update Orchestrator on this computer before editing its environment variables.");
	expect(screen.queryByLabelText("Value 1")).not.toBeInTheDocument();
	expect(screen.queryByText(/violet|orchard|7341/)).not.toBeInTheDocument();
	expect(getMock.mock.calls.every(([path]) => path === "/api/v1/projects")).toBe(true);
	expect(putMock).not.toHaveBeenCalled();
});

it("does not save or retain a cached pre-update value when support becomes available", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	client.setQueryData(["project", "p"], { id: "p", name: "Example", config: { env: { EXISTING: "violet-orchard-7341" } } });
	const onSaveState = vi.fn();
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" onSaveState={onSaveState} /></QueryClientProvider>, { wrapper: TooltipProvider });
	expect(await screen.findByLabelText("Value 1")).toHaveValue("");
	expect(screen.queryByText(/violet|orchard|7341/)).not.toBeInTheDocument();
	await new Promise((resolve) => setTimeout(resolve, 1000));
	expect(putMock).not.toHaveBeenCalled();
	expect(onSaveState).toHaveBeenLastCalledWith(expect.objectContaining({ phase: "idle", dirty: false }));
});

it("refuses to save if the host no longer reports support", async () => {
	let supported = true;
	getMock.mockImplementation(async (path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: supported } }
		: { data: { status: "ok", project: { id: "p", name: "Example", config: { env: { EXISTING: "[REDACTED]" } } } } });
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	supported = false;
	fireEvent.change(value, { target: { value: "replacement" } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	expect(await screen.findByRole("alert")).toHaveTextContent("Update Orchestrator on this computer before editing its environment variables.");
	expect(putMock).not.toHaveBeenCalled();
});

it("keeps the draft and reports a conflicting settings write", async () => {
	putMock.mockResolvedValue({ error: { code: "PROJECT_CONFIG_CHANGED", message: "conflict" } });
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	await userEvent.clear(value);
	await userEvent.type(value, "draft");
	fireEvent.submit(document.getElementById("project-settings-form")!);
	expect(await screen.findByRole("alert")).toHaveTextContent("Settings changed elsewhere. Reload settings before saving again.");
	expect(value).toHaveValue("draft");
	await new Promise((resolve) => setTimeout(resolve, 900));
	expect(putMock).toHaveBeenCalledTimes(1);
});

it("imports pasted .env entries into the draft, replacing matching names without saving early", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	await screen.findByLabelText("Value 1");
	await userEvent.click(screen.getByRole("button", { name: "Paste .env" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Paste .env" }), { target: { value: "# copied config\nexisting=replaced\nexport NEW_KEY=\"hello world\"\nURL=https://example.com/?a=b" } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	expect(screen.getByRole("alert")).toHaveTextContent("Add the pasted entries to the draft before saving");
	expect(putMock).not.toHaveBeenCalled();
	await userEvent.click(screen.getByRole("button", { name: "Add to draft" }));
	expect(putMock).not.toHaveBeenCalled();
	expect(screen.getByLabelText("Value 1")).toHaveValue("replaced");
	expect(screen.getByLabelText("Value 2")).toHaveAttribute("type", "password");
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
	expect(putMock.mock.calls[0][1].body.config.env).toEqual({ EXISTING: "replaced", NEW_KEY: "hello world", URL: "https://example.com/?a=b" });
});

it.each(["local", "cloud"])("saves a pasted quoted value spanning lines and the assignment after it to a %s project", async (boundary) => {
	cloudGet.mockReset().mockResolvedValue({ editable: true, variables: [] });
	cloudPut.mockReset().mockImplementation(async (_org: string, _project: string, variables: Record<string, string>) => ({
		editable: true, variables: Object.entries(variables).map(([name, value]) => ({ name, value })),
	}));
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}>{boundary === "local" ? <ProjectEnvironmentSettings projectId="p" /> : <CloudProjectEnvironmentSettings projectId="p" cloudOrgId="org" />}</QueryClientProvider>, { wrapper: TooltipProvider });
	await userEvent.click(await screen.findByRole("button", { name: "Paste .env" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Paste .env" }), { target: { value: "LABEL=\"first \t\r\n  second\" # note \"quoted\"  \r\nQUOTE='a\n#kept\nb'\nNEXT=ok" } });
	await userEvent.click(screen.getByRole("button", { name: "Add to draft" }));
	expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	fireEvent.submit(document.getElementById("project-settings-form")!);
	const pasted = { LABEL: "first \t\n  second", QUOTE: "a\n#kept\nb", NEXT: "ok" };
	if (boundary === "local") {
		await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
		expect(putMock.mock.calls[0][1].body.config.env).toEqual({ EXISTING: "[REDACTED]", ...pasted });
	} else {
		await waitFor(() => expect(cloudPut).toHaveBeenCalledWith("org", "p", pasted));
	}
});

it("rejects a pasted quoted value that never closes without partially changing the draft", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	await screen.findByLabelText("Value 1");
	await userEvent.click(screen.getByRole("button", { name: "Paste .env" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Paste .env" }), { target: { value: "NEW=good\nLABEL=\"first\nsecond\nNEXT=ok" } });
	await userEvent.click(screen.getByRole("button", { name: "Add to draft" }));
	expect(screen.getByRole("alert")).toHaveTextContent("Check line 2");
	expect(screen.queryByLabelText("Value 2")).not.toBeInTheDocument();
	expect(putMock).not.toHaveBeenCalled();
});

it("rejects a pasted reserved name without partially changing the draft", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	const onSaveState = vi.fn();
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" onSaveState={onSaveState} /></QueryClientProvider>, { wrapper: TooltipProvider });
	await screen.findByLabelText("Value 1");
	await userEvent.click(screen.getByRole("button", { name: "Paste .env" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Paste .env" }), { target: { value: "NEW=good\nAO_SESSION_ID=spoof" } });
	await userEvent.click(screen.getByRole("button", { name: "Add to draft" }));
	expect(screen.getByRole("alert")).toHaveTextContent("Check line 2");
	expect(screen.queryByLabelText("Value 2")).not.toBeInTheDocument();
	await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
	expect(screen.getByLabelText("Value 1")).toHaveValue("");
	expect(putMock).not.toHaveBeenCalled();
	expect(onSaveState).toHaveBeenLastCalledWith(expect.objectContaining({ phase: "idle", dirty: false }));
});

it("keeps a saved value on rename and only reveals newly typed replacements", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	const onSaveState = vi.fn();
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" onSaveState={onSaveState} /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	expect(value).toHaveValue("");
	expect(screen.getByRole("button", { name: "Show value" })).toBeDisabled();
	fireEvent.change(screen.getByLabelText("Name 1"), { target: { value: "RENAMED" } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
	expect(putMock.mock.calls[0][1].body.renameEnv).toEqual({ RENAMED: "EXISTING" });
	await waitFor(() => expect(onSaveState).toHaveBeenLastCalledWith(expect.objectContaining({ phase: "saved" })));
	fireEvent.change(screen.getByLabelText("Value 1"), { target: { value: "[REDACTED]" } });
	await userEvent.click(screen.getByRole("button", { name: "Show value" }));
	expect(screen.getByLabelText("Value 1")).toHaveAttribute("type", "text");
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(putMock).toHaveBeenCalledTimes(2));
	expect(putMock.mock.calls[1][1].body.replaceEnv).toEqual(["RENAMED"]);
});

it("keeps a newer replacement typed while the previous save is pending", async () => {
	let finish: (result: { data: object }) => void = () => undefined;
	putMock.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	fireEvent.change(value, { target: { value: "first draft" } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
	fireEvent.change(value, { target: { value: "later draft" } });
	await act(async () => finish({ data: {} }));
	expect(value).toHaveValue("later draft");
});

it("autosaves a valid draft without a save button", async () => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><ProjectEnvironmentSettings projectId="p" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	expect(screen.queryByRole("button", { name: "Save changes" })).not.toBeInTheDocument();
	await userEvent.clear(value);
	await userEvent.type(value, "auto");
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce(), { timeout: 3000 });
	expect(putMock.mock.calls[0][1].body.config.env).toEqual({ EXISTING: "auto" });
});

it("saves a Cloud project's variables to the control plane, never the local daemon", async () => {
	cloudGet.mockReset().mockResolvedValue({ editable: true, variables: [{ name: "API_KEY", value: "old" }] });
	cloudPut.mockReset().mockImplementation(async (_org: string, _project: string, variables: Record<string, string>) => ({
		editable: true, variables: Object.entries(variables).map(([name, value]) => ({ name, value })),
	}));
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><CloudProjectEnvironmentSettings projectId="p" cloudOrgId="org" /></QueryClientProvider>, { wrapper: TooltipProvider });
	const value = await screen.findByLabelText("Value 1");
	expect(screen.getByText(/Stored encrypted/)).toBeInTheDocument();
	await userEvent.clear(value);
	await userEvent.type(value, "new");
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(cloudPut).toHaveBeenCalledWith("org", "p", { API_KEY: "new" }));
	expect(getMock).not.toHaveBeenCalled();
	expect(putMock).not.toHaveBeenCalled();
});

it("shows a Cloud member who cannot change them only the variables' names", async () => {
	cloudGet.mockReset().mockResolvedValue({ editable: false, variables: [{ name: "API_KEY" }] });
	cloudPut.mockReset();
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><CloudProjectEnvironmentSettings projectId="p" cloudOrgId="org" /></QueryClientProvider>, { wrapper: TooltipProvider });
	expect(await screen.findByText("API_KEY")).toBeInTheDocument();
	expect(screen.getByText(/Only organization owners and admins/)).toBeInTheDocument();
	expect(screen.queryByRole("button", { name: "Add variable" })).not.toBeInTheDocument();
	expect(screen.queryByLabelText("Value 1")).not.toBeInTheDocument();
	fireEvent.submit(document.getElementById("project-settings-form")!);
	expect(cloudPut).not.toHaveBeenCalled();
});

it("says every session in a Cloud project, and anyone using it, can read the values", async () => {
	cloudGet.mockReset().mockResolvedValue({ editable: false, variables: [{ name: "API_KEY" }] });
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><CloudProjectEnvironmentSettings projectId="p" cloudOrgId="org" /></QueryClientProvider>, { wrapper: TooltipProvider });
	expect(await screen.findByText(/The orchestrator and every worker in this project receive these values/)).toHaveTextContent("Anyone using them can read the values. Don't use them for coding-agent logins.");
	// Members see names only here; that is not where the values are kept from them.
	expect(screen.getByText(/can see or change their values here/)).toBeInTheDocument();
});

it("shows the control plane's message when it refuses a reserved name", async () => {
	cloudGet.mockReset().mockResolvedValue({ editable: true, variables: [] });
	cloudPut.mockReset().mockRejectedValue(new CloudCpError("ANTHROPIC_API_KEY is reserved: sign the agent in instead of setting its key.", { status: 422, code: "validation_error" }));
	const onSaveState = vi.fn();
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	render(<QueryClientProvider client={client}><CloudProjectEnvironmentSettings projectId="p" cloudOrgId="org" onSaveState={onSaveState} /></QueryClientProvider>, { wrapper: TooltipProvider });
	await userEvent.click(await screen.findByRole("button", { name: "Paste .env" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Paste .env" }), { target: { value: "anthropic_api_key=sk-test" } });
	await userEvent.click(screen.getByRole("button", { name: "Add to draft" }));
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(cloudPut).toHaveBeenCalledWith("org", "p", { anthropic_api_key: "sk-test" }));
	expect(await screen.findByRole("alert")).toHaveTextContent("ANTHROPIC_API_KEY is reserved: sign the agent in instead of setting its key.");
	expect(onSaveState).toHaveBeenLastCalledWith(expect.objectContaining({ phase: "failed", error: "ANTHROPIC_API_KEY is reserved: sign the agent in instead of setting its key." }));
	// The refused draft is kept, and not sent again until it changes.
	await new Promise((resolve) => setTimeout(resolve, 900));
	expect(cloudPut).toHaveBeenCalledTimes(1);
	expect(screen.getByLabelText("Name 1")).toHaveValue("anthropic_api_key");
});
