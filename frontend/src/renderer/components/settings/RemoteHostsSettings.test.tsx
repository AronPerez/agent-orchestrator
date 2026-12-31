import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useUiStore } from "../../stores/ui-store";
import { useHostUpdateStore } from "../../hooks/useHostUpdates";
import type { RemoteHost } from "../../hooks/useRemoteHosts";
import type { SavedElsewhere } from "../../../main/remote-request";

const saved = vi.hoisted(() => ({ entries: [] as Array<{ hostId: string; label: string; url: string }> }));
const account = vi.hoisted(() => ({ status: "unauthenticated" as "authenticated" | "unauthenticated" | "loading", cloud: "https://cloud.example" }));
const cloud = vi.hoisted(() => ({ saveAccountRemoteHost: vi.fn(), deleteAccountRemoteHost: vi.fn() }));
const remotes = vi.hoisted(() => ({
	list: vi.fn(async () => saved.entries),
	add: vi.fn(async ({ label, url }: { label: string; url: string }) => {
		saved.entries = [{ hostId: "box-a", label, url }];
		return "online" as "online" | "incompatible" | SavedElsewhere;
	}),
	connect: vi.fn(async (url: string) => ({ hostId: "box-a", label: "Box A", url, base: "http://127.0.0.1:4000" })),
	disconnect: vi.fn(async () => undefined),
	remove: vi.fn(async () => undefined),
	issueAccountToken: vi.fn(async () => "account-token"),
	checkHostUpdate: vi.fn(async (_url: string) => "0.15.3"),
	startHostUpdate: vi.fn(async (_url: string, _version?: string) => ({ version: "0.14.10", supported: true, method: "app" as const, state: "updating" as const })),
	rename: vi.fn(async (url: string, label: string) => {
		saved.entries = saved.entries.map((host) => host.url === url ? { ...host, label } : host);
		return true;
	}),
	linkAccountHost: vi.fn(async () => undefined),
	update: vi.fn(async (_oldUrl: string, changes: { label?: string; url?: string }) => {
		saved.entries = saved.entries.map((host) => ({ ...host, label: changes.label ?? host.label, url: changes.url ?? host.url }));
		return "online" as const;
	}),
}));
vi.mock("../../lib/bridge", () => ({ aoBridge: { remotes } }));
vi.mock("../../lib/cloud-session", () => ({ useCloudSession: () => ({ status: account.status, signIn: vi.fn() }) }));
vi.mock("../../lib/account-remote-hosts", () => cloud);
vi.mock("../../hooks/useSettings", () => ({ useSettings: () => ({ settings: { cloudControlPlaneUrl: account.cloud } }) }));
vi.mock("../../hooks/useCloudLocalAuth", () => ({ useCloudLocalAuth: () => ({ available: false }) }));
const localUpdate = vi.hoisted(() => ({ status: { state: "idle" } as { state: string; version?: string } }));
vi.mock("../../hooks/useUpdateStatus", () => ({ useUpdateStatus: () => localUpdate.status }));
// What the app shell knows about each saved host right now; absent outside the shell.
const shell = vi.hoisted(() => ({ value: undefined as undefined | { remoteHosts: RemoteHost[]; retryRemoteHosts?: () => void } }));
vi.mock("../../lib/shell-context", async (original) => ({ ...(await original<typeof import("../../lib/shell-context")>()), useShellMaybe: () => shell.value }));

import { RemoteHostsSettings } from "./RemoteHostsSettings";

const renderSettings = () => render(<QueryClientProvider client={new QueryClient()}><RemoteHostsSettings /></QueryClientProvider>);

beforeEach(() => {
	account.status = "unauthenticated";
	useUiStore.setState({ developerMode: false, remoteHosts: false });
});

afterEach(() => {
	account.status = "unauthenticated";
	account.cloud = "https://cloud.example";
	saved.entries = [];
	shell.value = undefined;
	useUiStore.setState({ remoteHosts: false });
	remotes.connect.mockClear();
	remotes.list.mockClear();
	remotes.add.mockClear();
	remotes.update.mockClear();
	remotes.remove.mockClear();
	remotes.issueAccountToken.mockClear();
	cloud.saveAccountRemoteHost.mockClear();
	cloud.deleteAccountRemoteHost.mockClear();
	remotes.checkHostUpdate.mockClear();
	remotes.startHostUpdate.mockClear();
});

