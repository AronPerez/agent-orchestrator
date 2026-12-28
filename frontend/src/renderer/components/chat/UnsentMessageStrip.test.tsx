import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { attachmentURL } from "./messageAttachments";
import { UnsentMessageStrip } from "./UnsentMessageStrip";
import { TooltipProvider } from "../ui/tooltip";

function strip(text: string, emptyText?: string) {
	render(<UnsentMessageStrip attachmentCount={0} emptyText={emptyText} onDiscard={vi.fn()} onRetry={vi.fn()} retryDisabled={false} sending={false} text={text} />);
}

const API = "http://127.0.0.1:4000";
const MENU = ".ao/attachments/attachment-menu.png";
const OVEN = ".ao/attachments/attachment-oven.png";

function pictureStrip(text: string, paths: string[], { sending = false, apiBaseUrl = API }: { sending?: boolean; apiBaseUrl?: string | null } = {}) {
	const onRetry = vi.fn();
	render(
		<TooltipProvider>
			<UnsentMessageStrip attachmentCount={paths.length} images={{ paths, sessionId: "s1", apiBaseUrl: apiBaseUrl ?? undefined }} onDiscard={vi.fn()} onRetry={onRetry} retryDisabled={false} sending={sending} text={text} />
		</TooltipProvider>,
	);
	const row = screen.getByTestId("unsent-message-strip");
	return { row, onRetry, pictures: () => [...row.querySelectorAll("img")].map((image) => image.getAttribute("src")) };
}

describe("an unsent message with pictures in its words", () => {
	it.each([false, true])("draws the picture where it sat instead of its path (sending: %s)", (sending) => {
		const { row, pictures } = pictureStrip(`The prices in ${MENU} are last year's.`, [MENU], { sending });
		expect(pictures()).toEqual([attachmentURL(API, "s1", MENU)]);
		expect(row).toHaveTextContent(/The prices in\s*Image 1\s*are last year's\./);
		expect(row).not.toHaveTextContent(".ao/attachments");
		expect(row.querySelector("p")).toHaveAttribute("title", "The prices in [Image 1] are last year's.");
	});

	it("names the picture while the chat's computer cannot be reached", async () => {
		const { row, pictures } = pictureStrip(`The prices in ${MENU} are last year's.`, [MENU], { apiBaseUrl: null });
		expect(pictures()).toEqual([]);
		expect(row).toHaveTextContent("The prices in [Image 1] are last year's.");
		await userEvent.click(screen.getByRole("button", { name: "Show the full message" }));
		expect(row).toHaveTextContent("The prices in [Image 1] are last year's.");
		expect(row).not.toHaveTextContent(".ao/attachments");
	});

	it("numbers two pictures by their order in the message's attachments, as the chips do", async () => {
		const text = `Put ${OVEN} above ${MENU}.`;
		const { row } = pictureStrip(text, [MENU, OVEN], { apiBaseUrl: null });
		expect(row.querySelector("p")).toHaveTextContent("Put [Image 2] above [Image 1].");
		await userEvent.click(screen.getByRole("button", { name: "Show the full message" }));
		expect(row.querySelector("pre")).toHaveTextContent("Put [Image 2] above [Image 1].");
	});

	it("keeps the picture's name when it cannot be loaded", () => {
		const { row } = pictureStrip(`The prices in ${MENU} are last year's.`, [MENU]);
		fireEvent.error(row.querySelector("img")!);
		expect(row.querySelector("img")).toBeNull();
		expect(row.querySelector("p")).toHaveTextContent(/^The prices in\s*Image 1\s*are last year's\.$/);
	});

	it("draws a message that is only a picture", () => {
		const { row, pictures } = pictureStrip(MENU, [MENU]);
		expect(pictures()).toHaveLength(1);
		expect(row).not.toHaveTextContent(".ao/attachments");
	});

	// Only a browser scrolls and cuts the line, so this checks what the strip itself does about it.
	it("shows a picture past the end of the line while it has focus, then the start of the message again", async () => {
		const { row } = pictureStrip(`${"Check every page of the site. ".repeat(20)}Compare the footer with ${MENU}.`, [MENU]);
		const line = row.querySelector("p")!;
		expect(line).toHaveClass("truncate", "focus-within:text-clip");
		await userEvent.tab();
		expect(line).toContainElement(document.activeElement as HTMLElement);
		line.scrollLeft = 883;
		await userEvent.tab();
		expect(line).not.toContainElement(document.activeElement as HTMLElement);
		expect(line.scrollLeft).toBe(0);
	});

	it("draws both pictures in the opened message too, and copies and retries it as written", async () => {
		const user = userEvent.setup();
		const text = `Use the layout of ${MENU}\nand put ${OVEN} at the top.`;
		const { row, onRetry, pictures } = pictureStrip(text, [MENU, OVEN]);
		await user.click(screen.getByRole("button", { name: "Show the full message" }));
		expect(pictures()).toEqual([attachmentURL(API, "s1", MENU), attachmentURL(API, "s1", OVEN)]);
		expect(row).toHaveTextContent("Attachments: 2");
		expect(row).not.toHaveTextContent(".ao/attachments");
		await user.click(screen.getByRole("button", { name: "Copy" }));
		await expect(navigator.clipboard.readText()).resolves.toBe(text);
		await user.click(screen.getByRole("button", { name: "Retry" }));
		expect(onRetry).toHaveBeenCalledOnce();
	});

	it("leaves a typed path that is no attached picture as it was written", () => {
		const { row, pictures } = pictureStrip(`Compare ${MENU} with ${OVEN}.`, [MENU]);
		expect(pictures()).toHaveLength(1);
		expect(row).toHaveTextContent(OVEN);
	});
});

describe("UnsentMessageStrip", () => {
	it("says what a message with nothing typed holds when opened, offering nothing to copy", async () => {
		strip("", "2 annotations");
		await userEvent.click(screen.getByRole("button", { name: "Show the full message" }));
		expect(screen.getAllByText("2 annotations")).not.toHaveLength(0);
		expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
	});

	it("shows and copies a typed message when opened", async () => {
		strip("Fix the header");
		await userEvent.click(screen.getByRole("button", { name: "Show the full message" }));
		expect(screen.getByRole("button", { name: "Copy" })).toBeInTheDocument();
	});
});
