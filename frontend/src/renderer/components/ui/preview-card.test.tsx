import { render } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { PreviewHoverCardContent } from "./preview-card";
vi.mock("./hover-card", () => ({ HoverCardContent: ({ children, ...props }: React.ComponentProps<"div">) => <div {...props}>{children}</div> }));

it("adds hover fill only when the preview has an action", () => {
	const action = vi.fn();
	const { container, rerender } = render(<PreviewHoverCardContent className="w-64">Preview</PreviewHoverCardContent>);
	expect(container.firstChild).toHaveClass("p-2", "w-64");
	expect(container.firstChild).not.toHaveClass("transition-colors", "hover:bg-accent");
	rerender(<PreviewHoverCardContent onClick={action}>Preview</PreviewHoverCardContent>);
	expect(container.firstChild).toHaveClass("p-2", "transition-colors", "hover:bg-accent");
});
