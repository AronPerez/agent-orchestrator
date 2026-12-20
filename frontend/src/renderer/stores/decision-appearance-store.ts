import { create } from "zustand";

const storageKey = "ao.decisionRecommendationSparkle";

function initialSparkle() {
	try {
		return window.localStorage.getItem(storageKey) === "true";
	} catch {
		return false;
	}
}

type DecisionAppearance = {
	sparkle: boolean;
	saveFailed: boolean;
	setSparkle: (sparkle: boolean) => void;
};

export const useDecisionAppearance = create<DecisionAppearance>((set) => ({
	sparkle: initialSparkle(),
	saveFailed: false,
	setSparkle: (sparkle) => {
		try {
			window.localStorage.setItem(storageKey, String(sparkle));
		} catch {
			set({ sparkle, saveFailed: true });
			return;
		}
		set({ sparkle, saveFailed: false });
	},
}));
