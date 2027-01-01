import { useTranslation } from "react-i18next";
import { CircleAlert, CircleCheck, Clock3, QuestionMark, Users, type AppIcon } from "@/components/app-icons";
import { cn } from "../../lib/utils";
import type { SwarmStanding } from "./swarm-history";

const STANDINGS = {
	working: { label: "chat.subagent.state.working", icon: Users, tone: "text-status-working" },
	needsYou: { label: "decisions.state.needsYou", icon: QuestionMark, tone: "text-caution-text", iconTone: "text-caution" },
	paused: { label: "swarm.state.paused", icon: Clock3, tone: "text-muted-foreground" },
	partialStart: { label: "swarms.partialStart", icon: CircleAlert, tone: "text-muted-foreground" },
	lastSeen: { label: "swarms.lastSeenWorking", icon: CircleAlert, tone: "text-muted-foreground" },
	finished: { label: "swarm.state.finished", icon: CircleCheck, tone: "text-success" },
	failed: { label: "chat.subagent.state.failed", icon: CircleAlert, tone: "text-destructive" },
	stopped: { label: "chat.subagent.state.stopped", icon: Clock3, tone: "text-muted-foreground" },
} as const satisfies Record<SwarmStanding, { label: string; icon: AppIcon; tone: string; iconTone?: string }>;

export function SwarmStandingLabel({ standing, byYou = false }: {
	standing: SwarmStanding;
	/** A stop the person pressed says so on the swarm's page. */
	byYou?: boolean;
}) {
	const { t } = useTranslation();
	const { label, icon: Icon, tone, ...look } = STANDINGS[standing];
	return (
		<span className={cn("flex shrink-0 items-center gap-1.5 text-xs whitespace-nowrap", tone)}>
			<Icon aria-hidden="true" className={cn("size-icon-sm", "iconTone" in look && look.iconTone)} />
			{byYou ? t("swarms.stoppedByYou") : t(label)}
		</span>
	);
}