it.each(["unauthenticated", "loading"] as const)("exposes local hosts and the toggle with Developer mode off and Cloud %s", async (status) => {
	account.status = status;
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	renderSettings();
	expect(await screen.findByRole("button", { name: "Edit Box A" })).toBeVisible();
	expect(screen.queryByRole("button", { name: "Sign in to AO Cloud" })).toBeNull();
	const toggle = screen.getByRole("switch", { name: "Connect to remote hosts" });
	fireEvent.click(toggle);
	expect(toggle).toHaveAttribute("aria-checked", "true");
	fireEvent.click(toggle);
	expect(toggle).toHaveAttribute("aria-checked", "false");
	expect(screen.getByRole("textbox", { name: "Name" })).toBeEnabled();
});

it("ignores a signed-in host list that arrives after sign-out", async () => {
	account.status = "authenticated";
	let finish!: (hosts: typeof saved.entries) => void;
	remotes.list.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
	const view = renderSettings();
	account.status = "unauthenticated";
	view.rerender(<QueryClientProvider client={new QueryClient()}><RemoteHostsSettings /></QueryClientProvider>);
	await screen.findByText("No hosts yet. Add one below.");
	await act(async () => finish([{ hostId: "cloud-box", label: "Account host", url: "https://cloud-box.example" }]));
	expect(screen.queryByText("Account host")).not.toBeInTheDocument();
});

it("does not connect a newly paired host after Remote hosts is turned off", async () => {
	useUiStore.setState({ remoteHosts: true });
	let finishAdd: ((health: "online") => void) | undefined;
	remotes.add.mockImplementationOnce(() => new Promise((resolve) => { finishAdd = resolve; }));
	renderSettings();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	const submit = screen.getByRole("button", { name: "Add host" });
	fireEvent.click(submit);
	expect(submit).toBeDisabled();
	act(() => useUiStore.setState({ remoteHosts: false }));
	await act(async () => finishAdd?.("online"));
	await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue(""));
	expect(remotes.connect).not.toHaveBeenCalled();
});

it("pairs a host and shows it in the saved-host list", async () => {
	renderSettings();
	expect(screen.getByRole("switch", { name: "Connect to remote hosts" })).toHaveAttribute("aria-checked", "false");
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(screen.getByText("Box A")).toBeVisible());
	expect(screen.getByRole("switch", { name: "Connect to remote hosts" })).toHaveAttribute("aria-checked", "true");
	expect(remotes.add).toHaveBeenCalledWith({ label: "Box A", url: "http://box-a:3001", password: "secret123" });
	expect(screen.getByLabelText("Pairing code or password")).toHaveAttribute("type", "password");
});

it.each([false, true])("confirms an address replacement before saving or removing a legacy host (repair=%s)", async (repair) => {
	const known = { hostId: "box-a", label: "Known Box", url: "http://old-box:3001" };
	const legacy = { hostId: "", label: "Legacy Box", url: "http://legacy-box:3001" };
	saved.entries = repair ? [known, legacy] : [known];
	const input = { label: repair ? legacy.label : "Box A", url: "http://new-box:3001", password: "secret123" };
	const elsewhere = { savedElsewhere: { label: known.label, url: known.url, lent: true } };
	remotes.add.mockResolvedValueOnce(elsewhere).mockResolvedValueOnce(elsewhere);
	renderSettings();
	await screen.findByRole("button", { name: "Edit Known Box" });
	if (repair) fireEvent.click(screen.getByRole("button", { name: "Edit Legacy Box" }));
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: input.label } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: input.url } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: input.password } });
	fireEvent.click(screen.getByRole("button", { name: repair ? "Save host" : "Add host" }));
	expect(await screen.findByRole("dialog")).toHaveTextContent("Replace the address of Known Box?");
	expect(screen.getByRole("dialog")).toHaveTextContent(known.url);
	expect(screen.getByRole("dialog")).toHaveTextContent(input.url);
	expect(screen.getByRole("dialog")).toHaveTextContent("browser and screen");
	expect(remotes.remove).not.toHaveBeenCalled();
	expect(useUiStore.getState().remoteHosts).toBe(false);
	expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus();
	fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
	expect(screen.getByRole("textbox", { name: "Address" })).toHaveValue(input.url);
	expect(screen.getByLabelText("Pairing code or password")).toHaveValue(input.password);
	fireEvent.click(screen.getByRole("button", { name: repair ? "Save host" : "Add host" }));
	fireEvent.click(await screen.findByRole("button", { name: "Replace" }));
	await waitFor(() => expect(remotes.add).toHaveBeenLastCalledWith(input, known.url));
	await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue(""));
	if (repair) expect(remotes.remove).toHaveBeenCalledWith(legacy.url);
	else expect(remotes.remove).not.toHaveBeenCalled();
	expect(useUiStore.getState().remoteHosts).toBe(true);
});

