import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";
import { DecisionNeedsYouList } from "./DecisionNeedsYouList";

const call = (overrides: Partial<DecisionCall> & { id: string }): DecisionCall => ({
	link: `ao://decisions/${overrides.id}`,
	state: "needs_you",
	stateLabel: "Needs you",
	title: `Question ${overrides.id}`,
	context: "",
	options: [{ label: "Ship", consequence: "Release today." }, { label: "Wait", consequence: "Release next week." }],
	links: [],
	projectId: "shop",
	projectName: "Shop",
	hostId: "h_a",
	machineLabel: "mac-mini",
	ownerSessionId: "w-1",
	ownerSessionName: "worker 1",
	raisedAt: "2026-11-18T09:00:00Z",
	retired: false,
	...overrides,
});

describe("DecisionNeedsYouList", () => {
	it("leaves out the recommendation line for a call that recommends nothing", () => {
		render(<DecisionNeedsYouList calls={[call({ id: "dec_1" })]} onOpen={vi.fn()} onShowBoard={vi.fn()} />);
		const row = within(screen.getByRole("list", { name: "Calls that need you" })).getByRole("listitem");
		expect(row).not.toHaveTextContent("Recommended");
	});

	it("gives the reason for the recommendation on the row when the call has one", () => {
		const options = [{ label: "Ship", consequence: "Release today.", recommended: true }, { label: "Wait", consequence: "Release next week." }];
		render(<DecisionNeedsYouList calls={[call({ id: "dec_1", options, recommendWhy: "The soak found nothing." })]} onOpen={vi.fn()} onShowBoard={vi.fn()} />);
		const row = within(screen.getByRole("list", { name: "Calls that need you" })).getByRole("listitem");
		expect(row).toHaveTextContent("Recommended: Ship · The soak found nothing.");
	});

	it("describes each Open with where the call came from, so calls with the same title can be told apart", () => {
		render(<DecisionNeedsYouList calls={[call({ id: "dec_1", title: "Approve this plan?" }), call({ id: "dec_2", title: "Approve this plan?", projectName: "Cloud", ownerSessionName: "worker 2", raisedAt: "2026-11-18T10:00:00Z" })]} onOpen={vi.fn()} onShowBoard={vi.fn()} />);
		const [first, second] = screen.getAllByRole("button", { name: "Open Approve this plan?" });
		expect(first).toHaveAccessibleDescription(/^Shop, worker 1, Raised /);
		expect(second).toHaveAccessibleDescription(/^Cloud, worker 2, Raised /);
	});

	it("opens the call its button names", async () => {
		const onOpen = vi.fn();
		render(<DecisionNeedsYouList calls={[call({ id: "dec_1" }), call({ id: "dec_2", raisedAt: "2026-11-18T10:00:00Z" })]} onOpen={onOpen} onShowBoard={vi.fn()} />);
		await userEvent.click(screen.getByRole("button", { name: "Open Question dec_2" }));
		expect(onOpen).toHaveBeenCalledWith("dec_2");
	});

	it("counts one answered call in the singular, and says nothing of work when there is none", () => {
		const { rerender } = render(<DecisionNeedsYouList calls={[call({ id: "dec_9", state: "in_progress", stateLabel: "In progress" })]} onOpen={vi.fn()} onShowBoard={vi.fn()} />);
		expect(screen.getByText("1 answered call is in progress.")).toBeInTheDocument();
		rerender(<DecisionNeedsYouList calls={[]} onOpen={vi.fn()} onShowBoard={vi.fn()} />);
		expect(screen.getByRole("heading", { level: 2, name: "Nothing needs you" })).toBeInTheDocument();
		expect(screen.queryByText(/in progress/)).not.toBeInTheDocument();
	});
});
