import { useQuery } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ChevronRight, Link2 } from "@/components/app-icons";
import { artifactAtPath } from "../../../../packages/shared/artifacts/deliverables";
import { useDecisionDetail } from "../hooks/useDecisionInbox";
import { usePullRequestPreview } from "../hooks/usePullRequestPreview";
import { decisionKeys, fetchDecisionSearch, type DecisionCall } from "../lib/decision-inbox";
import { useDecisionLeave } from "../lib/decision-leave";
import { decisionLink } from "../lib/decision-links";
import { citesDecision, type DecisionLink, type DecisionMaterial } from "../lib/decision-references";
import { isWebLink, openLinkInSystemBrowser } from "../lib/external-link-policy";
import { LOCAL_HOST, type HostId } from "../lib/hosts";
import { parseArtifactLink } from "../lib/session-links";
import { useDecisionLinkNavigation } from "../lib/use-decision-link-navigation";
import { useSessionLinkNavigation, useSessionLinkSource } from "../lib/use-session-link-navigation";
import { cn } from "../lib/utils";
import { artifactIcon, shortSessionName } from "./DecisionReference";
import { DecisionStateDot, decisionStateLabel } from "./DecisionStateLabel";
import { prStateIcon } from "./PRPills";
import { ArtifactContentPreview } from "./SessionLinkPreviewCard";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";

/** The most later calls one search reads; the daemon caps any search at 100. */
const LATER_SEARCH_LIMIT = 20;
const ROW = "-mx-1.5 flex min-w-0 items-start gap-1.5 self-stretch rounded-(--radius-control) px-1.5 py-1 text-left transition-colors hover:bg-interactive-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring";
const STATIC_ROW = "flex min-w-0 items-start gap-1.5 py-1";
/** A name that opens nothing. */
const PLAIN_NAME = "min-w-0 break-words text-control text-foreground";
const NAME = "min-w-0 break-words text-control font-medium text-foreground underline decoration-muted-foreground underline-offset-4";

/** Earlier and later calls say which they are; files, pull requests and links show it by their icon, so only a screen reader is told. */
function Group({ label, labelShown = false, children }: { label: string; labelShown?: boolean; children: ReactNode }) {
	return (
		<section aria-label={label} className="flex min-w-0 flex-col">
			{labelShown ? <h4 className="pb-1 text-xs text-muted-foreground">{label}</h4> : null}
			{children}
		</section>
	);
}

/** Calls raised after this one that name it in their context or outcome, newest first. Search finds them by id; the text decides. */
export function useLaterDecisions(call: Pick<DecisionCall, "id" | "raisedAt">): DecisionCall[] {
	const search = useQuery({
		queryKey: decisionKeys.search(call.id, LATER_SEARCH_LIMIT),
		queryFn: ({ signal }) => fetchDecisionSearch(call.id, LATER_SEARCH_LIMIT, signal),
		staleTime: 30_000,
	});
	const raisedAt = Date.parse(call.raisedAt);
	// A context can only name a call that already exists, so a call naming this one there came later, whatever its machine's clock says.
	// An outcome is written after its call and can name a call raised after its own; that is an earlier decision, so it needs the raise times.
	const namesThisCall = (other: DecisionCall) =>
		citesDecision(other.context, call.id) || (citesDecision(other.outcome ?? "", call.id) && Date.parse(other.raisedAt) > raisedAt);
	return (search.data ?? [])
		.filter((other) => other.id !== call.id && namesThisCall(other))
		.sort((a, b) => b.raisedAt.localeCompare(a.raisedAt));
}

