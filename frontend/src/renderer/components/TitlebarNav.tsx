import { useCanGoBack, useRouter } from "@tanstack/react-router";
import { ArrowLeft, ArrowRight, PanelLeft } from "@/components/app-icons";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useLeftSidebarV2Enabled } from "../lib/left-sidebar-v2";
import { isLinuxPlatform, isMacPlatform } from "../lib/platform";
import { sidebarIsVisible, useUiStore } from "../stores/ui-store";
import type { AppShortcutId } from "../../shared/shortcuts";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

const isMac = isMacPlatform();
const isLinux = isLinuxPlatform();
const noDragStyle = isMac
  ? ({ WebkitAppRegion: "no-drag" } as React.CSSProperties)
  : undefined;

// Sidebar chrome cluster (sidebar toggle + history arrows). It stays fixed while
// the sidebar expands or collapses. macOS pins it beside the traffic lights;
// Linux has no traffic lights, so it sits at the sidebar's top-left. (Windows
// keeps these controls in its own titlebar.)
// The installed router has no useCanGoForward, and deriving one as
// `__TSR_index < history.length - 1` (the upstream hook's approach) is wrong
// here: window.history.length also counts entries the router never created —
// the WebContents' initial blank entry, pre-router loads — so the tip of the
// stack still reads as "forward available" and the arrow no-ops. Instead,
// track the highest router index reachable on the live stack: a PUSH discards
// the forward entries (the new index is the tip); BACK/FORWARD/GO only move
// within it. After a mid-stack reload the tip resets to the current entry —
// forward greys out rather than dangle on entries we can no longer see.
export function useCanGoForward(): boolean {
  const router = useRouter();
  const [canGoForward, setCanGoForward] = useState(false);
  useEffect(() => {
    let tip = router.history.location.state.__TSR_index;
    return router.history.subscribe(({ location, action }) => {
      const index = location.state.__TSR_index;
      tip = action.type === "PUSH" ? index : Math.max(tip, index);
      setCanGoForward(index < tip);
    });
  }, [router]);
  return canGoForward;
}

/** Stable, so a re-render never puts back the default over the measured left. */
const V2_TOGGLE_FALLBACK_STYLE = { left: "calc(var(--sidebar-width) - 40px)" } as const;

