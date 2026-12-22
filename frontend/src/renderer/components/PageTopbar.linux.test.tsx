import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useUiStore } from "../stores/ui-store";

vi.mock("./NotificationCenter", () => ({ NotificationCenter: () => <button type="button" aria-label="Notifications" /> }));

vi.mock("../lib/platform", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../lib/platform")>();
	return {
		...actual,
		isLinuxPlatform: () => true,
		isMacPlatform: () => false,
	};
});

const { PageTopbar, PageTopbarTitle } = await import("./PageTopbar");

describe("PageTopbar on Linux", () => {
	beforeEach(() => {
		useUiStore.setState({ isSidebarOpen: true });
	});
	afterEach(() => vi.unstubAllGlobals());

	it("pads the title past the collapse arrows when the sidebar is off-canvas", () => {
		useUiStore.setState({ isSidebarOpen: false });
		render(<PageTopbar lead={<PageTopbarTitle data-testid="title">Board</PageTopbarTitle>} />);

		const header = screen.getByTestId("title").closest("header");
		expect(header).toHaveStyle({ paddingLeft: "calc(var(--size-titlebar-content-offset-linux) - var(--size-center-panel-inline-inset))" });
	});

	it("pads the title past the collapse arrows when a narrow window turns the open sidebar into a drawer", () => {
		vi.stubGlobal("innerWidth", 390);
		render(<PageTopbar lead={<PageTopbarTitle data-testid="title">Board</PageTopbarTitle>} />);

		expect(screen.getByTestId("title").closest("header")).toHaveStyle({ paddingLeft: "calc(var(--size-titlebar-content-offset-linux) - var(--size-center-panel-inline-inset))" });
	});

	it("keeps the default title padding while the sidebar is open", () => {
		render(<PageTopbar lead={<PageTopbarTitle data-testid="title">Board</PageTopbarTitle>} />);

		expect(screen.getByTestId("title").closest("header")).toHaveStyle({ paddingLeft: "var(--space-4_5)" });
	});
});
