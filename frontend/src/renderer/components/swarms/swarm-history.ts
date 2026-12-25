import type { TFunction } from "i18next";
import { recordedGoal, type Swarm, type SwarmPanelState, type SwarmWorker } from "../swarm/swarm-record";

// What a past swarm's row and page say, from its record.

/** How a swarm is named in the list and on its page. */
export type SwarmStanding = "working" | "needsYou" | "paused" | "partialStart" | "lastSeen" | "finished" | "failed" | "stopped";

export const refusedWorkers = (swarm: Swarm) => swarm.workers.filter((worker) => worker.reasonCode === "never_started");

/** `panel` is the side panel's word for the same record; only an open one can change. */
export function swarmStanding(swarm: Swarm, panel: SwarmPanelState | undefined, offline: boolean): SwarmStanding {
	if (swarm.state === "done") return "finished";
	if (swarm.state === "failed" || swarm.state === "stopped") return swarm.state;
	if (offline) return "lastSeen";
	if (panel === "needsYou" || panel === "paused") return panel;
	return refusedWorkers(swarm).length > 0 ? "partialStart" : "working";
}

/** The service names no session when a person pressed Stop. */
export const stoppedByPerson = (swarm: Swarm) => swarm.state === "stopped" && !swarm.stoppedBySessionId;

export const swarmGoalText = (swarm: Swarm) => recordedGoal(swarm.goal).text;

/** Why it stands as it does, in the service's or an agent's words. */
export function swarmReason(swarm: Swarm, t: TFunction): string | undefined {
	if (swarm.reasonCode === "goal_session_deleted") return t("swarm.worker.sessionDeleted");
	return swarm.reason || undefined;
}

const pullName = (pull: { number?: number; title?: string; url: string }) =>
	[pull.number ? `#${pull.number}` : "", pull.title ?? ""].filter(Boolean).join(" · ") || pull.url;

/** A reused worker's files and PRs may be from its other work. */
export const ownWorkers = (swarm: Swarm) => swarm.workers.filter((worker) => !worker.reused);

export type SwarmPull = { sessionId: string; worker: string; url: string; number?: number; name: string };

export function swarmPulls(swarm: Swarm): SwarmPull[] {
	return ownWorkers(swarm).flatMap((worker) =>
		(worker.pullRequests ?? []).map((pull) => ({ sessionId: worker.sessionId ?? "", worker: worker.name, url: pull.url, number: pull.number, name: pullName(pull) })),
	);
}

/** The row's second line after the project and time: the most telling thing there is. */
export function swarmLead(swarm: Swarm, question: string | undefined, t: TFunction): string {
	const own = ownWorkers(swarm);
	return (
		question ||
		swarmReason(swarm, t) ||
		own.flatMap((worker) => worker.files ?? [])[0] ||
		swarmPulls(swarm)[0]?.name ||
		swarm.result ||
		swarm.workers.map((worker) => worker.name).join(" · ")
	);
}

const sameDay = (a: Date, b: Date) => a.toDateString() === b.toDateString();

export function swarmClock(at: string, locale: string): string {
	return new Intl.DateTimeFormat(locale, { hour: "numeric", minute: "2-digit" }).format(new Date(at));
}

/** "Today", "Yesterday", or the date, with the year once it is not this one. */
export function swarmDay(at: string, now: Date, locale: string, t: TFunction): string {
	const date = new Date(at);
	if (sameDay(date, now)) return t("swarms.today");
	const yesterday = new Date(now);
	yesterday.setDate(now.getDate() - 1);
	if (sameDay(date, yesterday)) return t("swarms.yesterday");
	return new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", year: date.getFullYear() === now.getFullYear() ? undefined : "numeric" }).format(date);
}

/** A row's time: the clock alone for today. */
export function swarmRowTime(at: string, now: Date, locale: string, t: TFunction): string {
	const clock = swarmClock(at, locale);
	return sameDay(new Date(at), now) ? clock : `${swarmDay(at, now, locale, t)} · ${clock}`;
}

/** "Partial": counts are missing. "Not exact": the total also covers other work. */
export type TokenDoubt = "partial" | "notExact";
type WorkerTokens = { input: number; output: number; doubt?: TokenDoubt };

/** A worker's tokens; absent when none were reported or it was reused. */
export function workerTokens(worker: SwarmWorker): WorkerTokens | undefined {
	const usage = worker.usage;
	if (!usage || worker.reused) return undefined;
	// The input count already holds the cached part.
	const input = usage.inputTokens ?? 0;
	const output = usage.outputTokens ?? 0;
	if (input + output === 0) return undefined;
	const reasons = usage.inexactReasons ?? [];
	const doubt = usage.exact ? undefined : reasons.length > 0 && reasons.every((reason) => reason === "other_work") ? "notExact" : "partial";
	return { input, output, doubt };
}

export function swarmTokens(swarm: Swarm): { total: number; doubt?: TokenDoubt } {
	// A worker that never started used none, so it leaves nothing out of the total.
	const counted = swarm.workers.filter((worker) => worker.reasonCode !== "never_started").map(workerTokens);
	const total = counted.reduce((sum, tokens) => sum + (tokens ? tokens.input + tokens.output : 0), 0);
	const partial = counted.some((tokens) => !tokens || tokens.doubt === "partial");
	return { total, doubt: partial ? "partial" : counted.some((tokens) => tokens?.doubt === "notExact") ? "notExact" : undefined };
}