/** One related call: its state, title, what you chose and how it ended. Opens it. */
function DecisionRow({ call }: { call: DecisionCall }) {
	const { t } = useTranslation();
	const openDecision = useDecisionLinkNavigation();
	const leave = useDecisionLeave();
	return (
		<Pressable className={ROW} onClick={() => leave(() => openDecision(decisionLink(call.id)))}>
			<DecisionStateDot state={call.state} className="mt-1.5" />
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				<span className={NAME}>{call.title}</span>
				<span className="text-xs text-muted-foreground">
					{call.chosenLabel ? t("decisions.material.youChose", { choice: call.chosenLabel }) : decisionStateLabel(call.state, t)}
				</span>
				{call.note ? <span className="line-clamp-2 text-xs text-muted-foreground">{t("decisions.material.yourNote", { note: call.note })}</span> : null}
				{call.outcome ? (
					<span className="line-clamp-3 text-xs text-muted-foreground">
						{call.outcomeReason === "session_ended" ? t("decisions.closedBySessionEnd") : t("decisions.material.outcome", { text: call.outcome })}
					</span>
				) : null}
			</span>
		</Pressable>
	);
}

function EarlierDecisionRow({ callId }: { callId: string }) {
	const detail = useDecisionDetail(callId);
	return detail.data ? <DecisionRow call={detail.data.call} /> : null;
}

/**
 * A file the call names, from its session's artifacts on the call's machine.
 * It expands in place to the same preview its hover card shows.
 */
function ArtifactRow({ href, name, host, ownerSessionId }: { href: string; name: string; host: HostId; ownerSessionId: string }) {
	const { t } = useTranslation();
	const [open, setOpen] = useState(false);
	const previewId = useId();
	const source = useSessionLinkSource(host);
	const openArtifact = useSessionLinkNavigation(host);
	const leave = useDecisionLeave();
	const target = parseArtifactLink(href);
	const session = target ? source.workspaces.find((workspace) => workspace.id === target.projectId)?.sessions.find((candidate) => candidate.id === target.sessionId) : undefined;
	const artifact = target ? artifactAtPath(session?.artifactFiles, target.path) : undefined;
	const Icon = artifactIcon(name);
	// The request's details already name its own session.
	const author = target?.sessionId === ownerSessionId ? undefined : session ? (session.kind === "orchestrator" ? t("shell.orchestrator") : shortSessionName(session.title || session.id)) : target?.sessionId;
	const caption = artifact ? author : [author, t("artifactLink.unavailable")].filter(Boolean).join(" · ");
	return (
		<div className="flex min-w-0 flex-col">
			<Pressable className={ROW} aria-expanded={open} aria-controls={open ? previewId : undefined} disabled={!artifact} onClick={() => setOpen((value) => !value)}>
				<Icon aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-muted-foreground" />
				<span className="flex min-w-0 flex-1 flex-col gap-0.5">
					<span className={artifact ? NAME : PLAIN_NAME}>{name}</span>
					{caption ? <span className="truncate text-xs text-muted-foreground">{caption}</span> : null}
				</span>
				{artifact ? <ChevronRight aria-hidden="true" className={cn("mt-0.5 size-icon-sm shrink-0 text-muted-foreground transition-transform duration-(--duration-fast) motion-reduce:transition-none", open && "rotate-90")} /> : null}
			</Pressable>
			{open && artifact && session ? (
				<div id={previewId} className="flex flex-col items-start gap-2 pt-1 pb-3 pl-5">
					<div className="w-full min-w-0">
						<ArtifactContentPreview artifact={artifact} session={session} remote={host !== LOCAL_HOST} />
					</div>
					<Button type="button" size="xs" variant="secondary" onClick={() => leave(() => openArtifact(href))}>{t("decisions.material.openFile")}</Button>
				</div>
			) : null}
		</div>
	);
}

/** A file the call names on a machine whose sessions this app has not read: named, never looked up elsewhere. */
function UnavailableArtifactRow({ name }: { name: string }) {
	const { t } = useTranslation();
	const Icon = artifactIcon(name);
	return (
		<div className={STATIC_ROW}>
			<Icon aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-muted-foreground" />
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				<span className={PLAIN_NAME}>{name}</span>
				<span className="truncate text-xs text-muted-foreground">{t("artifactLink.unavailable")}</span>
			</span>
		</div>
	);
}

