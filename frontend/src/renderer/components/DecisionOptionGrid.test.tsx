import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { DecisionOptionGrid } from "./DecisionOptionGrid";

const options = [
	{ label: "OAuth client credentials", consequence: "One app registration per tenant.", recommended: true },
	{ label: "Per-tenant API keys", consequence: "Customers rotate keys by hand." },
	{ label: "Wait", consequence: "Nothing changes this week." },
];

describe("DecisionOptionGrid", () => {
	it("lists every option with its consequence and marks the recommended one in words", () => {
		render(<DecisionOptionGrid options={options} />);
		const list = screen.getByRole("list", { name: "Options" });
		const items = within(list).getAllByRole("listitem");
		expect(items).toHaveLength(3);
		expect(items[0]).toHaveTextContent("OAuth client credentials");
		expect(items[0]).toHaveTextContent("One app registration per tenant.");
		expect(within(items[0]!).getByText("Recommended")).toBeInTheDocument();
		expect(within(items[1]!).queryByText("Recommended")).not.toBeInTheDocument();
		expect(list).toHaveAttribute("data-options", "3");
	});

	it("gives the reason on the recommended option when asked to", () => {
		render(<DecisionOptionGrid options={options} recommendWhy="Rotation stays per tenant." />);
		const [first, second] = within(screen.getByRole("list", { name: "Options" })).getAllByRole("listitem");
		expect(first).toHaveTextContent("Recommended: Rotation stays per tenant.");
		expect(second).not.toHaveTextContent("Rotation stays per tenant.");
	});

	it("has the recommended option's button give the reason along with what it leads to", () => {
		render(<DecisionOptionGrid options={options} onChoose={vi.fn()} recommendWhy="Rotation stays per tenant." />);
		expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toHaveAccessibleDescription("One app registration per tenant. Recommended: Rotation stays per tenant.");
		expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toHaveAccessibleDescription("Customers rotate keys by hand.");
	});

	it("still gives the reason with the button where another line shows it, without showing it twice", () => {
		render(<DecisionOptionGrid options={options} onChoose={vi.fn()} recommendWhy="Rotation stays per tenant." recommendWhyShown={false} />);
		const [first] = within(screen.getByRole("list", { name: "Options" })).getAllByRole("listitem");
		expect(first).toHaveTextContent("Recommended");
		expect(within(first!).getByText("Recommended")).toBeVisible();
		expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toHaveAccessibleDescription("One app registration per tenant. Recommended: Rotation stays per tenant.");
	});

	it("shows no buttons when the options cannot be chosen", () => {
		render(<DecisionOptionGrid options={options} />);
		expect(screen.queryByRole("button")).not.toBeInTheDocument();
	});

	it("offers one named Choose button per option and reports the position picked", async () => {
		const onChoose = vi.fn();
		render(<DecisionOptionGrid options={options} onChoose={onChoose} />);
		expect(screen.getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual([
			"Choose: OAuth client credentials",
			"Choose: Per-tenant API keys",
			"Choose: Wait",
		]);
		await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
		expect(onChoose).toHaveBeenCalledTimes(1);
		expect(onChoose).toHaveBeenCalledWith(2);
	});

	it("marks the pick in words and dims the rest", () => {
		render(<DecisionOptionGrid options={options} chosen={2} />);
		const items = screen.getAllByRole("listitem");
		expect(items[1]).toHaveAttribute("data-chosen");
		expect(within(items[1]!).getByText("Chosen")).toBeInTheDocument();
		expect(items[0]).toHaveAttribute("data-dimmed");
		expect(items[2]).toHaveAttribute("data-dimmed");
		expect(within(items[0]!).queryByText("Chosen")).not.toBeInTheDocument();
	});

	it("keeps the standing pick marked, and the others readable, while the options can be chosen again", () => {
		render(<DecisionOptionGrid options={options} chosen={2} onChoose={vi.fn()} />);
		const items = screen.getAllByRole("listitem");
		expect(items[1]).toHaveAttribute("data-chosen");
		expect(within(items[1]!).getByText("Chosen")).toBeInTheDocument();
		expect(items.some((item) => item.hasAttribute("data-dimmed"))).toBe(false);
		expect(screen.getAllByRole("button")).toHaveLength(3);
	});

	it("breaks a long unbroken label or consequence inside its own column", () => {
		const long = "provision_temporary_staging_database_for_migration";
		render(<DecisionOptionGrid options={[{ label: long, consequence: `Runs ${long}_and_then_drops_it.` }, options[1]!]} />);
		expect(screen.getByText(long)).toHaveClass("break-words");
		expect(screen.getByText(`Runs ${long}_and_then_drops_it.`)).toHaveClass("break-words");
	});

	it("tells apart two options that share a label by what each leads to", () => {
		render(<DecisionOptionGrid options={[{ label: "Deploy", consequence: "To staging." }, { label: "Deploy", consequence: "To production." }]} onChoose={vi.fn()} />);
		const buttons = screen.getAllByRole("button", { name: "Choose: Deploy" });
		expect(buttons).toHaveLength(2);
		expect(buttons[0]).toHaveAccessibleDescription("To staging.");
		expect(buttons[1]).toHaveAccessibleDescription("To production.");
	});

	it("lets no option stand out when the standing answer is none of them", () => {
		render(<DecisionOptionGrid options={options} onChoose={vi.fn()} standsOut="none" />);
		expect(screen.getAllByRole("listitem").some((item) => item.className.includes("bg-interactive-hover"))).toBe(false);
		expect(screen.getByText("Recommended")).toBeInTheDocument();
	});

	it("makes the recommended option stand out until there is a pick, then the pick", () => {
		const { rerender } = render(<DecisionOptionGrid options={options} />);
		const standsOut = () => screen.getAllByRole("listitem").map((item) => item.className.includes("bg-interactive-hover"));
		expect(standsOut()).toEqual([true, false, false]);
		rerender(<DecisionOptionGrid options={options} chosen={2} />);
		expect(standsOut()).toEqual([false, true, false]);
	});

	it("disables every button while nothing can be sent, and only the blocked ones otherwise", () => {
		const { rerender } = render(<DecisionOptionGrid options={options} onChoose={vi.fn()} disabled />);
		for (const button of screen.getAllByRole("button")) expect(button).toBeDisabled();
		rerender(<DecisionOptionGrid options={options} onChoose={vi.fn()} blocked={new Set([1])} />);
		expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toBeDisabled();
		expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled();
	});

	it("shows which option is being sent", () => {
		render(<DecisionOptionGrid options={options} onChoose={vi.fn()} disabled pending={2} />);
		expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toHaveAttribute("aria-busy", "true");
		expect(screen.getByRole("button", { name: "Choose: Wait" })).not.toHaveAttribute("aria-busy");
	});

	it("says how many options it lays out, for two and for four", () => {
		const { rerender } = render(<DecisionOptionGrid options={options.slice(0, 2)} />);
		expect(screen.getByRole("list", { name: "Options" })).toHaveAttribute("data-options", "2");
		rerender(<DecisionOptionGrid options={[...options, { label: "Hold", consequence: "" }]} />);
		expect(screen.getByRole("list", { name: "Options" })).toHaveAttribute("data-options", "4");
		expect(screen.getAllByRole("listitem")).toHaveLength(4);
	});
});