export function TitlebarNav({
  onBack,
  isFullScreen = false,
  zoomFactor = 1,
}: {
  onBack?: () => void;
  isFullScreen?: boolean;
  zoomFactor?: number;
}) {
  const { t } = useTranslation();
  const toggleSidebar = useUiStore((state) => state.toggleSidebar);
  // Left sidebar v2 draws its own top row.
  const leftSidebarV2 = useLeftSidebarV2Enabled();
  const isSidebarOpen = useUiStore(sidebarIsVisible);
  const router = useRouter();
  const canGoBack = useCanGoBack();
  const canGoForward = useCanGoForward();
  // The brand and the arrows swap instantly with the sidebar toggle.
  const showBrand = isSidebarOpen;
  // The sidebar's minimum width is measured from the brand label. Nudge the
  // sidebar's resize re-clamp so a stored or default width narrower than the
  // label grows to fit it. The label stays mounted while the sidebar is shut,
  // so after its first showing only fullscreen and zoom can move it. A
  // synthetic resize on every sidebar toggle woke every resize listener in the
  // app at the toggle's start. A fullscreen or zoom change while the sidebar is
  // shut is kept for the next opening, so the width never stays at the old fit.
  const brandNudged = useRef(false);
  const reclampPending = useRef(false);
  useEffect(() => {
    if (!showBrand || (brandNudged.current && !reclampPending.current)) return;
    brandNudged.current = true;
    reclampPending.current = false;
    window.dispatchEvent(new Event("resize"));
  }, [showBrand]);
  const chromeKey = `${isFullScreen}:${zoomFactor}`;
  const lastChromeKey = useRef(chromeKey);
  useEffect(() => {
    if (lastChromeKey.current === chromeKey) return;
    lastChromeKey.current = chromeKey;
    if (showBrand) window.dispatchEvent(new Event("resize"));
    else reclampPending.current = true;
    // showBrand is read, not a trigger: a sidebar toggle must not nudge.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [chromeKey]);

  // The sidebar's width variable is written to the sidebar's own elements, not
  // to this row, so v2's toggle reads the sidebar's width from the element. It
  // writes its own left straight from the observer, not through React state: the
  // observer runs in the frame the sidebar resized, before paint, so the toggle
  // moves in that frame instead of a render behind the drag.
  const v2NavRef = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    if (!leftSidebarV2 || !isSidebarOpen) return;
    const nav = v2NavRef.current;
    const sidebar = document.querySelector<HTMLElement>('[data-slot="sidebar-container"]');
    if (!nav || !sidebar) return;
    const place = (width: number) => {
      if (width > 0) nav.style.left = `${Math.round(width) - 40}px`;
    };
    place(sidebar.offsetWidth);
    // The observer's own size, so a drag forces no extra layout read.
    const observer = new ResizeObserver((entries) => {
      place(entries[0]?.borderBoxSize?.[0]?.inlineSize ?? sidebar.offsetWidth);
    });
    observer.observe(sidebar);
    return () => observer.disconnect();
  }, [leftSidebarV2, isSidebarOpen]);

  if (!isMac && !isLinux) return null;
  // Native fullscreen changes only the horizontal traffic-light reserve.
  // Sidebar and route state must never move the navigation centerline.
  const leftClass = !isMac
    ? isSidebarOpen
      ? "left-titlebar-cluster-left-linux"
      : "left-titlebar-cluster-left-linux-panel"
    : isFullScreen
      ? "left-titlebar-cluster-left-fullscreen"
      : "left-titlebar-cluster-left";
  // top-0 plus the traffic-light row height puts this row on the native
  // buttons' centreline; fullscreen has no frame, so it uses the flush row.
  const topClass = isMac ? "top-0" : "top-0.75";
  const heightClass = isMac ? "h-traffic-light-clearance" : "h-toolbar";

  // Left sidebar v2, open: only the toggle, lined up over the sidebar's Search
  // button (the sidebar header's 12px inset, then the 28px button). The arrows
  // wait for the sidebar to shut. Until the sidebar is measured it sits at the
  // default width.
  if (leftSidebarV2 && isSidebarOpen) {
    return (
      <nav
        aria-label={t("shell.titlebarNavLabel")}
        className={`fixed ${topClass} z-titlebar flex ${heightClass} items-center`}
        data-slot="titlebar-nav"
        ref={v2NavRef}
        // Until the sidebar is measured; the effect above then owns it.
        style={V2_TOGGLE_FALLBACK_STYLE}
      >
        <TitlebarButton label={t("shell.collapseSidebar")} onClick={toggleSidebar} shortcut="toggle-sidebar">
          <PanelLeft className="size-icon-md" aria-hidden="true" />
        </TitlebarButton>
      </nav>
    );
  }

  return (
    <nav
      aria-label={t("shell.titlebarNavLabel")}
      className={`fixed ${topClass} ${leftClass} z-titlebar flex ${heightClass} items-center gap-1`}
      data-slot="titlebar-nav"
    >
      <TitlebarButton
        label={
          isSidebarOpen ? t("shell.collapseSidebar") : t("shell.expandSidebar")
        }
        onClick={toggleSidebar}
        shortcut="toggle-sidebar"
      >
        <PanelLeft className="size-icon-md" aria-hidden="true" />
      </TitlebarButton>
      <div className="flex items-center gap-1" data-slot="titlebar-history">
        <TitlebarButton
          disabled={!onBack && !canGoBack}
          label={t("titlebar.goBack")}
          onClick={onBack ?? (() => router.history.back())}
          shortcut="history-back"
        >
          <ArrowLeft className="size-icon-md" aria-hidden="true" />
        </TitlebarButton>
        <TitlebarButton
          disabled={!canGoForward}
          label={t("titlebar.goForward")}
          onClick={() => router.history.forward()}
          shortcut="history-forward"
        >
          <ArrowRight className="size-icon-md" aria-hidden="true" />
        </TitlebarButton>
      </div>
    </nav>
  );
}

function TitlebarButton({
  label,
  shortcut,
  disabled,
  tabIndex,
  onClick,
  children,
}: {
  label: string;
  shortcut: AppShortcutId;
  disabled?: boolean;
  tabIndex?: number;
  onClick: () => void;
  children: React.ReactNode;
}) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="inline-flex">
          <Button
            aria-label={label}
            aria-disabled={disabled || undefined}
            className="disabled:opacity-55"
            disabled={disabled}
            onClick={onClick}
            size="icon-sm"
            style={noDragStyle}
            tabIndex={tabIndex}
            type="button"
            variant="quiet"
          >
            {children}
          </Button>
        </span>
      </TooltipTrigger>
      <TooltipContent shortcut={shortcut} side="bottom">{label}</TooltipContent>
    </Tooltip>
  );
}
