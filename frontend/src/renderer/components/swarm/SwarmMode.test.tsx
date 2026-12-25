import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { ChatConfigOption } from "../../types/conversation";
import { ComposerModeItems, TurnSettingsBar } from "../chat/TurnSettingsBar";
import { OptionMenu, OptionMenuContent, OptionMenuTrigger } from "../ui/option-menu";
import { SwarmModeContext } from "./SwarmBoxContext";

// Swarm and Plan do not run together: choosing one switches the other off.

const planOption = (currentValue: "agent" | "plan"): ChatConfigOption => ({
	id: "mode",
	name: "Mode",
	category: "mode",
	type: "select",
	currentValue,
	choices: [{ value: "agent", name: "Agent" }, { value: "plan", name: "Plan" }],
});

function bar(swarmOn: boolean, props: Partial<Parameters<typeof TurnSettingsBar>[0]>, turnOff = vi.fn()) {
	return (
		<SwarmModeContext.Provider value={{ on: swarmOn, turnOff }}>
			<TurnSettingsBar models={[]} settings={{}} {...props} />
		</SwarmModeContext.Provider>
	);
}

describe("turning Swarm on", () => {
	it("switches Plan off", () => {
		const onChange = vi.fn();
		const { rerender } = render(bar(false, { settings: { planMode: true, model: "gpt-a" }, onChange }));
		expect(onChange).not.toHaveBeenCalled();

		rerender(bar(true, { settings: { planMode: true, model: "gpt-a" }, onChange }));

		expect(onChange).toHaveBeenCalledExactlyOnceWith({ planMode: undefined, model: "gpt-a" });
	});

	it("leaves a provider's own Plan mode", () => {
		const onChangeConfigOption = vi.fn();
		const props = { configOptions: [planOption("plan")], onChangeConfigOption };
		const { rerender } = render(bar(false, props));

		rerender(bar(true, props));

		expect(onChangeConfigOption).toHaveBeenCalledExactlyOnceWith("mode", { value: "agent" });
	});

	it("switches Plan off where the box opens with both", () => {
		const onChange = vi.fn();

		render(bar(true, { settings: { planMode: true }, onChange }));

		expect(onChange).toHaveBeenCalledExactlyOnceWith({ planMode: undefined });
	});

	it("changes nothing while Plan is off", () => {
		const onChange = vi.fn();
		const onChangeConfigOption = vi.fn();
		const { rerender } = render(bar(false, { onChange, configOptions: [planOption("agent")], onChangeConfigOption }));

		rerender(bar(true, { onChange, configOptions: [planOption("agent")], onChangeConfigOption }));

		expect(onChange).not.toHaveBeenCalled();
		expect(onChangeConfigOption).not.toHaveBeenCalled();
	});

	// The agent can enter Plan mode on its own; that is nobody choosing, and Send
	// must not move from the orchestrator back to this agent.
	it("stays on when Plan comes on by itself", () => {
		const turnOff = vi.fn();
		const onChangeConfigOption = vi.fn();
		const { rerender } = render(bar(true, { configOptions: [planOption("agent")], onChangeConfigOption }, turnOff));

		rerender(bar(true, { configOptions: [planOption("plan")], onChangeConfigOption }, turnOff));

		expect(turnOff).not.toHaveBeenCalled();
		expect(onChangeConfigOption).not.toHaveBeenCalled();
	});
});

describe("choosing Plan mode in the + menu", () => {
	it.each([
		["the chat's own Plan setting", { nativePlan: true, onChange: vi.fn() }],
		["a provider's Plan option", { configOptions: [planOption("agent")], onChangeConfigOption: vi.fn() }],
	])("switches Swarm off with %s", async (_name, props) => {
		const turnOff = vi.fn();
		render(
			<SwarmModeContext.Provider value={{ on: true, turnOff }}>
				<OptionMenu>
					<OptionMenuTrigger aria-label="Add">+</OptionMenuTrigger>
					<OptionMenuContent>
						<ComposerModeItems configOptions={[]} settings={{}} {...props} />
					</OptionMenuContent>
				</OptionMenu>
			</SwarmModeContext.Provider>,
		);
		const user = userEvent.setup();

		await user.click(screen.getByRole("button", { name: "Add" }));
		await user.click(await screen.findByRole("menuitem", { name: /^Plan mode/ }));

		expect(turnOff).toHaveBeenCalledOnce();
	});
});
