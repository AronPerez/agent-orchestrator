import { act, fireEvent, render as rtlRender, screen } from "@testing-library/react";
import type { ReactElement } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useUiStore } from "../stores/ui-store";
import { TitlebarNav } from "./TitlebarNav";
import { TooltipProvider } from "./ui/tooltip";

function render(ui: ReactElement) {
	return rtlRender(<TooltipProvider>{ui}</TooltipProvider>);
}

const { history, router, canGoBack } = vi.hoisted(() => {
	const history = {
		back: vi.fn(),
		forward: vi.fn(),
		location: { state: { __TSR_index: 0 } },
		subscribe: vi.fn((_listener: (event: {
			location: { state: { __TSR_index: number } };
			action: { type: string };
		}) => void) => () => undefined),
	};
	return { history, router: { history }, canGoBack: vi.fn(() => false) };
});

vi.mock("@tanstack/react-router", () => ({
	useCanGoBack: canGoBack,
	useRouter: () => router,
}));

vi.mock("../lib/platform", () => ({
	isLinuxPlatform: () => false,
	isMacPlatform: () => true,
}));

describe("TitlebarNav", () => {
	beforeEach(() => {
		vi.clearAllMocks();
		history.location.state.__TSR_index = 0;
		canGoBack.mockReturnValue(false);
		useUiStore.setState({ isSidebarOpen: true, developerMode: false, leftSidebarV2: false });
	});

	it.each([
		{ open: true, fullscreen: false },
		{ open: false, fullscreen: false },
		{ open: true, fullscreen: true },
		{ open: false, fullscreen: true },
	])("keeps both arrows visible with sidebar open=$open, fullscreen=$fullscreen", ({ open, fullscreen }) => {
		useUiStore.setState({ isSidebarOpen: open });
		const { container } = render(<TitlebarNav isFullScreen={fullscreen} />);
		const nav = container.querySelector('[data-slot="titlebar-nav"]');
		expect(nav).toBeVisible();
		expect(nav).toHaveClass("top-0", fullscreen ? "left-titlebar-cluster-left-fullscreen" : "left-titlebar-cluster-left");
		expect(nav).toHaveClass("h-traffic-light-clearance");
		expect(nav?.querySelector('[data-slot="titlebar-brand"], [data-sidebar-brand], img')).toBeNull();
		for (const name of ["Go back", "Go forward"]) {
			const button = screen.getByRole("button", { name });
			expect(button).toBeVisible();
			expect(button).toBeDisabled();
			expect(button).toHaveAttribute("aria-disabled", "true");
			expect(button.closest('[inert], [aria-hidden="true"]')).toBeNull();
			fireEvent.click(button);
		}
		expect(history.back).not.toHaveBeenCalled();
		expect(history.forward).not.toHaveBeenCalled();
	});

	it("keeps the same history controls mounted while toggling the sidebar", () => {
		render(<TitlebarNav />);
		const back = screen.getByRole("button", { name: "Go back" });
		const forward = screen.getByRole("button", { name: "Go forward" });
		fireEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
		expect(useUiStore.getState().isSidebarOpen).toBe(false);
		expect(screen.getByRole("button", { name: "Go back" })).toBe(back);
		expect(screen.getByRole("button", { name: "Go forward" })).toBe(forward);
		fireEvent.click(screen.getByRole("button", { name: "Expand sidebar" }));
		expect(useUiStore.getState().isSidebarOpen).toBe(true);
		expect(back).toBeVisible();
		expect(forward).toBeVisible();
	});

	it("places Left sidebar v2's toggle from the sidebar's own width, so a resized or restored width moves it", () => {
		useUiStore.setState({ developerMode: true, leftSidebarV2: true });
		const sidebar = document.createElement("div");
		sidebar.setAttribute("data-slot", "sidebar-container");
		Object.defineProperty(sidebar, "offsetWidth", { configurable: true, value: 320 });
		document.body.append(sidebar);
		try {
			render(<TitlebarNav />);
			expect(screen.getByRole("navigation", { name: "Window navigation" }).style.left).toBe("280px");
		} finally {
			sidebar.remove();
		}
	});

	it("leaves only the toggle, at the sidebar's right end, while Left sidebar v2 is on and the sidebar is open", () => {
		useUiStore.setState({ developerMode: true, leftSidebarV2: true });
		const { container, rerender } = render(<TitlebarNav />);
		const nav = screen.getByRole("navigation", { name: "Window navigation" });
		// The brand is the sidebar's own top row, and the arrows wait for the sidebar to shut.
		expect(container.querySelector("[data-brand-label]")).toBeNull();
		expect(container.querySelector('[data-slot="titlebar-history"]')).toBeNull();
		expect(screen.getByRole("button", { name: "Collapse sidebar" })).toBeInTheDocument();
		expect(nav).not.toHaveClass("left-titlebar-cluster-left");
		expect(nav.style.left).toBe("calc(var(--sidebar-width) - 40px)");
		// Shut, it is the usual cluster beside the traffic lights.
		useUiStore.setState({ isSidebarOpen: false });
		rerender(<TooltipProvider><TitlebarNav /></TooltipProvider>);
		expect(screen.getByRole("navigation", { name: "Window navigation" })).toHaveClass("left-titlebar-cluster-left");
		expect(screen.getByRole("button", { name: "Go back" })).toBeInTheDocument();
	});

	it.each([false, true])("navigates available history with sidebar open=%s", (open) => {
		useUiStore.setState({ isSidebarOpen: open });
		canGoBack.mockReturnValue(true);
		render(<TitlebarNav />);
		const listener = history.subscribe.mock.calls.at(-1)![0];
		act(() => {
			listener({ location: { state: { __TSR_index: 2 } }, action: { type: "PUSH" } });
			listener({ location: { state: { __TSR_index: 1 } }, action: { type: "BACK" } });
		});
		const back = screen.getByRole("button", { name: "Go back" });
		const forward = screen.getByRole("button", { name: "Go forward" });
		expect(back).toBeEnabled();
		expect(forward).toBeEnabled();
		fireEvent.click(back);
		fireEvent.click(forward);
		expect(history.back).toHaveBeenCalledOnce();
		expect(history.forward).toHaveBeenCalledOnce();
	});

	it("disables forward at the history tip and after a push discards forward entries", () => {
		render(<TitlebarNav />);
		const forward = screen.getByRole("button", { name: "Go forward" });
		const listener = history.subscribe.mock.calls.at(-1)![0];
		const navigate = (index: number, type: string) => act(() => {
			history.location.state.__TSR_index = index;
			listener({ location: history.location, action: { type } });
		});
		navigate(2, "PUSH");
		expect(forward).toBeDisabled();
		navigate(0, "BACK");
		expect(forward).toBeEnabled();
		navigate(2, "FORWARD");
		expect(forward).toBeDisabled();
		navigate(0, "BACK");
		expect(forward).toBeEnabled();
		navigate(1, "PUSH");
		expect(forward).toBeDisabled();
	});

	it("nudges the sidebar re-clamp when fullscreen or zoom moves the brand", () => {
		const onResize = vi.fn();
		window.addEventListener("resize", onResize);
		const { rerender } = render(<TitlebarNav />);
		expect(onResize).toHaveBeenCalledTimes(1);
		rerender(<TooltipProvider><TitlebarNav isFullScreen /></TooltipProvider>);
		expect(onResize).toHaveBeenCalledTimes(2);
		rerender(<TooltipProvider><TitlebarNav zoomFactor={1.25} /></TooltipProvider>);
		expect(onResize).toHaveBeenCalledTimes(3);
		// No brand to fit while the sidebar is closed.
		useUiStore.setState({ isSidebarOpen: false });
		rerender(<TooltipProvider><TitlebarNav isFullScreen zoomFactor={1.25} /></TooltipProvider>);
		expect(onResize).toHaveBeenCalledTimes(3);
		// The change while closed is fitted once the sidebar opens again.
		useUiStore.setState({ isSidebarOpen: true });
		rerender(<TooltipProvider><TitlebarNav isFullScreen zoomFactor={1.25} /></TooltipProvider>);
		expect(onResize).toHaveBeenCalledTimes(4);
		// A plain toggle with nothing moved does not nudge.
		useUiStore.setState({ isSidebarOpen: false });
		rerender(<TooltipProvider><TitlebarNav isFullScreen zoomFactor={1.25} /></TooltipProvider>);
		useUiStore.setState({ isSidebarOpen: true });
		rerender(<TooltipProvider><TitlebarNav isFullScreen zoomFactor={1.25} /></TooltipProvider>);
		expect(onResize).toHaveBeenCalledTimes(4);
		window.removeEventListener("resize", onResize);
	});

	it("keeps the settings back action available without router history", () => {
		const onBack = vi.fn();
		render(<TitlebarNav onBack={onBack} />);
		const back = screen.getByRole("button", { name: "Go back" });
		expect(back).toBeEnabled();
		fireEvent.click(back);
		expect(onBack).toHaveBeenCalledOnce();
		expect(history.back).not.toHaveBeenCalled();
	});
});
