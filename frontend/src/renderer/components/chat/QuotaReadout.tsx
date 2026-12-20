/**
 * The account's usage limit beside the model picker. Close to the limit a small
 * warning sign sits right of the model (a clock once the window is full);
 * hovering or focusing it shows the usage and when it resets.
 */

import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { AlertTriangle, Clock } from "@/components/app-icons";
import { Button } from "../ui/button";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "../ui/tooltip";
import { type ProviderLimits, useProviderLimits } from "../../hooks/useProviderLimits";
import type { HostId } from "../../lib/hosts";
import type { ConversationRateLimits } from "../../types/conversation";

/** Where the warning sign appears. */
export const QUOTA_WARN = 82;

/** "unknown" when the provider did not say which window it is: the copy then names no window. */
export type QuotaWindow = {
	percent: number;
	resetsIn?: number;
	kind: "session" | "weekly" | "unknown";
	/** The model family whose pool this is, when the sign-in has more than one (agy). */
	pool?: QuotaPool;
};

/** agy's two quota pools: Gemini models, and the Claude and GPT models it also serves. */
export type QuotaPool = "gemini" | "thirdParty";

const POOL_PREFIX: Record<QuotaPool, string> = { gemini: "gemini-", thirdParty: "3p-" };

/** The pool a model draws from; undefined when its name says nothing. */
function poolOfModel(model: string | undefined): QuotaPool | undefined {
	const name = (model ?? "").trim().toLowerCase();
	if (name.startsWith("gemini")) return "gemini";
	if (/^(claude|gpt)/.test(name)) return "thirdParty";
	return undefined;
}

/**
 * The tightest agy window once it reaches QUOTA_WARN, among the pool the chat's model draws
 * from (both when the model is not known). Only a current reading counts: a failed check's old
 * numbers, and a window whose reset has already passed, say nothing about now.
 */
export function agyQuotaWindow(limits: ProviderLimits | undefined, model: string | undefined, now = Date.now()): QuotaWindow | undefined {
	if (limits?.state !== "ok") return undefined;
	const own = poolOfModel(model);
	const candidates: QuotaWindow[] = [];
	for (const window of limits.windows) {
		const pool = (Object.keys(POOL_PREFIX) as QuotaPool[]).find((id) => window.id.startsWith(POOL_PREFIX[id]));
		if (!pool || (own && pool !== own) || !Number.isFinite(window.usedPercent)) continue;
		const resetAt = window.resetsAt ? Date.parse(window.resetsAt) : NaN;
		if (resetAt <= now) continue;
		const kind = window.id.endsWith("weekly") ? "weekly" : window.id.endsWith("5h") ? "session" : "unknown";
		// Whole minutes, as the text shows them, so a reading does not change on every render.
		const resetsIn = Number.isFinite(resetAt) ? Math.ceil((resetAt - now) / 60_000) * 60 : undefined;
		candidates.push({ percent: window.usedPercent, resetsIn, kind, pool });
	}
	const tightest = candidates.reduce<QuotaWindow | undefined>((worst, w) => (!worst || w.percent > worst.percent ||
		(w.percent === worst.percent && (w.resetsIn ?? 0) > (worst.resetsIn ?? 0)) ? w : worst), undefined);
	return tightest && tightest.percent >= QUOTA_WARN ? tightest : undefined;
}

/**
 * Which window the primary slot holds. Claude reports whichever window it is
 * nearest (five hour, seven day, ...) in the primary slot and names it in
 * planLabel; Codex fills both slots, the five-hour window first and the weekly
 * one second, and uses planLabel for its plan. Anything else is left unnamed.
 */
function primaryKind(limits: ConversationRateLimits): QuotaWindow["kind"] {
	const named = (limits.planLabel ?? "").toLowerCase();
	if (/\bfive[ _]hour\b/.test(named)) return "session";
	if (/\bseven[ _]day\b/.test(named)) return "weekly";
	return limits.secondaryUsedPercent >= 0 ? "session" : "unknown";
}

/**
 * The tighter of the provider's two windows once it reaches QUOTA_WARN. Negative
 * is the daemon's "not reported" signal and is never drawn.
 */
export function nearQuotaWindow(limits: ConversationRateLimits | undefined): QuotaWindow | undefined {
	if (!limits) return undefined;
	const windows: QuotaWindow[] = [
		{ percent: limits.primaryUsedPercent, resetsIn: limits.primaryResetsInSeconds, kind: primaryKind(limits) },
		{ percent: limits.secondaryUsedPercent, resetsIn: limits.secondaryResetsInSeconds, kind: "weekly" },
	];
	const tightest = windows
		.filter((w) => Number.isFinite(w.percent) && w.percent >= 0)
		.reduce<QuotaWindow | undefined>((worst, w) => (!worst || w.percent > worst.percent ||
			(w.percent === worst.percent && (w.resetsIn ?? 0) > (worst.resetsIn ?? 0)) ? w : worst), undefined);
	return tightest && tightest.percent >= QUOTA_WARN ? tightest : undefined;
}

