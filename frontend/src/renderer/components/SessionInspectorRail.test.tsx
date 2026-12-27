import { act, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { describe, expect, it, vi } from "vitest";
import { SessionInspectorRail, inspectorSizing } from "./SessionInspectorRail";

describe("SessionInspectorRail", () => {
	const splitRef = createRef<HTMLDivElement>();
	const rail = (sessionKey: string, isOpen: boolean) => <SessionInspectorRail
		sessionKey={sessionKey}
		isOpen={isOpen}
		settledClosed={!isOpen}
		sizing={inspectorSizing("summary")}
		splitRef={splitRef}
	><input aria-label="Inspector draft" defaultValue="preserved" /></SessionInspectorRail>;

	it.each([[false, true], [true, false], [true, true], [false, false]])(
		"restores %s → %s across sessions without animating or remounting content",
		(from, to) => {
			const { rerender, container } = render(rail("first", from));
			const draft = screen.getByLabelText("Inspector draft");
			rerender(rail("second", to));
			expect(screen.getByTestId("panel-inspector")).toHaveAttribute("data-motion", "instant");
			expect(container.querySelector('[data-slot="inspector-gap"]')).toHaveAttribute("data-motion", "instant");
			expect(screen.getByLabelText("Inspector draft")).toBe(draft);
			expect(draft).toHaveValue("preserved");
			rerender(rail("second", to));
			expect(screen.getByTestId("panel-inspector")).toHaveAttribute("data-motion", "instant");
		},
	);

	it("toggles open and closed instantly within the current session and across navigation", () => {
		const { rerender, container } = render(rail("first", false));
		const gap = container.querySelector<HTMLElement>('[data-slot="inspector-gap"]')!;
		const panel = screen.getByTestId("panel-inspector");
		expect(gap.style.width).toBe("0px");
		expect(panel).toHaveAttribute("data-motion", "instant");

		rerender(rail("first", true));
		expect(panel).toHaveAttribute("data-motion", "instant");
		expect(gap).toHaveAttribute("data-motion", "instant");
		expect(gap.style.width).toBe("var(--ao-inspector-w, 500px)");
		expect(panel.style.clipPath).toBe("");
		expect(panel.style.transform).toBe("");

		rerender(rail("first", false));
		expect(panel).toHaveAttribute("data-motion", "instant");
		expect(gap.style.width).toBe("0px");

		rerender(rail("second", true));
		expect(panel).toHaveAttribute("data-motion", "instant");
		expect(gap.style.width).toBe("var(--ao-inspector-w, 500px)");
	});

	it("settles a close before paint for both navigation and in-session toggles", () => {
		const onClose = vi.fn();
		const closing = (sessionKey: string, isOpen: boolean) => <SessionInspectorRail
			sessionKey={sessionKey}
			isOpen={isOpen}
			settledClosed={false}
			onCloseAnimationComplete={onClose}
			sizing={inspectorSizing("summary")}
			splitRef={splitRef}
		>content</SessionInspectorRail>;
		const { rerender } = render(closing("first", true));
		rerender(closing("first", false));
		expect(onClose).toHaveBeenCalledTimes(1);

		rerender(closing("second", true));
		rerender(closing("third", false));
		expect(onClose).toHaveBeenCalledTimes(2);
	});

	it("applies the width cap while open and drops it immediately when closed", () => {
		const cap = "max-w-(--session-inspector-max-width)";
		const { rerender, container } = render(rail("first", true));
		const gap = container.querySelector<HTMLElement>('[data-slot="inspector-gap"]')!;
		const panel = screen.getByTestId("panel-inspector");
		expect(gap).toHaveClass(cap);
		expect(panel).toHaveClass(cap);

		rerender(rail("first", false));
		expect(gap).not.toHaveClass(cap);
		expect(panel).not.toHaveClass(cap);
	});

	it("fills a narrow window while open, and goes back beside the session when it widens", () => {
		let onChange = () => {};
		const matchMedia = window.matchMedia;
		const width = window.innerWidth;
		window.matchMedia = (query: string) => ({ ...matchMedia(query), addEventListener: (_: string, listener: unknown) => { onChange = listener as () => void; } });
		window.innerWidth = 390;
		try {
			const split = document.createElement("div");
			const ref = { current: split };
			const narrowRail = (isOpen: boolean) => <SessionInspectorRail
				sessionKey="first"
				isOpen={isOpen}
				settledClosed={!isOpen}
				sizing={inspectorSizing("summary")}
				splitRef={ref}
			>content</SessionInspectorRail>;
			const cap = "max-w-(--session-inspector-max-width)";
			const { rerender, container, unmount } = render(narrowRail(true));
			// The window's own navigation reads this from outside the session.
			expect(document.documentElement).toHaveAttribute("data-inspector-fills");
			const gap = container.querySelector<HTMLElement>('[data-slot="inspector-gap"]')!;
			const panel = screen.getByTestId("panel-inspector");
			expect(panel.style.width).toBe("100%");
			expect(gap.style.width).toBe("0px");
			expect(panel).not.toHaveClass(cap);
			expect(panel).toHaveAttribute("data-fills");
			expect(split).toHaveAttribute("data-inspector-fills");
			expect(screen.getByTestId("inspector-resize-handle")).toHaveClass("hidden");

			rerender(narrowRail(false));
			expect(split).not.toHaveAttribute("data-inspector-fills");

			rerender(narrowRail(true));
			window.innerWidth = 1024;
			act(() => onChange());
			expect(panel.style.width).toBe("var(--ao-inspector-w, 500px)");
			expect(gap.style.width).toBe("var(--ao-inspector-w, 500px)");
			expect(panel).toHaveClass(cap);
			expect(panel).not.toHaveAttribute("data-fills");
			expect(split).not.toHaveAttribute("data-inspector-fills");
			expect(document.documentElement).not.toHaveAttribute("data-inspector-fills");
			expect(screen.getByTestId("inspector-resize-handle")).not.toHaveClass("hidden");

			// Leaving the session gives the navigation back.
			window.innerWidth = 390;
			act(() => onChange());
			expect(document.documentElement).toHaveAttribute("data-inspector-fills");
			unmount();
			expect(document.documentElement).not.toHaveAttribute("data-inspector-fills");
		} finally {
			window.matchMedia = matchMedia;
			window.innerWidth = width;
		}
	});

	it.each([
		["a browser on a phone", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148", ""],
		["the Mac app's window", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/140.0 Electron/41.0.0 Safari/537.36", "window-buttons"],
	])("leaves room for window buttons only in the app: %s", (_, userAgent, marked) => {
		const width = window.innerWidth;
		window.innerWidth = 390;
		const agent = vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
		try {
			const { unmount } = render(rail("first", true));
			expect(document.documentElement.getAttribute("data-inspector-fills")).toBe(marked);
			unmount();
		} finally {
			agent.mockRestore();
			window.innerWidth = width;
		}
	});

	it("renders Quick Details under the rail and switches open/closed immediately", () => {
		const onClose = vi.fn();
		const renderRail = (isOpen: boolean, settledClosed: boolean) => (
			<SessionInspectorRail
				sessionKey="first"
				isOpen={isOpen}
				onCloseAnimationComplete={onClose}
				quickDetails={<aside data-testid="qd-card">Quick details</aside>}
				settledClosed={settledClosed}
				sizing={inspectorSizing("summary")}
				splitRef={splitRef}
			>
				<div>Inspector body</div>
			</SessionInspectorRail>
		);

		const { rerender, container } = render(renderRail(false, true));
		const gap = container.querySelector('[data-slot="inspector-gap"]') as HTMLElement;
		const panel = screen.getByTestId("panel-inspector");
		const card = screen.getByTestId("qd-card");
		expect(panel.contains(card)).toBe(false);
		expect(card.compareDocumentPosition(panel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(gap.style.width).toBe("0px");
		expect(panel).toHaveAttribute("hidden");
		expect(panel).toHaveAttribute("data-rail-mode", "closed");

		rerender(renderRail(true, false));
		expect(panel).not.toHaveAttribute("hidden");
		expect(panel).toHaveAttribute("data-rail-mode", "inspector");
		expect(panel).toHaveAttribute("data-motion", "instant");
		expect(gap.style.width).toContain("var(--ao-inspector-w");
		expect(screen.getByTestId("qd-card")).toBe(card);

		rerender(renderRail(false, false));
		expect(gap.style.width).toBe("0px");
		expect(onClose).toHaveBeenCalledTimes(1);
		rerender(renderRail(false, true));
		expect(panel).toHaveAttribute("hidden");
	});
});
