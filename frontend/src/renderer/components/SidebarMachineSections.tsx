import type { ComponentType, ReactNode } from "react";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { WorkspaceSummary } from "../types/workspace";
import { RemoteHostsSection } from "./RemoteHostsSection";

export function SidebarMachineSections({
	HiddenProjectsGroup,
	remoteHosts,
	listedRemoteWorkspaces,
	remoteFailedHostIds,
	renderRemoteProject,
	onRetryRemoteHosts,
	hiddenGroupWorkspaces,
	remoteHostLabels,
	projectAvatars,
	revealProject,
	isIconRail,
	children,
}: {
	HiddenProjectsGroup: ComponentType<{ hosts?: readonly RemoteHost[]; workspaces: readonly WorkspaceSummary[]; hostLabels: ReadonlyMap<string, string>; avatars: ReadonlyMap<string, string>; onShown?: (workspace: WorkspaceSummary) => void }>;
	remoteHosts: RemoteHost[];
	listedRemoteWorkspaces: WorkspaceSummary[];
	remoteFailedHostIds: string[];
	renderRemoteProject: (host: RemoteHost, workspace: WorkspaceSummary) => ReactNode;
	onRetryRemoteHosts: () => Promise<void> | void;
	hiddenGroupWorkspaces: readonly WorkspaceSummary[];
	remoteHostLabels: ReadonlyMap<string, string>;
	projectAvatars: ReadonlyMap<string, string>;
	revealProject: (projectId: string) => void;
	isIconRail: boolean;
	children: ReactNode;
}) {
	return (
		<>
			{children}
			<RemoteHostsSection
				hosts={remoteHosts}
				workspaces={listedRemoteWorkspaces}
				failedHostIds={remoteFailedHostIds}
				renderProject={renderRemoteProject}
				onRetry={onRetryRemoteHosts}
			/>
			{!isIconRail && hiddenGroupWorkspaces.length > 0 ? (
				<HiddenProjectsGroup
					hosts={remoteHosts}
					workspaces={hiddenGroupWorkspaces}
					hostLabels={remoteHostLabels}
					avatars={projectAvatars}
					onShown={(workspace) => {
						if (!workspace.hostId) revealProject(workspace.id);
					}}
				/>
			) : null}
		</>
	);
}
