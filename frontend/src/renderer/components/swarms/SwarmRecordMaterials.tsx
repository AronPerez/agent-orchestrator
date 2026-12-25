import { useQuery } from "@tanstack/react-query";
import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { useAllArtifacts } from "../../hooks/useAllArtifacts";
import { useSessionScmSummary } from "../../hooks/useSessionScmSummary";
import { artifactContentUrl } from "../../lib/artifact-content-url";
import type { ArtifactRow } from "../../lib/artifacts";
import { fileMediaKind } from "../../lib/file-media";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import { samePRUrl } from "../../lib/pr-display";
import type { WorkspaceSession } from "../../types/workspace";
import { FileText, GitPullRequest } from "../app-icons";
import { ArtifactPreviewModal } from "../ArtifactPreviewModal";
import { PRFiles } from "../PRFiles";
import { ProductExternalLink } from "../ProductExternalLink";
import { Button } from "../ui/button";
import type { SwarmPull } from "./swarm-history";

/** A file longer than this opens in the preview window instead of inline. */
const INLINE_LIMIT = 500_000;

type SwarmFile = { sessionId: string; worker: string; path: string };

const swarmFileKey = (file: SwarmFile) => `file:${file.sessionId}:${file.path}`;
const swarmPullKey = (pull: SwarmPull) => `pull:${pull.sessionId}:${pull.url}`;

/** Which one file or diff stands open in the page. */
type OpenMaterial = { openKey?: string; setOpenKey: (key: string | undefined) => void };

export function SwarmSection({ title, aside, children }: { title: string; aside?: ReactNode; children: ReactNode }) {
	return (
		<section aria-label={title} className="mt-6">
			<div className="flex flex-wrap items-baseline justify-between gap-2">
				<h3 className="text-control font-medium text-foreground">{title}</h3>
				{aside}
			</div>
			{children}
		</section>
	);
}

function MaterialRow({ icon, name, worker, action }: { icon: ReactNode; name: string; worker: string; action: ReactNode }) {
	return (
		<div className="flex items-center gap-2.5 py-2">
			{icon}
			<div className="min-w-0 flex-1">
				<div className="text-sm text-foreground wrap-anywhere">{name}</div>
				<div className="text-xs text-muted-foreground wrap-anywhere">{worker}</div>
			</div>
			{action}
		</div>
	);
}

export function SwarmRecordFiles({ files, hostId, projectName, openKey, setOpenKey }: { files: SwarmFile[]; hostId?: HostId; projectName: string } & OpenMaterial) {
	const { t } = useTranslation();
	const { groups, pending } = useAllArtifacts();
	const [preview, setPreview] = useState<ArtifactRow | null>(null);
	const rows = groups.flatMap((group) => group.rows);
	const artifactOf = ({ sessionId, path }: SwarmFile) =>
		rows.find((row) => row.sessionId === sessionId && row.hostId === hostId && (row.path === path || row.previousPaths?.includes(path)));

	return (
		<SwarmSection title={t("decisions.material.files")}>
			{files.map((file) => {
				const key = swarmFileKey(file);
				const artifact = artifactOf(file);
				const open = openKey === key;
				// A page or a picture is not words to print.
				const windowed = artifact ? artifact.kind === "html" || Boolean(fileMediaKind(artifact.path)) : false;
				return (
					<div key={key}>
						<MaterialRow
							action={
								artifact ? (
									<Button
										aria-expanded={windowed ? undefined : open}
										data-swarm-open={key}
										onClick={() => (windowed ? setPreview(artifact) : setOpenKey(open ? undefined : key))}
										size="sm"
										variant="secondary"
									>
										{open ? t("common.close") : t("decisions.material.openFile")}
									</Button>
								) : pending ? null : (
									<span className="text-xs text-muted-foreground">{t("swarms.fileUnavailable")}</span>
								)
							}
							icon={<FileText aria-hidden="true" className="size-icon-md shrink-0 text-muted-foreground" />}
							name={file.path}
							worker={file.worker}
						/>
						{open && artifact ? (
							<SwarmFileText
								artifact={artifact}
								hostId={hostId}
								onNotText={() => {
									setOpenKey(undefined);
									setPreview(artifact);
								}}
							/>
						) : null}
					</div>
				);
			})}
			<ArtifactPreviewModal artifact={preview} onClose={() => setPreview(null)} projectName={projectName} />
		</SwarmSection>
	);
}

