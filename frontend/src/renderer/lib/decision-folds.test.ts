import { beforeEach, describe, expect, it } from "vitest";
import { readFoldPreferences, rememberDecisionFold, writeFoldPreferences } from "./decision-folds";

const storageKey = "test.decision-folds";

describe("saved folds", () => {
	beforeEach(() => window.localStorage.clear());

	it("round-trips through local storage", () => {
		writeFoldPreferences(storageKey, rememberDecisionFold({}, "cloud", true));
		expect(JSON.parse(window.localStorage.getItem(storageKey) ?? "{}")).toEqual({ cloud: true });
		expect(readFoldPreferences(storageKey)).toEqual({ cloud: true });
	});

	it("reads damaged or missing storage as no choices", () => {
		expect(readFoldPreferences(storageKey)).toEqual({});
		window.localStorage.setItem(storageKey, "{not json");
		expect(readFoldPreferences(storageKey)).toEqual({});
	});
});
