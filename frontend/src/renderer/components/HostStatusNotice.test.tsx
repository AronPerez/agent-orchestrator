import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { HostStatusNotice } from "./HostStatusNotice";
import { TooltipProvider } from "./ui/tooltip";

const host = (status: RemoteHost["status"], failureReason?: RemoteHost["failureReason"]): RemoteHost => ({ hostId: "box-a", label: "M4 Mini", url: "http://m4:3011", status, failureReason });

function notice(props: Partial<Parameters<typeof HostStatusNotice>[0]>) {
	return render(
		<TooltipProvider>
			<HostStatusNotice label="M4 Mini" kind="offline" unsupportedText="M4 Mini is too old." failedText="Could not read M4 Mini." {...props} />
		</TooltipProvider>,
	);
}

describe("HostStatusNotice", () => {
	it("says an older host lacks the feature, in the caller's words, with no host name prefix", () => {
		notice({ kind: "unsupported", saved: host("connected") });
		expect(screen.getByRole("status")).toHaveTextContent("M4 Mini is too old.");
		expect(screen.queryByTestId("host-offline")).not.toBeInTheDocument();
	});

	it("says a connected host's read failed", () => {
		notice({ kind: "other", saved: host("connected") });
		expect(screen.getByRole("alert")).toHaveTextContent("Could not read M4 Mini.");
	});

	it.each([
		["offline", host("offline")],
		["unauthorized", host("offline", "unauthorized")],
		["still connecting", host("connecting")],
		["not saved at all", undefined],
	] as const)("shows the shared host status when it is %s, naming the host", (_name, saved) => {
		notice({ kind: "offline", saved, updatedAt: Date.now() - 60_000 });
		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(screen.getByText("M4 Mini")).toBeInTheDocument();
	});

	it("shows the host as away, not as an older build, once a host that once answered 'older build' is offline", () => {
		notice({ kind: "unsupported", saved: host("offline", "unauthorized") });
		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(screen.queryByText("M4 Mini is too old.")).not.toBeInTheDocument();
	});

	it("shows the shared host status for an unreadable host that is not connected", () => {
		notice({ kind: "other", saved: host("offline") });
		expect(screen.getByTestId("host-offline")).toBeInTheDocument();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});
});