/** The file's words; null when it turns out not to be a text file that fits. */
async function readText(url: string): Promise<string | null> {
	const response = await fetch(url);
	if (!response.ok) throw new AoError("SWARM_FILE_UNREADABLE", "swarm file unreadable");
	const blob = await response.blob();
	if (blob.size > INLINE_LIMIT) return null;
	const text = await blob.text();
	return text.includes("\u0000") ? null : text;
}

function SwarmFileText({ artifact, hostId, onNotText }: { artifact: ArtifactRow; hostId?: HostId; onNotText: () => void }) {
	const { t } = useTranslation();
	const url = artifactContentUrl(artifact.sessionId, artifact.path, artifact.rawUrl, undefined, hostId);
	const text = useQuery({
		queryKey: ["swarm-file", hostId ?? LOCAL_HOST, artifact.sessionId, artifact.path, artifact.updatedAt],
		enabled: Boolean(url),
		retry: false,
		queryFn: () => readText(url!),
	});
	const notText = text.data === null;
	useEffect(() => {
		if (notText) onNotText();
	}, [notText, onNotText]);
	if (!url || text.isError) return <p className="text-xs text-muted-foreground">{t("swarms.fileUnavailable")}</p>;
	if (typeof text.data !== "string") return null;
	return (
		<pre aria-label={artifact.path} className="max-h-96 overflow-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap text-foreground wrap-anywhere" tabIndex={0}>
			{text.data}
		</pre>
	);
}

export function SwarmRecordPulls({
	pulls,
	hostId,
	offline,
	sessions,
	openKey,
	setOpenKey,
}: { pulls: SwarmPull[]; hostId?: HostId; offline: boolean; sessions: ReadonlyMap<string, WorkspaceSession> } & OpenMaterial) {
	const { t } = useTranslation();
	return (
		<SwarmSection title={t("decisions.material.pullRequests")}>
			{pulls.map((pull) => (
				<PullRow
					hostId={hostId}
					key={swarmPullKey(pull)}
					offline={offline}
					open={openKey === swarmPullKey(pull)}
					pull={pull}
					session={sessions.get(pull.sessionId)}
					setOpenKey={setOpenKey}
				/>
			))}
		</SwarmSection>
	);
}

/**
 * "View diff" where the changes can be read here; otherwise a labelled link to
 * GitHub. Both reads happen as the page opens, so the label is right before a press.
 */
function PullRow({
	pull,
	session,
	hostId,
	offline,
	open,
	setOpenKey,
}: {
	pull: SwarmPull;
	session?: WorkspaceSession;
	hostId?: HostId;
	offline: boolean;
	open: boolean;
	setOpenKey: (key: string | undefined) => void;
}) {
	const { t } = useTranslation();
	const readable = Boolean(session) && !offline;
	const summary = useSessionScmSummary(session?.id, readable, undefined, false, hostId);
	const pr = summary.data?.prs.find((candidate) => samePRUrl(candidate.url, pull.url));
	// Another session may have claimed it since, or its commits may be gone.
	const changes = useQuery({
		queryKey: ["swarm-pr-files", hostId ?? LOCAL_HOST, pull.sessionId, pull.url],
		enabled: readable && Boolean(pr),
		retry: false,
		queryFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/pr/{prNumber}/files", {
				params: { path: { sessionId: pull.sessionId, prNumber: pr!.number }, query: { sourceUrl: pr!.url } },
			});
			if (error || !data) throw new AoError("SWARM_DIFF_UNREADABLE", "swarm diff unreadable");
			return true;
		},
	});
	const key = swarmPullKey(pull);
	const canRead = readable && pr !== undefined && changes.isSuccess;
	const checking = readable && (summary.isLoading || changes.isLoading);
	return (
		<div>
			<MaterialRow
				action={
					canRead ? (
						<Button aria-expanded={open} data-swarm-open={key} onClick={() => setOpenKey(open ? undefined : key)} size="sm" variant="secondary">
							{open ? t("common.close") : t("swarms.viewDiff")}
						</Button>
					) : checking ? null : (
						<Button asChild size="sm" variant="secondary">
							<ProductExternalLink href={pull.url}>{t("pr.comments.openOnProvider")}</ProductExternalLink>
						</Button>
					)
				}
				icon={<GitPullRequest aria-hidden="true" className="size-icon-md shrink-0 text-muted-foreground" />}
				name={pull.name}
				worker={pull.worker}
			/>
			{open && canRead ? (
				<div className="flex h-120 min-h-0 flex-col overflow-hidden rounded-md border border-border">
					<PRFiles hostId={hostId} pr={pr} session={session!} />
				</div>
			) : null}
		</div>
	);
}
