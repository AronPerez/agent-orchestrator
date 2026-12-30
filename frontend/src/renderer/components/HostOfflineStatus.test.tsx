import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import "../i18n";
import { HostAwayBanner, HostOfflineStatus } from "./HostOfflineStatus";
import { noteRemoteHostAnswered } from "../lib/remote-chat-cache";
import { RETRY_FEEDBACK_MS } from "../lib/remote-host-offline";
import { ShellProvider, type ShellContextValue } from "../lib/shell-context";
import { TooltipProvider } from "./ui/tooltip";
import { useUiStore } from "../stores/ui-store";
import type { RemoteHost } from "../hooks/useRemoteHosts";

const dead: RemoteHost = { hostId: "h_dead", label: "Spare workstation", url: "https://dead.example.test", status: "offline", unreachable: true };

function renderStatus(host: RemoteHost, retryRemoteHosts?: () => Promise<void> | void) {
	const shell = { retryRemoteHosts } as unknown as ShellContextValue;
	const ui = (next: RemoteHost) => <ShellProvider value={shell}><TooltipProvider><HostOfflineStatus host={next} label={next.label} /></TooltipProvider></ShellProvider>;
	const view = render(ui(host));
	return { rerenderHost: (next: RemoteHost) => view.rerender(ui(next)) };
}

afterEach(() => { vi.useRealTimers(); });

it("shows Connecting… for a Retry that fails at once, then says why", async () => {
	vi.useFakeTimers();
	const retry = vi.fn(async () => undefined);
	renderStatus(dead, retry);
	expect(screen.queryByTestId("host-offline-reason")).toBeNull();
	const button = screen.getByRole("button", { name: "Retry Spare workstation" });
	button.focus();
	await act(async () => { fireEvent.click(button); });
	expect(retry).toHaveBeenCalledOnce();
	expect(screen.getByRole("button", { name: /Connecting/ })).toBe(button);
	expect(button).toHaveFocus();
	expect(button).toHaveAttribute("aria-busy", "true");
	expect(button).toHaveAttribute("aria-disabled", "true");
	fireEvent.click(button);
	expect(retry).toHaveBeenCalledOnce();
	await act(async () => { await vi.advanceTimersByTimeAsync(RETRY_FEEDBACK_MS); });
	expect(screen.getByRole("button", { name: "Retry Spare workstation" })).toBe(button);
	expect(button).toHaveFocus();
	expect(button).toBeEnabled();
	expect(screen.getByTestId("host-offline-reason")).toHaveTextContent("It may be asleep or off the network.");
	await act(async () => { fireEvent.click(button); });
	expect(retry).toHaveBeenCalledTimes(2);
});

it("keeps focus and blocks activation when the host starts connecting", () => {
	const retry = vi.fn();
	const { rerenderHost } = renderStatus(dead, retry);
	const button = screen.getByRole("button", { name: "Retry Spare workstation" });
	button.focus();
	rerenderHost({ ...dead, status: "connecting" });
	expect(screen.getByRole("button", { name: /Connecting/ })).toBe(button);
	expect(button).toHaveFocus();
	expect(button).toHaveAttribute("aria-disabled", "true");
	fireEvent.click(button);
	expect(retry).not.toHaveBeenCalled();
});

it("keeps Retry unavailable when no callback exists", () => {
	renderStatus(dead);
	expect(screen.getByRole("button", { name: "Retry Spare workstation" })).toBeDisabled();
});

it("offers the host settings action when pairing is unauthorized", () => {
	const open = vi.spyOn(useUiStore.getState(), "openGlobalSettings").mockImplementation(() => {});
	renderStatus({ ...dead, failureReason: "unauthorized" });
	fireEvent.click(screen.getByRole("button", { name: "Pair again" }));
	expect(open).toHaveBeenCalledWith("remoteHosts", { preserveProject: true });
	open.mockRestore();
});