/** A pull request the call names, with its state as GitHub reports it. Opens in the system browser. */
function PullRequestRow({ url }: { url: string }) {
	const { t } = useTranslation();
	const preview = usePullRequestPreview(url, true).data;
	const state = preview ? prStateIcon[preview.state] : undefined;
	const StateIcon = state?.icon;
	const number = preview?.number ?? url.split("/").filter(Boolean).pop();
	return (
		<Pressable className={ROW} onClick={() => void openLinkInSystemBrowser(url)}>
			{StateIcon ? <StateIcon aria-hidden="true" className={cn("mt-0.5 size-icon-sm shrink-0", preview?.state === "draft" ? "text-muted-foreground" : state.className)} /> : <Link2 aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-muted-foreground" />}
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				<span className={NAME}><span className="tabular-nums">#{number}</span>{preview ? ` ${preview.title}` : ""}</span>
				<span className="truncate text-xs text-muted-foreground">{preview ? [t(`prLink.state.${preview.state}`), preview.repo].join(" · ") : url.replace(/^https?:\/\//, "")}</span>
			</span>
		</Pressable>
	);
}

/** A web link the call carries; anything other than http(s) stays text. */
function LinkRow({ link }: { link: DecisionLink }) {
	const web = isWebLink(link.url);
	const body = (
		<>
			<Link2 aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-muted-foreground" />
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				<span className={web ? NAME : "min-w-0 break-words text-control text-muted-foreground"}>{link.label || link.url}</span>
				{web ? <span className="truncate text-xs text-muted-foreground">{link.url.replace(/^https?:\/\//, "")}</span> : null}
			</span>
		</>
	);
	if (!web) return <div className={STATIC_ROW}>{body}</div>;
	return (
		<a
			href={link.url}
			rel="noreferrer noopener"
			target="_blank"
			className={ROW}
			onClick={(event) => {
				event.preventDefault();
				void openLinkInSystemBrowser(link.url);
			}}
		>
			{body}
		</a>
	);
}

/** True when the call has anything to show here before later calls load. */
function hasDecisionMaterial(material: DecisionMaterial): boolean {
	return material.decisions.length + material.artifacts.length + material.pullRequests.length + material.links.length > 0;
}

/**
 * What a call rests on, so the person can read it without leaving: the calls
 * before and after it, the files and pull requests it names, and its links.
 * Groups with nothing in them are not drawn.
 */
export function DecisionSupportingMaterial({ material, later, host, ownerSessionId }: { material: DecisionMaterial; later: DecisionCall[]; host: HostId | undefined; ownerSessionId: string }) {
	const { t } = useTranslation();
	const id = useId();
	if (!hasDecisionMaterial(material) && later.length === 0) return null;
	return (
		<section aria-labelledby={id} className="flex min-w-0 flex-col gap-3 border-t border-border pt-4">
			<h3 id={id} className="text-control font-semibold text-foreground">{t("decisions.material.label")}</h3>
			{material.decisions.length > 0 ? (
				<Group label={t("decisions.material.earlier")} labelShown>
					{material.decisions.map((id) => <EarlierDecisionRow key={id} callId={id} />)}
				</Group>
			) : null}
			{later.length > 0 ? (
				<Group label={t("decisions.material.later")} labelShown>
					{later.map((call) => <DecisionRow key={call.id} call={call} />)}
				</Group>
			) : null}
			{material.artifacts.length > 0 ? (
				<Group label={t("decisions.material.files")}>
					{material.artifacts.map((artifact) => host === undefined
						? <UnavailableArtifactRow key={artifact.href} name={artifact.name} />
						// Keyed by host as well, so reaching the machine mounts a fresh row on that host's hooks.
						: <ArtifactRow key={`${host}\n${artifact.href}`} href={artifact.href} name={artifact.name} host={host} ownerSessionId={ownerSessionId} />)}
				</Group>
			) : null}
			{material.pullRequests.length > 0 ? (
				<Group label={t("decisions.material.pullRequests")}>
					{material.pullRequests.map((url) => <PullRequestRow key={url} url={url} />)}
				</Group>
			) : null}
			{material.links.length > 0 ? (
				<Group label={t("decisions.links")}>
					{material.links.map((link) => <LinkRow key={`${link.label}:${link.url}`} link={link} />)}
				</Group>
			) : null}
		</section>
	);
}
