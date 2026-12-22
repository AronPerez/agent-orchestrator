import { useCallback, useEffect, useState, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { useResizable } from "../hooks/useResizable";
import { DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY } from "../lib/decision-needs-list";
import { cn } from "../lib/utils";
import { ResizeHandle } from "./ResizeHandle";

/** The list's limits beside a request. */
const MIN_WIDTH_PX = 280;
const MAX_SHARE = 0.55;
/** 40% until someone drags it, inside the same limits (280px and 55%). */
const LIST_WIDTH_CLASS = "w-(--decision-needs-list-w,40%) min-w-70 max-w-11/20";
/** The folded list: 48px, just its button. */
const STRIP_WIDTH_CLASS = "w-12";

/**
 * The Needs you list's side of the page. Alone it fills the page; beside a
 * request it is dragged to a width, or folded to a strip that holds only its
 * button. The list and the button stay mounted through all of it, so the list
 * keeps its place and the button keeps focus.
 */
export function DecisionNeedsYouPane({
	paneRef,
	hidden,
	beside,
	collapsed,
	toggle,
	children,
}: {
	paneRef: RefObject<HTMLElement | null>;
	hidden: boolean;
	/** A request shows next to the list. */
	beside: boolean;
	/** The person folded the list away; it counts only beside a request. */
	collapsed: boolean;
	/** The button that hides and shows the list. */
	toggle: ReactNode;
	children: ReactNode;
}) {
	const strip = beside && collapsed;
	const maxWidth = useCallback(() => {
		const split = paneRef.current?.parentElement?.clientWidth;
		return split ? Math.max(MIN_WIDTH_PX, split * MAX_SHARE) : Number.POSITIVE_INFINITY;
	}, [paneRef]);
	const getCssTargets = useCallback(() => [paneRef.current], [paneRef]);
	const { onDoubleClick, onKeyDown, onPointerDown, reclamp } = useResizable({
		cssVar: "--decision-needs-list-w",
		getCssTargets,
		storageKey: DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY,
		min: MIN_WIDTH_PX,
		max: maxWidth,
		edge: "right",
		reclampOnWindowResize: true,
		bestEffortStorage: true,
	});
	return (
		<main
			ref={paneRef}
			hidden={hidden}
			className={cn(
				"relative flex min-h-0 flex-col",
				beside ? "shrink-0 border-r border-border" : "min-w-0 flex-1",
				beside && (strip ? STRIP_WIDTH_CLASS : LIST_WIDTH_CLASS),
			)}
		>
			{beside ? <div className={cn("flex h-9 shrink-0 items-center border-b border-border px-2", strip ? "justify-center" : "justify-end")}>{toggle}</div> : null}
			{/*
			 * w-full looks the same as none. It is there because the browser corrects a scroller's place when its
			 * rows rewrap, except when the scroller's own width changed, and the pane's does not count. That
			 * correction would move the list before it notes the place to return to when the request closes.
			 */}
			<div hidden={strip} className={cn("min-h-0 flex-1 overflow-auto overscroll-contain", beside && "w-full")}>{children}</div>
			{beside && !strip ? <Divider paneRef={paneRef} maxWidth={maxWidth} onRoomChange={reclamp} onDoubleClick={onDoubleClick} onKeyDown={onKeyDown} onPointerDown={onPointerDown} /> : null}
		</main>
	);
}

/** The pane's right edge, for the pointer and the arrow keys. It says the width as it is drawn. */
function Divider({ paneRef, maxWidth, onRoomChange, ...handlers }: {
	paneRef: RefObject<HTMLElement | null>;
	maxWidth: () => number;
	/** The page or the list changed size, as when the sidebar closes. */
	onRoomChange: () => void;
} & Pick<ReturnType<typeof useResizable>, "onDoubleClick" | "onKeyDown" | "onPointerDown">) {
	const { t } = useTranslation();
	const [width, setWidth] = useState({ now: MIN_WIDTH_PX, max: MIN_WIDTH_PX });
	// Not a layout effect: the pane around this has its ref only once the whole page is in place.
	useEffect(() => {
		const pane = paneRef.current;
		if (!pane?.parentElement || typeof ResizeObserver === "undefined") return undefined;
		const observer = new ResizeObserver(() => {
			onRoomChange();
			const now = Math.round(pane.getBoundingClientRect().width);
			const max = Math.round(maxWidth());
			if (now > 0 && Number.isFinite(max)) setWidth((last) => (last.now === now && last.max === max ? last : { now, max }));
		});
		observer.observe(pane);
		observer.observe(pane.parentElement);
		return () => observer.disconnect();
	}, [maxWidth, onRoomChange, paneRef]);
	return (
		<ResizeHandle
			// From the border outwards: the list keeps every pixel of its scrollbar.
			className="-right-(--size-resize-handle)"
			edge={() => paneRef.current}
			side="right"
			keyboard
			aria-label={t("decisions.needsYou.resizeList")}
			aria-valuemin={MIN_WIDTH_PX}
			aria-valuemax={width.max}
			aria-valuenow={width.now}
			{...handlers}
		/>
	);
}