/** "2h 15m", "40m", "4d": precise enough to plan around, never down to seconds. */
export function formatQuotaReset(seconds: number): string {
	const minutes = Math.max(1, Math.round(seconds / 60));
	if (minutes < 60) return `${minutes}m`;
	const hours = Math.floor(minutes / 60);
	if (hours < 24) return minutes % 60 ? `${hours}h ${minutes % 60}m` : `${hours}h`;
	return `${Math.floor(hours / 24)}d`;
}

function useQuotaText(quota: QuotaWindow) {
	const { t } = useTranslation();
	const full = quota.percent >= 100;
	const resets = quota.resetsIn && quota.resetsIn > 0 ? formatQuotaReset(quota.resetsIn) : undefined;
	const label = full
		? t("chat.usageLimit.title")
		: t(quota.kind === "weekly" ? "chat.quota.approachingWeekly" : "chat.quota.approaching");
	return { t, full, resets, label, Icon: full ? Clock : AlertTriangle, severity: full ? "full" : "warn" };
}

const USED_KEY = {
	session: "chat.quota.usedSession",
	weekly: "chat.quota.usedWeekly",
	unknown: "chat.quota.usedUnknown",
} as const;

const POOL_KEY = { gemini: "chat.quota.pool.gemini", thirdParty: "chat.quota.pool.thirdParty" } as const;

/** The sign beside the model: a warning, or a clock once full. Its tooltip wears the model menu's surface. */
export function QuotaSign({ quota }: { quota: QuotaWindow }) {
	const { t, resets, label, Icon, severity } = useQuotaText(quota);
	// 100% only once the window is full (the clock); just below it reads 99%, never "approaching" and "100%" together.
	const percent = quota.percent >= 100 ? 100 : Math.min(99, Math.round(quota.percent));
	const used = t(USED_KEY[quota.kind], { percent });
	const timed = resets ? `${used} ${t("chat.quota.resetsIn", { time: resets })}.` : used;
	const detail = quota.pool ? t("chat.quota.withPool", { pool: t(POOL_KEY[quota.pool]), detail: timed }) : timed;
	return (
		<TooltipProvider><Tooltip>
			<TooltipTrigger asChild>
				<Button type="button" variant="ghost" size="icon-xs" data-quota-sign="" data-severity={severity} aria-label={`${label}. ${detail}`}>
					<Icon aria-hidden="true" className="size-icon-lg" />
				</Button>
			</TooltipTrigger>
			<TooltipContent hideArrow sideOffset={6}
				// oxlint-disable-next-line shadcn/no-restyle -- Only the two-line quota warning beside the model selector matches the model menu panel edge, corners, fill, inset and text.
				className="whitespace-nowrap rounded-(--radius-settings-panel) border border-(--color-border-overlay) bg-settings-menu py-2 text-foreground">
				<span data-severity={severity}><Icon aria-hidden="true" />{label}</span>
				<span>{detail}</span>
			</TooltipContent>
		</Tooltip></TooltipProvider>
	);
}

/** Announces quota changes to screen readers, whether or not anything is hovered. */
export function QuotaStatus({ quota }: { quota: QuotaWindow | undefined }) {
	const { t, label, resets } = useQuotaText(quota ?? { percent: 0, kind: "session" });
	return (
		<span role="status" aria-live="polite" aria-atomic="true" className="sr-only">
			{quota ? `${label}${resets ? `. ${t("chat.quota.resetsIn", { time: resets })}` : ""}` : ""}
		</span>
	);
}

/**
 * Reads agy's limits, the same reading the usage gauges draw, and hands the chat the window to
 * warn about. It is its own component so that only an agy chat needs the query client.
 */
export function AgyQuotaProbe({ hostId, model, onQuota }: { hostId?: HostId; model: string | undefined; onQuota: (quota: QuotaWindow | undefined) => void }) {
	const { data, isError } = useProviderLimits(true, hostId);
	// A failed read keeps the previous answer in `data`, which says nothing about now.
	const limits = isError ? undefined : data?.find((entry) => entry.harness === "agy");
	const quota = agyQuotaWindow(limits, model);
	// The daemon may serve one reading across a reset, which changes nothing here, so
	// look again just after the next one.
	const nextReset = Math.min(...(limits?.windows ?? []).map((window) => Date.parse(window.resetsAt ?? "")).filter((at) => at > Date.now()));
	const [, lookAgain] = useState(0);
	useEffect(() => {
		if (!Number.isFinite(nextReset)) return;
		const timer = setTimeout(() => lookAgain((count) => count + 1), nextReset - Date.now() + 1_000);
		return () => clearTimeout(timer);
	}, [nextReset]);
	const changed = JSON.stringify(quota ?? null);
	// eslint-disable-next-line react-hooks/exhaustive-deps -- `changed` stands for the quota's content
	useEffect(() => onQuota(quota), [changed, onQuota]);
	return null;
}
