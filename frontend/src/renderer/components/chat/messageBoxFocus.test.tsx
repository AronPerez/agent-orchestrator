import { act, render as rtlRender, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps, ReactElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useRestoreFocusOnClose } from "../../hooks/useRestoreFocusOnClose";
import { openComposerModelPicker } from "../../lib/composer-shortcuts";
import { typeInLexicalEditor } from "../../test/lexical";
import { TooltipProvider } from "../ui/tooltip";
import { ChatComposer } from "./ChatComposer";
import { TurnSettingsBar } from "./TurnSettingsBar";

const render = (ui: ReactElement) => rtlRender(ui, { wrapper: TooltipProvider });

/** The real message box under the name it has in another language. */
function translatedBox(): HTMLElement {
	const box = screen.getByLabelText("Message the agent");
	box.setAttribute("aria-label", "Nachricht an den Agenten");
	return box;
}

const composer = (props: Partial<ComponentProps<typeof ChatComposer>> = {}) => <ChatComposer autoFocus={false} onSend={vi.fn()} {...props} />;

describe("the message box gets the caret back in every language", () => {
	const added: HTMLElement[] = [];
	afterEach(() => added.splice(0).forEach((element) => element.remove()));

	it("when a dialog closes and its opener is gone", () => {
		let restore: (event: Event) => void = () => undefined;
		function Dialog({ open }: { open: boolean }) {
			restore = useRestoreFocusOnClose(open);
			return null;
		}
		const view = render(<>{composer()}<Dialog open={false} /></>);
		const box = translatedBox();
		view.rerender(<>{composer()}<Dialog open /></>);
		act(() => restore(new Event("focus", { cancelable: true })));
		expect(box).toHaveFocus();
	});

	it("when a send that took it away is through", async () => {
		let sent: () => void = () => undefined;
		const onSend = vi.fn(() => new Promise<void>((resolve) => { sent = resolve; }));
		render(composer({ onSend }));
		const box = translatedBox();
		await typeInLexicalEditor(box, "Check the lantern page");
		act(() => box.focus());
		await userEvent.keyboard("{Enter}");
		await waitFor(() => expect(onSend).toHaveBeenCalledOnce());
		act(() => box.blur());
		await act(async () => sent());
		await waitFor(() => expect(box).toHaveFocus());
	});

	it("when the queue appears above it", () => {
		const view = render(composer());
		const box = translatedBox();
		act(() => box.focus());
		// Moving the form in the page is what takes the caret away.
		view.rerender(composer({ queuedDock: <div ref={(element) => { if (element) box.blur(); }}>Queued message</div> }));
		expect(box).toHaveFocus();
	});

	it("when the model menu its shortcut opened closes", async () => {
		const models = [{ id: "copper", displayName: "Copper", default: true, efforts: ["high"] }, { id: "tin", displayName: "Tin", default: false, efforts: ["high"] }];
		render(<>{composer()}<TurnSettingsBar models={models} settings={{ model: "copper" }} onChange={vi.fn()} /></>);
		const box = translatedBox();
		act(() => box.focus());
		act(() => { openComposerModelPicker(); });
		expect(await screen.findByRole("menu")).toBeInTheDocument();
		await userEvent.keyboard("{Escape}");
		await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
		await waitFor(() => expect(box).toHaveFocus());
	});
});

it("leaves no text selected in the message box when the model menu opens", async () => {
	render(<>{composer()}<button type="button" data-shortcut-target="model-picker">Copper</button></>);
	const box = translatedBox();
	await typeInLexicalEditor(box, "Check the lantern page");
	const selection = window.getSelection()!;
	act(() => selection.selectAllChildren(box));
	const clear = vi.spyOn(selection, "removeAllRanges");
	act(() => { openComposerModelPicker(); });
	expect(clear).toHaveBeenCalled();
	clear.mockRestore();
});
