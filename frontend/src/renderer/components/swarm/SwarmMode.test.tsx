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

type LeavePlan = { current: (() => void) | undefined };

function bar(swarmOn: boolean, props: Partial<Parameters<typeof TurnSettingsBar>[0]>, leavePlan: LeavePlan = { current: undefined }, turnOff = vi.fn()) {
	return (
		<SwarmModeContext.Provider value={{ on: swarmOn, turnOff, leavePlan }}>
			<TurnSettingsBar models={[]} settings={{}} {...props} />
		</SwarmModeContext.Provider>
	);
}

// ChatSwarm.test chooses Start swarm in the real box; this is what the row there hands it.
describe("the way out of Plan that the settings row gives Start swarm", () => {
	it("switches the chat's own Plan setting off, keeping the other settings", () => {
		const onChange = vi.fn();
		const leavePlan: LeavePlan = { current: undefined };
		render(bar(false, { settings: { planMode: true, model: "gpt-a" }, onChange }, leavePlan));
		expect(onChange).not.toHaveBeenCalled();

		leavePlan.current!();

		expect(onChange).toHaveBeenCalledExactlyOnceWith({ planMode: undefined, model: "gpt-a" });
	});

	it("leaves a provider's own Plan mode", () => {
		const onChangeConfigOption = vi.fn();
		const leavePlan: LeavePlan = { current: undefined };
		render(bar(false, { configOptions: [planOption("plan")], onChangeConfigOption }, leavePlan));

		leavePlan.current!();

		expect(onChangeConfigOption).toHaveBeenCalledExactlyOnceWith("mode", { value: "agent" });
	});

	it("is nothing while Plan is off", () => {
		const leavePlan: LeavePlan = { current: undefined };

		render(bar(false, { onChange: vi.fn(), configOptions: [planOption("agent")], onChangeConfigOption: vi.fn() }, leavePlan));

		expect(leavePlan.current).toBeUndefined();
	});

	// The agent can enter Plan mode on its own; that is nobody choosing, and Send
	// must not move from the orchestrator back to this agent.
	it("is not used by itself, whether Swarm comes on or Plan does", () => {
		const turnOff = vi.fn();
		const onChangeConfigOption = vi.fn();
		const props = (mode: "agent" | "plan") => ({ configOptions: [planOption(mode)], onChangeConfigOption });
		const { rerender } = render(bar(false, props("plan"), undefined, turnOff));

		rerender(bar(true, props("plan"), undefined, turnOff));
		rerender(bar(true, props("agent"), undefined, turnOff));
		rerender(bar(true, props("plan"), undefined, turnOff));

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
			<SwarmModeContext.Provider value={{ on: true, turnOff, leavePlan: { current: undefined } }}>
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
