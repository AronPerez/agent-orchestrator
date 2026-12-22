import { create } from "zustand";

/** What the New task page's Goal section holds before the task is sent. */
export type NewTaskGoalDraft = { goal: string; timeboxSeconds?: number };

/** A worker's goal and time limit; the daemon takes both or neither. */
export type WorkerGoal = { goal: string; timeboxSeconds: number };

export const NEW_TASK_GOAL_KEY = "ao.newTask.goalDrafts.v1";

type NewTaskGoalState = {
	/** Unsent values per computer, kept like the unsent brief beside them. */
	drafts: Record<string, NewTaskGoalDraft>;
	setDraft: (hostKey: string, draft: NewTaskGoalDraft | undefined) => void;
};

function readStored(): Record<string, NewTaskGoalDraft> {
	try {
		const parsed: unknown = JSON.parse(window.localStorage.getItem(NEW_TASK_GOAL_KEY) ?? "{}");
		if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
		return Object.fromEntries(Object.entries(parsed as Record<string, Partial<NewTaskGoalDraft> | null>).flatMap(([hostKey, draft]) => {
			if (typeof draft?.goal !== "string" || !draft.goal) return [];
			const seconds = draft.timeboxSeconds;
			return [[hostKey, { goal: draft.goal, ...(Number.isSafeInteger(seconds) && Number(seconds) > 0 ? { timeboxSeconds: seconds } : {}) }]];
		}));
	} catch {
		return {};
	}
}

export const useNewTaskGoalStore = create<NewTaskGoalState>((set, get) => ({
	drafts: readStored(),
	setDraft: (hostKey, draft) => {
		const { [hostKey]: _previous, ...others } = get().drafts;
		const drafts = draft?.goal ? { ...others, [hostKey]: draft } : others;
		set({ drafts });
		try {
			window.localStorage.setItem(NEW_TASK_GOAL_KEY, JSON.stringify(drafts));
		} catch {
			// The page keeps the values until the app closes.
		}
	},
}));

export function workerGoal(draft: NewTaskGoalDraft | undefined): WorkerGoal | undefined {
	const goal = draft?.goal.trim();
	return goal && draft?.timeboxSeconds ? { goal, timeboxSeconds: draft.timeboxSeconds } : undefined;
}

export function goalNeedsTimeLimit(draft: NewTaskGoalDraft | undefined): boolean {
	return Boolean(draft?.goal.trim() && !draft.timeboxSeconds);
}