it("recovers when the retry itself throws, and drops the reason once the host connects", async () => {
	vi.useFakeTimers();
	const { rerenderHost } = renderStatus(dead, vi.fn(() => { throw new Error("boom"); }));
	await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Retry Spare workstation" })); });
	await act(async () => { await vi.advanceTimersByTimeAsync(RETRY_FEEDBACK_MS); });
	expect(screen.getByRole("button", { name: "Retry Spare workstation" })).toBeEnabled();
	expect(screen.getByTestId("host-offline-reason")).toBeVisible();
	rerenderHost({ ...dead, status: "connected", unreachable: undefined });
	rerenderHost(dead);
	expect(screen.queryByTestId("host-offline-reason")).toBeNull();
});

it("gives the same reason the sidebar does, for every failure", async () => {
	const { offlineReason } = await import("../lib/remote-host-offline");
	const t = ((key: string) => key) as never;
	expect(offlineReason({ ...dead, failureReason: "unauthorized" }, t)).toBe("remote.hostUnauthorized");
	expect(offlineReason({ ...dead, unreachable: undefined, failureReason: "incompatible" }, t)).toBe("remote.hostIncompatible");
	expect(offlineReason(dead, t)).toBe("remote.notAnswering");
	expect(offlineReason({ ...dead, unreachable: undefined, error: "disk full" }, t)).toBe("disk full");
	expect(offlineReason(undefined, t)).toBe("remote.hostOffline");
});

it.each<[string, Partial<RemoteHost>, string, string | undefined]>([
	["the first connection", { unreachable: true }, "Connecting to Spare workstation…", undefined],
	["a dropped connection still being retried", { unreachable: true, wasConnected: true }, "Reconnecting to Spare workstation…", undefined],
	["checks that kept failing", { unreachable: true, wasConnected: true, cantReach: true }, "Can't reach Spare workstation", "It may be asleep or off the network. Orchestrator is still trying."],
	["a rejected credential", { failureReason: "unauthorized" }, "Access rejected", "Pair again with a new pairing code from the host."],
	["an incompatible version", { failureReason: "incompatible" }, "Update Orchestrator", "Orchestrator versions are incompatible."],
	["a failed request to a host that still counts as connected", { status: "connected" }, "Not connected", undefined],
	["a local daemon that is not ready", { localNotReady: true }, "Waiting for Orchestrator on this computer…", undefined],
])("names %s", (_name, change, title, reason) => {
	renderStatus({ ...dead, unreachable: undefined, ...change }, vi.fn());
	const status = screen.getByTestId("host-offline");
	expect(status).toHaveTextContent(title);
	if (reason) expect(screen.getByTestId("host-offline-reason")).toHaveTextContent(reason);
	else expect(screen.queryByTestId("host-offline-reason")).toBeNull();
	if (change.failureReason !== "unauthorized") expect(status).not.toHaveTextContent(/password/i);
	expect(screen.getByRole("button", { name: change.failureReason === "unauthorized" ? "Pair again" : "Retry Spare workstation" })).toBeEnabled();
});

it("reads as reconnecting, not offline, while a connected host misses its checks", () => {
	renderStatus({ ...dead, status: "connected", unreachable: undefined, missedCheck: "silent" }, vi.fn());
	expect(screen.getByTestId("host-offline")).toHaveTextContent("Reconnecting to Spare workstation…");
	expect(screen.getByTestId("host-offline")).not.toHaveTextContent("Offline");
});

it("dates the away banner by the host's last answer, not by a later local write to its lists", () => {
	noteRemoteHostAnswered("h_dead", Date.now() - 12 * 60_000);
	const client = new QueryClient();
	client.setQueryData(["remote-workspaces", "h_dead", "sessions"], []);
	const shell = { remoteHosts: [dead], remoteHostsSettled: true } as unknown as ShellContextValue;
	render(<QueryClientProvider client={client}><ShellProvider value={shell}><TooltipProvider><HostAwayBanner hostId="h_dead" /></TooltipProvider></ShellProvider></QueryClientProvider>);
	expect(screen.getByTestId("host-offline")).toHaveTextContent("Updated 12m ago");
});
