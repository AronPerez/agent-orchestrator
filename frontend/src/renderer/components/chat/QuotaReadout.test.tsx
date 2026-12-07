import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { clientForSessionHost } from "../../lib/host-clients";
import { AgyQuotaProbe, agyQuotaWindow, formatQuotaReset, nearQuotaWindow, QuotaSign, QuotaStatus, type QuotaWindow } from "./QuotaReadout";
import type { ProviderLimits } from "../../hooks/useProviderLimits";
import type { ConversationRateLimits } from "../../types/conversation";

function limits(over: Partial<ConversationRateLimits> = {}): ConversationRateLimits {
	return { primaryUsedPercent: 40, secondaryUsedPercent: -1, primaryResetsInSeconds: 8_100, secondaryResetsInSeconds: 345_600, ...over };
}

describe("QuotaReadout", () => {
	it("only warns from 82%", () => {
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 81 }))).toBeUndefined();
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 82 }))?.percent).toBe(82);
		expect(nearQuotaWindow(undefined)).toBeUndefined();
	});

	it("follows the tighter window and ignores unreported ones", () => {
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 30, secondaryUsedPercent: 88 }))?.kind).toBe("weekly");
		// Negative is the daemon's "not reported"; it must never count as usage.
		expect(nearQuotaWindow(limits({ primaryUsedPercent: -1, secondaryUsedPercent: -1 }))).toBeUndefined();
	});

	it("breaks equal usage ties with the later reported reset", () => {
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 100, secondaryUsedPercent: 100 }))?.kind).toBe("weekly");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 100, secondaryUsedPercent: 100, primaryResetsInSeconds: 500_000 }))?.kind).toBe("session");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 100, secondaryUsedPercent: 99 }))?.kind).toBe("session");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 100, secondaryUsedPercent: 100, secondaryResetsInSeconds: undefined }))?.kind).toBe("session");
	});

	it("keeps a polite region mounted across warnings, exhaustion and model changes", () => {
		const view = (quota: QuotaWindow | undefined, model = "Opus") => <><span>{model}</span><QuotaStatus quota={quota} /></>;
		const { rerender } = render(view(undefined));
		const status = screen.getByRole("status");
		expect(status).toBeEmptyDOMElement();
		expect(status).toHaveAttribute("aria-live", "polite");
		rerender(view({ percent: 80, kind: "session" }));
		expect(screen.getByRole("status")).toBe(status);
		expect(status).toHaveTextContent("Approaching limit");
		rerender(view({ percent: 100, kind: "session", resetsIn: 8100 }));
		expect(status).toHaveTextContent("Usage limit reached. Resets in 2h 15m");
		const text = status.textContent;
		rerender(view({ percent: 100, kind: "session", resetsIn: 8100 }, "Sonnet"));
		expect(status.textContent).toBe(text);
		rerender(view(undefined));
		expect(screen.getByRole("status")).toBe(status);
		expect(status).toBeEmptyDOMElement();
	});

	it("is a warning sign, or a clock once full, with no text beside the model", () => {
		const { rerender } = render(<QuotaSign quota={{ percent: 85, kind: "session", resetsIn: 8_100 }} />);
		const sign = screen.getByRole("button", { name: /Approaching limit/ });
		expect(sign).toHaveAttribute("data-severity", "warn");
		expect(sign).toHaveTextContent("");

		rerender(<QuotaSign quota={{ percent: 100, kind: "weekly" }} />);
		expect(screen.getByRole("button", { name: /Usage limit reached/ })).toHaveAttribute("data-severity", "full");
	});

	// Claude reports whichever window is nearest in the primary slot and names it in planLabel.
	it("names the window the provider reports, and none when it does not say", () => {
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 85, planLabel: "seven day" }))?.kind).toBe("weekly");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 85, planLabel: "seven day opus" }))?.kind).toBe("weekly");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 85, planLabel: "five hour" }))?.kind).toBe("session");
		// Codex: both slots reported, the plan in planLabel.
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 85, secondaryUsedPercent: 20, planLabel: "pro" }))?.kind).toBe("session");
		expect(nearQuotaWindow(limits({ primaryUsedPercent: 85, planLabel: "pro" }))?.kind).toBe("unknown");
	});

	it("words a Claude weekly window as weekly, and an unnamed one generically", async () => {
		const { unmount } = render(<QuotaSign quota={nearQuotaWindow(limits({ primaryUsedPercent: 85, primaryResetsInSeconds: 3 * 86_400, planLabel: "seven day" }))!} />);
		await userEvent.hover(screen.getByRole("button", { name: /Approaching weekly limit/ }));
		expect(await screen.findByRole("tooltip")).toHaveTextContent("Weekly usage limit 85% used. Resets in 3d.");
		unmount();

		render(<QuotaSign quota={{ percent: 85, kind: "unknown" }} />);
		await userEvent.hover(screen.getByRole("button", { name: /Approaching limit/ }));
		const tip = await screen.findByRole("tooltip");
		expect(tip).toHaveTextContent("Usage limit 85% used.");
		expect(tip).not.toHaveTextContent(/Session|Weekly/);
	});

	it("never says 100% while the sign still says approaching", () => {
		render(<QuotaSign quota={{ percent: 99.6, kind: "session" }} />);
		const sign = screen.getByRole("button", { name: /Approaching limit/ });
		expect(sign).toHaveAccessibleName(/99% used/);
		expect(sign).not.toHaveAccessibleName(/100%/);
	});

	it("shows the usage and reset on hover, in two lines and without the model", async () => {
		render(<QuotaSign quota={{ percent: 85, kind: "session", resetsIn: 8_100 }} />);
		await userEvent.hover(screen.getByRole("button", { name: /Approaching limit/ }));
		const tip = await screen.findByRole("tooltip");
		expect(tip).toHaveTextContent("Approaching limit");
		expect(tip).toHaveTextContent("Session usage limit 85% used. Resets in 2h 15m.");
		expect(tip).not.toHaveTextContent(/Opus|Sonnet/);
	});

	it("formats resets to the useful unit", () => {
		expect(formatQuotaReset(20)).toBe("1m");
		expect(formatQuotaReset(2_400)).toBe("40m");
		expect(formatQuotaReset(7_200)).toBe("2h");
		expect(formatQuotaReset(8_100)).toBe("2h 15m");
		expect(formatQuotaReset(4 * 86_400)).toBe("4d");
	});

	describe("agy", () => {
		const now = Date.parse("2026-12-05T12:00:00Z");
		const inTwoHours = "2026-12-05T14:00:00Z";
		const reading = (windows: ProviderLimits["windows"], state: ProviderLimits["state"] = "ok"): ProviderLimits => ({ harness: "agy", state, windows });
		const windows: ProviderLimits["windows"] = [
			{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 30, resetsAt: inTwoHours },
			{ id: "gemini-weekly", label: "Gemini · Weekly", usedPercent: 40 },
			{ id: "3p-5h", label: "Claude & GPT · Session (5h)", usedPercent: 90, resetsAt: inTwoHours },
			{ id: "3p-weekly", label: "Claude & GPT · Weekly", usedPercent: 50 },
		];

		it("warns from the pool the chat's model draws from", () => {
			expect(agyQuotaWindow(reading(windows), "claude-sonnet-5-5-high", now)).toEqual({ percent: 90, resetsIn: 7_200, kind: "session", pool: "thirdParty" });
			expect(agyQuotaWindow(reading(windows), "gpt-oss-120b", now)?.pool).toBe("thirdParty");
			// Gemini's own windows are well below the warning.
			expect(agyQuotaWindow(reading(windows), "gemini-3.8-flash-high", now)).toBeUndefined();
		});

		it("looks at both pools when the model says nothing, naming the one that is close", () => {
			expect(agyQuotaWindow(reading(windows), undefined, now)?.pool).toBe("thirdParty");
			expect(agyQuotaWindow(reading(windows), "something-new", now)?.pool).toBe("thirdParty");
		});

		it("follows the tighter of a pool's two windows and names the weekly one", () => {
			const weekly = windows.map((w) => w.id === "gemini-weekly" ? { ...w, usedPercent: 96 } : w);
			expect(agyQuotaWindow(reading(weekly), "gemini-3.8-flash", now)).toMatchObject({ percent: 96, kind: "weekly", pool: "gemini" });
		});

		it("says nothing without a current reading", () => {
			for (const state of ["signed_out", "unsupported", "update_required", "unavailable", "api_key", "not_installed"] as const) {
				expect(agyQuotaWindow(reading(windows, state), "claude-opus-5-5", now)).toBeUndefined();
			}
			expect(agyQuotaWindow(undefined, "claude-opus-5-5", now)).toBeUndefined();
			expect(agyQuotaWindow(reading([]), "claude-opus-5-5", now)).toBeUndefined();
		});

		it("ignores a window whose reset has passed, and a window with no id it knows", () => {
			const old = windows.map((w) => w.id === "3p-5h" ? { ...w, resetsAt: "2026-12-05T11:59:00Z" } : w);
			expect(agyQuotaWindow(reading(old), "claude-opus-5-5", now)).toBeUndefined();
			expect(agyQuotaWindow(reading([{ id: "other-5h", label: "x", usedPercent: 99 }]), undefined, now)).toBeUndefined();
		});

		it("names the pool in the sign's tooltip", async () => {
			render(<QuotaSign quota={{ percent: 90, kind: "session", resetsIn: 7_200, pool: "thirdParty" }} />);
			await userEvent.hover(screen.getByRole("button", { name: /Approaching limit/ }));
			expect(await screen.findByRole("tooltip")).toHaveTextContent("Claude & GPT: Session usage limit 90% used. Resets in 2h.");
		});
	});
});

