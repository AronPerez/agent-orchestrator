import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import { isArchivedSession } from "../../lib/standalone-archive";
import type { WorkspaceSession } from "../../types/workspace";
import { ChevronDown, ChevronRight } from "../app-icons";
import { workerReason } from "../swarm/swarm-failure";
import type { Swarm, SwarmWorker } from "../swarm/swarm-record";
import { Pressable } from "../ui/pressable";
import { swarmTokens, workerTokens, type TokenDoubt } from "./swarm-history";
import { SwarmSection } from "./SwarmRecordMaterials";

/** Which one worker's token split stands open. */
type OpenUsage = { usage?: number; setUsage: (index: number | undefined) => void };

function useTokenWords() {
	const { t, i18n } = useTranslation();
	const numbers = new Intl.NumberFormat(i18n.language);
	return {
		number: (value: number) => numbers.format(value),
		tokens: (value: number, doubt?: TokenDoubt) => {
			const words = t("swarms.tokens", { value: numbers.format(value) });
			return doubt ? `${t(doubt === "partial" ? "swarms.partial" : "swarms.notExact")} · ${words}` : words;
		},
	};
}

export function SwarmRecordWorkers({
	swarm,
	offline,
	sessions,
	usage,
	setUsage,
}: { swarm: Swarm; offline: boolean; sessions: ReadonlyMap<string, WorkspaceSession> } & OpenUsage) {
	const { t } = useTranslation();
	const words = useTokenWords();
	const total = swarmTokens(swarm);
	return (
		<SwarmSection
			aside={total.total > 0 ? <span className="text-xs text-muted-foreground tabular-nums">{words.tokens(total.total, total.doubt)}</span> : null}
			title={t("swarm.workers")}
		>
			{/* Their own box, so the first row is its first child and draws no line above. */}
			<div>
				{swarm.workers.map((worker, index) => (
					<WorkerRow
						ended={swarm.state !== "open"}
						index={index}
						key={worker.sessionId || `${index}:${worker.name}`}
						offline={offline}
						open={usage === index}
						session={worker.sessionId ? sessions.get(worker.sessionId) : undefined}
						setUsage={setUsage}
						swarm={swarm}
						worker={worker}
					/>
				))}
			</div>
		</SwarmSection>
	);
}

function WorkerRow({
	swarm,
	worker,
	index,
	session,
	ended,
	offline,
	open,
	setUsage,
}: {
	swarm: Swarm;
	worker: SwarmWorker;
	index: number;
	session?: WorkspaceSession;
	ended: boolean;
	offline: boolean;
	open: boolean;
	setUsage: OpenUsage["setUsage"];
}) {
	const { t } = useTranslation();
	const words = useTokenWords();
	const tokens = workerTokens(worker);
	const refused = worker.reasonCode === "never_started";
	const note = refused
		? workerReason(swarm, { line: worker.reason, state: "notStarted" }, t)
		: worker.usage?.inexactReasons?.includes("other_work")
			? t("swarms.includesOtherWork")
			: worker.reasonCode === "session_deleted"
				? t("swarm.worker.sessionDeleted")
				: session && isArchivedSession(session)
					? t("artifacts.archivedSession")
					: undefined;
	const working = !tokens && !worker.reused && !refused && worker.state === "working";
	const word = worker.reused
		? t("swarms.reused")
		: refused
			? t("swarm.worker.notStarted")
			: working
				? offline
					? t("swarms.statusUnknown")
					: ended
						? t("swarms.stillWorking")
						: t("chat.subagent.state.working")
				: t("swarms.usageUnknown");

	const name = (
		<span className="min-w-0 flex-1">
			<span className="block text-sm text-foreground wrap-anywhere">{worker.name}</span>
			<span className="block text-xs text-muted-foreground wrap-anywhere">{[worker.agent ? agentLabel(worker.agent) : undefined, note].filter(Boolean).join(" · ")}</span>
		</span>
	);
	const Chevron = open ? ChevronDown : ChevronRight;

	return (
		<div className="border-border py-3 [&:not(:first-of-type)]:border-t">
			{tokens ? (
				<Pressable
					aria-expanded={open}
					className="flex w-full items-center gap-2.5 rounded-xs text-start focus-visible:outline-2 focus-visible:outline-ring"
					data-swarm-usage={index}
					onClick={() => setUsage(open ? undefined : index)}
				>
					{name}
					<span className="shrink-0 text-xs text-muted-foreground tabular-nums">{words.tokens(tokens.input + tokens.output, tokens.doubt)}</span>
					<Chevron aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
				</Pressable>
			) : (
				<div className="flex items-center gap-2.5">
					{name}
					<span className={working ? "shrink-0 text-xs text-status-working" : "shrink-0 text-xs text-muted-foreground"}>{word}</span>
				</div>
			)}
			{open && tokens ? (
				<div className="mt-2 flex flex-col gap-1 rounded-md bg-muted p-3 text-xs text-foreground tabular-nums">
					<span className="flex justify-between gap-2">
						<span>{t("usage.type.input")}</span> <span>{words.tokens(tokens.input)}</span>
					</span>
					<span className="flex justify-between gap-2">
						<span>{t("usage.output")}</span> <span>{words.tokens(tokens.output)}</span>
					</span>
					{tokens.doubt === "partial" ? <span className="text-muted-foreground">{t("swarms.missingUsage")}</span> : null}
				</div>
			) : null}
		</div>
	);
}
