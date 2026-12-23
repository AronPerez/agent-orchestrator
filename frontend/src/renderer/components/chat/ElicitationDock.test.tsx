import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { aoBridge } from "../../lib/bridge";
import type { ConversationActivity } from "../../types/conversation";
import { ElicitationDock } from "./ElicitationDock";

function activity(detail: ConversationActivity["detail"]): ConversationActivity {
	return {
		kind: "activity",
		id: "question-1",
		sequence: 1,
		revision: 0,
		activityKind: "user_input",
		status: "pending",
		summary: "Choose a direction",
		requestId: "request-1",
		detail,
		createdAt: "2026-08-04T00:00:00Z",
	};
}

describe("ElicitationDock", () => {
	const claudeQuestions = {
		type: "object" as const,
		required: ["question_0", "question_1"],
		properties: {
			question_0: {
				type: "string",
				title: "Approach",
				oneOf: [
					{ const: "Native", title: "Native", description: "Use ACP directly" },
					{ const: "Bridge", title: "Bridge" },
				],
			},
			question_0_custom: { type: "string", title: "Other approach" },
			question_1: {
				type: "string",
				title: "Language",
				oneOf: [
					{ const: "Go", title: "Go" },
					{ const: "TypeScript", title: "TypeScript" },
				],
			},
			question_1_custom: { type: "string", title: "Other language" },
		},
	};

	it("shows one Claude question and its Other field at a time", () => {
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", schema: claudeQuestions })}
				onResolve={vi.fn()}
			/>,
		);

		expect(screen.getByRole("group", { name: /Approach/ })).toBeInTheDocument();
		expect(screen.getByLabelText("Other approach")).toBeInTheDocument();
		expect(screen.queryByRole("group", { name: /Language/ })).not.toBeInTheDocument();
		expect(screen.queryByLabelText("Other language")).not.toBeInTheDocument();
	});

	it("validates the active Claude question before moving forward", async () => {
		const user = userEvent.setup();
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", schema: claudeQuestions })}
				onResolve={vi.fn()}
			/>,
		);

		await user.click(screen.getByRole("button", { name: "Next" }));

		expect(screen.getByText("Choose an answer.")).toBeInTheDocument();
		expect(screen.queryByRole("group", { name: /Language/ })).not.toBeInTheDocument();
	});

	it("navigates Claude questions and preserves answers when going back", async () => {
		const user = userEvent.setup();
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", schema: claudeQuestions })}
				onResolve={vi.fn()}
			/>,
		);

		await user.click(screen.getByRole("radio", { name: /Native/ }));
		await user.type(screen.getByLabelText("Other approach"), "Hybrid");
		await user.click(screen.getByRole("button", { name: "Next" }));
		expect(screen.getByRole("group", { name: /Language/ })).toBeInTheDocument();

		await user.click(screen.getByRole("button", { name: "Back" }));
		expect(screen.getByRole("radio", { name: /Native/ })).toBeChecked();
		expect(screen.getByLabelText("Other approach")).toHaveValue("Hybrid");
	});

	it("submits all Claude answers together from the final question", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(
			<ElicitationDock
				activity={activity({
					inputMode: "form",
					message: "Which implementation should we use?",
					schema: claudeQuestions,
				})}
				onResolve={onResolve}
			/>,
		);

		await user.click(screen.getByRole("radio", { name: /Native/ }));
		await user.type(screen.getByLabelText("Other approach"), "Hybrid");
		await user.click(screen.getByRole("button", { name: "Next" }));
		await user.click(screen.getByRole("radio", { name: "Go" }));
		await user.type(screen.getByLabelText("Other language"), "Rust");
		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(onResolve).toHaveBeenCalledWith("request-1", "accept", {
			question_0: "Native",
			question_0_custom: "Hybrid",
			question_1: "Go",
			question_1_custom: "Rust",
		});
	});

	// claude-agent-acp marks no question required, so any of them can be skipped.
	const optionalClaudeQuestions = { ...claudeQuestions, required: [] };

	it("keeps earlier Claude answers when the last question is skipped", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: optionalClaudeQuestions })} onResolve={onResolve} />);

		await user.click(screen.getByRole("radio", { name: /Native/ }));
		await user.click(screen.getByRole("button", { name: "Next" }));
		await user.click(screen.getByRole("radio", { name: /Go/ }));
		await user.click(screen.getByRole("button", { name: "Skip" }));
		expect(onResolve).toHaveBeenCalledExactlyOnceWith("request-1", "accept", { question_0: "Native" });
	});

	it("moves past a skipped Claude question and leaves it blank", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: optionalClaudeQuestions })} onResolve={onResolve} />);

		await user.click(screen.getByRole("radio", { name: /Native/ }));
		await user.click(screen.getByRole("button", { name: "Skip" }));
		expect(onResolve).not.toHaveBeenCalled();
		expect(screen.getByRole("group", { name: /Language/ })).toBeVisible();

		await user.click(screen.getByRole("button", { name: "Back" }));
		expect(screen.getByRole("radio", { name: /Native/ })).not.toBeChecked();
		await user.click(screen.getByRole("button", { name: "Next" }));
		await user.click(screen.getByRole("radio", { name: /TypeScript/ }));
		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(onResolve).toHaveBeenCalledExactlyOnceWith("request-1", "accept", { question_1: "TypeScript" });
	});

	it("skips the whole Claude form when every question is skipped", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: optionalClaudeQuestions })} onResolve={onResolve} />);

		await user.click(screen.getByRole("button", { name: "Skip" }));
		await user.click(screen.getByRole("button", { name: "Skip" }));
		expect(onResolve).toHaveBeenCalledExactlyOnceWith("request-1", "decline", undefined);
	});

	it("sends no schema default for a skipped Claude question", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		const { properties } = optionalClaudeQuestions;
		const withDefaults = {
			...optionalClaudeQuestions,
			properties: {
				...properties,
				question_0: { ...properties.question_0, default: "Native" },
				question_1: { ...properties.question_1, default: "Go" },
			},
		};
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: withDefaults })} onResolve={onResolve} />);

		await user.click(screen.getByRole("button", { name: "Skip" }));
		await user.click(screen.getByRole("button", { name: "Skip" }));
		expect(onResolve).toHaveBeenCalledExactlyOnceWith("request-1", "decline", undefined);
	});

	it("opens a new question fresh though an earlier one with its request id left answers", async () => {
		const earlier = { ...activity({ inputMode: "form", schema: claudeQuestions }), id: "earlier-question" };
		const { unmount } = render(<ElicitationDock activity={earlier} onResolve={vi.fn()} />);
		await userEvent.click(screen.getByRole("radio", { name: /Bridge/ }));
		unmount();
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: claudeQuestions })} onResolve={vi.fn()} />);
		expect(screen.getByRole("radio", { name: /Bridge/ })).not.toBeChecked();
	});

	it("offers no Skip on a required Claude question", () => {
		render(<ElicitationDock activity={activity({ inputMode: "form", schema: claudeQuestions })} onResolve={vi.fn()} />);
		expect(screen.queryByRole("button", { name: "Skip" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Cancel" })).toBeVisible();
	});

	// The form `agy acp` sends: the prompt is the field title, each question has an
	// unmarked `q<n>_other` field, and the message only counts the questions.
	const agyQuestions = {
		type: "object" as const,
		properties: {
			q1: {
				type: "string",
				title: "How should this panel relate to the Inspector?",
				oneOf: [
					{ const: "1", title: "(Recommended) Add a Quick Details toggle" },
					{ const: "2", title: "Redesign the Summary tab" },
				],
			},
			q1_other: { type: "string", title: "Other", description: "Optional free-form answer to: How should this panel relate to the Inspector?" },
			q2: {
				type: "string",
				title: "Which session details should be shown?",
				oneOf: [
					{ const: "1", title: "Project and branch" },
					{ const: "2", title: "Changes" },
				],
			},
			q2_other: { type: "string", title: "Other", description: "Optional free-form answer to: Which session details should be shown?" },
		},
	};

	it("shows one Antigravity question at a time with its full prompt", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", message: "The agent has 2 questions.", schema: agyQuestions })}
				harness="agy"
				onResolve={onResolve}
			/>,
		);

		expect(screen.getByTestId("elicitation-question")).toHaveTextContent("How should this panel relate to the Inspector?");
		expect(screen.getByText("1 of 2", { exact: false })).toBeVisible();
		expect(screen.queryByText("The agent has 2 questions.")).not.toBeInTheDocument();
		expect(screen.queryByText("Which session details should be shown?")).not.toBeInTheDocument();
		expect(screen.getAllByRole("textbox")).toHaveLength(1);

		await user.click(screen.getByRole("radio", { name: /Quick Details/ }));
		await user.click(screen.getByRole("button", { name: "Next" }));
		expect(screen.getByTestId("elicitation-question")).toHaveTextContent("Which session details should be shown?");
		await user.type(screen.getByRole("textbox"), "Only the branch");
		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(onResolve).toHaveBeenCalledExactlyOnceWith("request-1", "accept", { q1: "1", q2_other: "Only the branch" });
	});

	it("shows a single Antigravity question's prompt instead of its generic message", () => {
		const { q1, q1_other } = agyQuestions.properties;
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", message: "The agent has a question.", schema: { type: "object", properties: { q1, q1_other } } })}
				harness="agy"
				onResolve={vi.fn()}
			/>,
		);
		expect(screen.getByTestId("elicitation-question")).toHaveTextContent("How should this panel relate to the Inspector?");
		expect(screen.queryByText("The agent has a question.")).not.toBeInTheDocument();
	});

	it("keeps another agent's q1, q2 form in the all-fields layout", () => {
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", message: "Tell us about the deploy.", schema: { ...agyQuestions, description: "Both are optional." } })}
				harness="claude-code"
				onResolve={vi.fn()}
			/>,
		);
		expect(screen.getByTestId("elicitation-question")).toHaveTextContent("Tell us about the deploy.");
		expect(screen.getByText("Both are optional.")).toBeVisible();
		expect(screen.getByText("Which session details should be shown?")).toBeVisible();
		expect(screen.getAllByRole("textbox")).toHaveLength(2);
		expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
	});

	it("keeps generic MCP forms in the all-fields layout", () => {
		render(
			<ElicitationDock
				activity={activity({
					inputMode: "form",
					schema: {
						type: "object",
						properties: {
							name: { type: "string", title: "Name" },
							team: { type: "string", title: "Team" },
						},
					},
				})}
				onResolve={vi.fn()}
			/>,
		);

		expect(screen.getByLabelText("Name")).toBeInTheDocument();
		expect(screen.getByLabelText("Team")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Continue" })).toBeInTheDocument();
	});

	it("keeps required fields actionable instead of sending an invalid form", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn();
		render(
			<ElicitationDock
				activity={activity({
					inputMode: "form",
					schema: {
						type: "object",
						required: ["name"],
						properties: { name: { type: "string", title: "Name" } },
					},
				})}
				onResolve={onResolve}
			/>,
		);
		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(screen.getByText("This field is required.")).toBeInTheDocument();
		expect(onResolve).not.toHaveBeenCalled();
	});

	it("gives an invalid boolean the error node its aria-describedby names", async () => {
		const user = userEvent.setup();
		const onResolve = vi.fn();
		render(
			<ElicitationDock
				activity={activity({
					inputMode: "form",
					schema: {
						type: "object",
						required: ["diagnostics"],
						properties: { diagnostics: { type: "boolean", title: "Share diagnostics" } },
					},
				})}
				onResolve={onResolve}
			/>,
		);

		const checkbox = screen.getByRole("checkbox", { name: /Share diagnostics/ });
		expect(checkbox).not.toHaveAttribute("aria-describedby");

		await user.click(screen.getByRole("button", { name: "Continue" }));
		expect(onResolve).not.toHaveBeenCalled();

		// A description that points at nothing reads as an unlabelled error to a
		// screen reader, so the target has to exist and carry the wording.
		const describedBy = checkbox.getAttribute("aria-describedby") ?? "";
		expect(describedBy).not.toBe("");
		expect(document.getElementById(describedBy)).toHaveTextContent("This field is required.");
	});

	it("names the Other row with a visible label rather than a placeholder", () => {
		render(
			<ElicitationDock
				activity={activity({ inputMode: "form", schema: claudeQuestions })}
				onResolve={vi.fn()}
			/>,
		);

		// DESIGN.md §9: a placeholder is an example, never the only name a field has.
		const other = screen.getByLabelText("Other approach");
		expect(other).not.toHaveAttribute("placeholder");
		expect(screen.getByText("Other approach")).toBeVisible();
	});

	it("names a row by the heading instead of printing the same words twice", () => {
		const prompt = "What should the release be called?";
		render(
			<ElicitationDock
				activity={activity({
					inputMode: "form",
					schema: { type: "object", properties: { q1: { type: "string", title: prompt }, q1_other: { type: "string", title: "Other" } } },
				})}
				harness="agy"
				onResolve={vi.fn()}
			/>,
		);

		expect(screen.getAllByText(prompt)).toHaveLength(1);
		expect(screen.getByRole("textbox", { name: prompt })).toBeVisible();
		expect(screen.getByRole("textbox", { name: "Other" })).toBeVisible();
	});

	it("opens an external URL only after the user explicitly consents", async () => {
		const user = userEvent.setup();
		const openExternal = vi.spyOn(aoBridge.app, "openExternal").mockResolvedValue(undefined);
		const onResolve = vi.fn().mockResolvedValue(undefined);
		render(
			<ElicitationDock
				activity={activity({ inputMode: "url", url: "https://console.anthropic.com/oauth", message: "Sign in" })}
				onResolve={onResolve}
			/>,
		);
		expect(openExternal).not.toHaveBeenCalled();
		expect(screen.getByText("https://console.anthropic.com/oauth")).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Open console.anthropic.com" }));
		expect(openExternal).toHaveBeenCalledWith("https://console.anthropic.com/oauth");
		expect(onResolve).toHaveBeenCalledWith("request-1", "accept", undefined);
	});

	it("refuses unsafe URL schemes", () => {
		render(
			<ElicitationDock
				activity={activity({ inputMode: "url", url: "file:///Users/alice/.ssh/id_rsa" })}
				onResolve={vi.fn()}
			/>,
		);
		expect(screen.getByRole("alert")).toHaveTextContent(/unsafe or invalid URL/i);
		expect(screen.getByRole("button", { name: "Open link" })).toBeDisabled();
	});
});