describe("AgyQuotaProbe", () => {
	afterEach(() => { vi.useRealTimers(); vi.restoreAllMocks(); });

	/** An agy chat's probe over a reading whose Claude & GPT window is full for `resetsInMs`. */
	async function probe(resetsInMs: number) {
		vi.useFakeTimers({ now: Date.parse("2026-12-07T12:00:00Z") });
		const windows = [{ id: "3p-5h", label: "Claude & GPT", usedPercent: 100, resetsAt: new Date(Date.now() + resetsInMs).toISOString() }];
		const get = vi.spyOn(clientForSessionHost(), "GET").mockResolvedValue({ data: { providers: [{ harness: "agy", state: "ok", windows }] }, response: new Response() } as never);
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const seen = vi.fn();
		render(<QueryClientProvider client={client}><AgyQuotaProbe model="claude-opus-5-5" onQuota={seen} /></QueryClientProvider>);
		await act(() => vi.advanceTimersByTimeAsync(10));
		expect(seen).toHaveBeenLastCalledWith(expect.objectContaining({ percent: 100 }));
		return { client, get, seen };
	}

	it("drops the warning when the window resets while the daemon still serves the same reading", async () => {
		const { seen } = await probe(30_000);
		await act(() => vi.advanceTimersByTimeAsync(31_000));
		expect(seen).toHaveBeenLastCalledWith(undefined);
	});

	it("drops the warning when a later read fails, rather than repeating the old one", async () => {
		const { client, get, seen } = await probe(3_600_000);
		get.mockResolvedValue({ error: { message: "host is gone" }, response: new Response(null, { status: 502 }) } as never);
		await act(async () => {
			void client.refetchQueries();
			await vi.advanceTimersByTimeAsync(10);
		});
		expect(seen).toHaveBeenLastCalledWith(undefined);
	});
});
