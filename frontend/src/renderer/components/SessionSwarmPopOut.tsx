import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useIsMobile } from "../hooks/use-mobile";
import { usePopOutDialog } from "../hooks/usePopOutDialog";
import { useWindowFullScreen } from "../hooks/useWindowFullScreen";
import { hidesShellTopbar } from "../lib/platform";
import { cn } from "../lib/utils";

/** The maximized swarm: the frame a maximized Files has, over the whole app. */
export function SessionSwarmPopOut({ children, onClose }: { children: React.ReactNode; onClose: () => void }) {
	const { t } = useTranslation();
	const isNativeFullScreen = useWindowFullScreen();
	const macWindowed = hidesShellTopbar() && !isNativeFullScreen;
	const dialogProps = usePopOutDialog<HTMLDivElement>(onClose);
	// There is no room for two columns, and the panel fills a window this narrow.
	const narrow = useIsMobile();
	useEffect(() => {
		if (narrow) onClose();
	}, [narrow, onClose]);
	return (
		<div {...dialogProps} aria-label={t("swarm.marker")} className={cn("files-popout-overlay outline-none", macWindowed && "files-popout-overlay--mac-windowed")}>
			<div aria-hidden="true" className="files-popout-backdrop" />
			<div className="files-popout-frame">{children}</div>
		</div>
	);
}