it("explains an incompatible host without adding it", async () => {
	remotes.add.mockResolvedValueOnce("incompatible");
	renderSettings();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("Update Orchestrator"));
	expect(saved.entries).toEqual([]);
});

it("explains how to re-pair a saved host without an identity", async () => {
	saved.entries = [{ hostId: "", label: "Old Box", url: "http://old-box:3001" }];
	renderSettings();
	await screen.findByText(/Old Box/);
	expect(screen.getByText(/edit this host and enter its connection password/i)).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Edit Old Box" }));
	expect(screen.getByLabelText("Pairing code or password")).toBeRequired();
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "new-secret" } });
	fireEvent.click(screen.getByRole("button", { name: "Save host" }));
	await waitFor(() => expect(remotes.add).toHaveBeenCalledWith({
		label: "Old Box",
		url: "http://old-box:3001",
		password: "new-secret",
	}));
	expect(remotes.update).not.toHaveBeenCalled();
});

it("edits a saved host without reading or replacing its password", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	renderSettings();
	await screen.findByRole("button", { name: "Edit Box A" });
	fireEvent.click(screen.getByRole("button", { name: "Edit Box A" }));
	expect(screen.getByLabelText("Pairing code or password")).toHaveValue("");
	expect(screen.getByLabelText("Pairing code or password")).not.toBeRequired();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Office" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://office:3011" } });
	fireEvent.click(screen.getByRole("button", { name: "Save host" }));
	await waitFor(() => expect(remotes.update).toHaveBeenCalledWith("http://box-a:3001", {
		label: "Office",
		url: "http://office:3011",
	}));
	expect(await screen.findByText("Office")).toBeVisible();
	expect(cloud.saveAccountRemoteHost).not.toHaveBeenCalled();
});

it("renames an offline host through the account, and checks a host the account does not list", async () => {
	account.status = "authenticated";
	account.cloud = "https://cp.example.test";
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	renderSettings();
	const renameTo = async (from: string, to: string) => {
		fireEvent.click(await screen.findByRole("button", { name: `Edit ${from}` }));
		fireEvent.change(screen.getByLabelText("Pairing code or password").closest("form")!.querySelector("input[aria-label=Name]")!, { target: { value: to } });
		fireEvent.click(screen.getByRole("button", { name: "Save host" }));
	};
	await renameTo("Box A", "Office");
	expect(await screen.findByRole("button", { name: "Edit Office" })).toBeVisible();
	expect(remotes.update).not.toHaveBeenCalled();
	remotes.rename.mockResolvedValueOnce(false);
	await renameTo("Office", "Lab");
	await waitFor(() => expect(remotes.update).toHaveBeenCalledWith("http://box-a:3001", { label: "Lab", url: "http://box-a:3001" }));
});

it("requires confirmation before forgetting a host", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	remotes.remove.mockImplementationOnce(async () => { saved.entries = []; });
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Remove Box A" }));
	expect(remotes.remove).not.toHaveBeenCalled();
	expect(screen.getByText(/Sessions keep running on that host/i)).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Remove" }));
	await waitFor(() => expect(remotes.remove).toHaveBeenCalledWith("http://box-a:3001"));
	expect(await screen.findByText("No hosts yet. Add one below.")).toBeVisible();
	expect(cloud.deleteAccountRemoteHost).not.toHaveBeenCalled();
});

it("keeps an account host in the directory when this computer refuses to forget it", async () => {
	account.status = "authenticated";
	saved.entries = [{ hostId: "cloud-box", label: "Account host", url: "https://cloud-box.example" }];
	remotes.remove.mockImplementationOnce(async () => { throw new Error("That machine links to this computer to sync decisions, so it was not removed."); });
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Remove Account host" }));
	fireEvent.click(screen.getByRole("button", { name: "Remove" }));
	expect(await screen.findByText(/links to this computer to sync decisions/)).toBeVisible();
	expect(cloud.deleteAccountRemoteHost).not.toHaveBeenCalled();

	remotes.remove.mockImplementationOnce(async () => { saved.entries = []; });
	fireEvent.click(screen.getByRole("button", { name: "Remove" }));
	await waitFor(() => expect(cloud.deleteAccountRemoteHost).toHaveBeenCalledWith("https://cloud.example", "cloud-box"));
	expect(remotes.remove.mock.invocationCallOrder[1]).toBeLessThan(cloud.deleteAccountRemoteHost.mock.invocationCallOrder[0]);
});

