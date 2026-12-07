import { createHashHistory, createMemoryHistory, createRootRoute, createRoute, createRouter, type RouterHistory } from "@tanstack/react-router";
import { describe, expect, it, vi } from "vitest";
import { afterLinkCommits } from "./decision-leave";

// Against the real router: the helper relies on it pushing to history before `navigate` returns.
function routerOn(history: RouterHistory) {
	const root = createRootRoute();
	const index = createRoute({ getParentRoute: () => root, path: "/" });
	const decisions = createRoute({ getParentRoute: () => root, path: "/decisions", validateSearch: (search: Record<string, unknown>) => search as { call?: string } });
	return createRouter({ routeTree: root.addChildren([index, decisions]), history });
}

describe.each([
	["memory", () => createMemoryHistory({ initialEntries: ["/"] })],
	["hash, as the app uses", () => { window.location.hash = "#/"; return createHashHistory(); }],
])("afterLinkCommits with %s history", (_name, makeHistory) => {
	it("reports a link once the router has gone there, and never one a page refused", async () => {
		const history = makeHistory();
		const router = routerOn(history);
		await router.load();
		const left = vi.fn();
		const open = (call: string) => () => { void router.navigate({ to: "/decisions", search: { call } }); };

		const unblock = history.block({ blockerFn: async () => true });
		afterLinkCommits(history, open("dec_1 café"), left);
		await new Promise((resolve) => setTimeout(resolve));
		expect(left).not.toHaveBeenCalled();
		expect(history.location.pathname).toBe("/");
		unblock();
		// The same address reached some other way later is not that link arriving.
		await router.navigate({ to: "/decisions", search: { call: "dec_1 café" } });
		expect(history.location.pathname).toBe("/decisions");
		expect(left).not.toHaveBeenCalled();
		await router.navigate({ to: "/" });

		history.block({ blockerFn: async () => false });
		afterLinkCommits(history, open("dec_2 café"), left);
		await vi.waitFor(() => expect(left).toHaveBeenCalledOnce());
		expect(history.location.pathname).toBe("/decisions");
		// The same address again pushes nothing, and is still reported.
		await router.load();
		afterLinkCommits(history, open("dec_2 café"), left);
		expect(left).toHaveBeenCalledTimes(2);
	});
});
