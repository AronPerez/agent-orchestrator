import type { DashboardSession } from "./api";

type Contract = Pick<DashboardSession, "timeboxDeadlineAt" | "contractOutcome" | "isTerminated">;

/**
 * How long a session's goal has left, in the desktop's words and rounding
 * (format-time.ts). Nothing once the work has ended. When the machine has
 * recorded that the limit ran out, that record decides: a phone clock that runs
 * behind must not count down again.
 */
export function contractTimeLeft({ timeboxDeadlineAt, contractOutcome, isTerminated }: Contract, now: number): string | undefined {
	const limitHit = contractOutcome === "limit_hit";
	if (!timeboxDeadlineAt || isTerminated || (contractOutcome && !limitHit)) return undefined;
	const minutes = Math.ceil((Date.parse(timeboxDeadlineAt) - now) / 60_000);
	if (Number.isNaN(minutes)) return undefined;
	if (limitHit || minutes <= 0) return "Time limit reached";
	if (minutes < 60) return `${minutes}m left`;
	const hours = Math.ceil(minutes / 60);
	return hours < 24 ? `${hours}h left` : `${Math.ceil(hours / 24)}d left`;
}