it("shows each saved host's version with its update button and the auto-update switch", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://box-a:3001": { view: { version: "0.14.10", supported: true, state: "idle" } } } });
	useUiStore.setState({ autoUpdateRemoteHosts: false });
	renderSettings();
	await waitFor(() => expect(screen.getByText("Box A")).toBeVisible());
	expect(screen.getByText("· v0.14.10 →", { exact: false })).toBeVisible();
	expect(screen.getByText("v0.15.0")).toBeVisible();
	expect(screen.getByRole("button", { name: "Update Box A" })).toBeVisible();
	const autoUpdate = screen.getByRole("switch", { name: "Auto update remote hosts" });
	expect(autoUpdate).toHaveAttribute("aria-checked", "false");
	fireEvent.click(autoUpdate);
	expect(useUiStore.getState().autoUpdateRemoteHosts).toBe(true);
	expect(localStorage.getItem("ao.autoUpdateRemoteHosts")).toBe("true");
	useHostUpdateStore.setState({ byUrl: {} });
});

it("asks a computer running the desktop app which version it installs, then confirms that version", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	renderSettings();
	expect(await screen.findByText("· v0.14.10 · this computer v0.15.4", { exact: false })).toBeVisible();
	expect(screen.queryByText("v0.15.4")).toBeNull();
	fireEvent.click(screen.getByRole("button", { name: "Update Studio Mac" }));
	expect(remotes.checkHostUpdate).toHaveBeenCalledWith("http://studio:3011");
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	expect(remotes.startHostUpdate).not.toHaveBeenCalled();
	expect(screen.getByText("The app closes and relaunches on that computer. Its agents keep running.")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Update" }));
	await waitFor(() => expect(remotes.startHostUpdate).toHaveBeenCalledWith("http://studio:3011", "0.15.3"));
	useHostUpdateStore.setState({ byUrl: {} });
});

it("shows why a computer running the desktop app named no version, and asks again on Retry", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	remotes.checkHostUpdate.mockRejectedValueOnce(new Error("Error invoking remote method 'remotes:checkHostUpdate': Error: No newer version is available for that computer."));
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Update Studio Mac" }));
	expect((await screen.findByRole("alert")).textContent).toBe("No newer version is available for that computer.");
	expect(screen.queryByText(/Update Orchestrator on Studio Mac to/)).toBeNull();
	expect(remotes.startHostUpdate).not.toHaveBeenCalled();
	fireEvent.click(screen.getByRole("button", { name: "Update Studio Mac" }));
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	expect(remotes.checkHostUpdate).toHaveBeenCalledTimes(2);
	useHostUpdateStore.setState({ byUrl: {} });
});

it("asks one computer at a time, so an answer cannot change an open confirmation", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }, { hostId: "office", label: "Office Mac", url: "http://office:3011" }];
	const app = { version: "0.14.10", supported: true, method: "app" as const, state: "idle" as const };
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: app }, "http://office:3011": { view: app } } });
	let answerStudio: (version: string) => void = () => {};
	remotes.checkHostUpdate.mockImplementationOnce(() => new Promise<string>((resolve) => { answerStudio = resolve; }));
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Update Studio Mac" }));
	const office = screen.getByRole("button", { name: "Update Office Mac" });
	expect(office).toBeDisabled();
	fireEvent.click(office);
	expect(remotes.checkHostUpdate).toHaveBeenCalledTimes(1);
	await act(async () => answerStudio("0.15.3"));
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	useHostUpdateStore.setState({ byUrl: {} });
});

it("labels the comparison with the version this computer runs, not one it has only downloaded", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	localUpdate.status = { state: "downloaded", version: "0.15.1" };
	renderSettings();
	expect(await screen.findByText("· v0.14.10 · this computer v0.15.0", { exact: false })).toBeVisible();
	expect(screen.queryByText(/0\.15\.1/)).toBeNull();
	localUpdate.status = { state: "idle" };
	useHostUpdateStore.setState({ byUrl: {} });
});

it("names the newer release this computer has downloaded as a self-hosted host's target", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://box-a:3001": { view: { version: "0.14.10", supported: true, method: "service", state: "idle" } } } });
	localUpdate.status = { state: "downloaded", version: "0.15.1" };
	renderSettings();
	expect(await screen.findByText("v0.15.1")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Update Box A" }));
	await waitFor(() => expect(remotes.startHostUpdate).toHaveBeenCalledWith("http://box-a:3001"));
	expect(remotes.checkHostUpdate).not.toHaveBeenCalled();
	localUpdate.status = { state: "idle" };
	useHostUpdateStore.setState({ byUrl: {} });
});

it("opens a saved host's connectors, in Developer mode only", async () => {
	useUiStore.setState({ developerMode: false, remoteHosts: true, settingsModal: null });
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	const view = renderSettings();
	await screen.findByText("Box A");
	expect(screen.queryByRole("button", { name: "Connectors on Box A" })).not.toBeInTheDocument();
	view.unmount();

	useUiStore.setState({ developerMode: true });
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Connectors on Box A" }));
	expect(useUiStore.getState().settingsModal).toMatchObject({ scope: "global", section: "connectors", hostId: "box-a" });
	useUiStore.setState({ settingsModal: null, developerMode: false });
});

const live = (hostId: string, status: RemoteHost["status"], failureReason?: RemoteHost["failureReason"]): RemoteHost =>
	({ hostId, label: hostId, url: `http://${hostId}:3001`, status, ...(failureReason ? { failureReason } : {}) });

it("says each saved host's state at the end of its row, with the one thing to do about it", async () => {
	useUiStore.setState({ remoteHosts: true });
	saved.entries = [
		{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" },
		{ hostId: "box-b", label: "Box B", url: "http://box-b:3001" },
		{ hostId: "box-c", label: "Box C", url: "http://box-c:3001" },
	];
	const retryRemoteHosts = vi.fn();
	shell.value = { remoteHosts: [live("box-a", "connected"), live("box-b", "offline"), live("box-c", "offline", "unauthorized")], retryRemoteHosts };
	renderSettings();

	expect(await screen.findByText("Connected")).toBeVisible();
	// A healthy host offers nothing to do.
	expect(screen.queryByRole("button", { name: "Retry Box A" })).not.toBeInTheDocument();
	expect(screen.getByText("Offline")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Retry Box B" }));
	expect(retryRemoteHosts).toHaveBeenCalledTimes(1);

	// A host that rejected this computer is not helped by a retry: it needs a new pairing code.
	expect(screen.getByText("Access rejected")).toBeVisible();
	expect(screen.queryByRole("button", { name: "Retry Box C" })).not.toBeInTheDocument();
	fireEvent.click(screen.getByRole("button", { name: "Pair Box C again" }));
	expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Box C");
	expect(screen.getByLabelText("Pairing code or password")).toHaveFocus();
});

it("says a host is connecting, or runs a version this computer cannot talk to", async () => {
	useUiStore.setState({ remoteHosts: true });
	saved.entries = [
		{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" },
		{ hostId: "box-b", label: "Box B", url: "http://box-b:3001" },
	];
	shell.value = { remoteHosts: [live("box-a", "connecting"), live("box-b", "offline", "incompatible")] };
	renderSettings();

	expect(await screen.findByText("Connecting")).toBeVisible();
	expect(screen.getByText("Incompatible version")).toBeVisible();
	// Neither a retry nor a new pairing code fixes a version mismatch.
	expect(screen.queryByRole("button", { name: /^(Retry|Pair) Box/ })).not.toBeInTheDocument();
});

it("says no state while remote hosts are off, or for a host with no live record", async () => {
	saved.entries = [
		{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" },
		{ hostId: "box-b", label: "Box B", url: "http://box-b:3001" },
	];
	shell.value = { remoteHosts: [live("box-a", "connected")] };
	// Off: nothing is connecting, so even a remembered state is not shown.
	useUiStore.setState({ remoteHosts: false });
	const view = renderSettings();
	await screen.findByText("Box A");
	expect(screen.queryByText("Connected")).not.toBeInTheDocument();
	view.unmount();

	useUiStore.setState({ remoteHosts: true });
	renderSettings();
	expect(await screen.findAllByText("Connected")).toHaveLength(1);
	expect(screen.queryByText("Offline")).not.toBeInTheDocument();
});
