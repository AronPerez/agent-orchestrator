import { useBlocker, useNavigate } from "@tanstack/react-router";
import { useCallback, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight } from "@/components/app-icons";
import { DecisionCallPanel } from "./DecisionCallPanel";
import { DecisionDraftScope, DiscardDraftDialog } from "./DecisionDraftScope";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog";

/**
 * Where a request to leave the open call wants to go: another call, the Decisions page, away, or
 * wherever a navigation started inside the call (a link to a session, a file, another decision) goes.
 */
type Leave =
	| { kind: "call"; id: string }
	| { kind: "page" }
	| { kind: "close" }
	| { kind: "navigate"; settle: (leave: boolean) => void };

/**
 * A decision call laid over whatever the person was doing, opened from the
 * bell. It holds the same view the Decisions page shows, steps through the
 * calls that wait, and after an answer moves on to the next one, closing
 * after the last. Leaving a call whose note was not sent asks first.
 */
export function DecisionCallOverlay({
	waitingIds,
	openId,
	onOpenIdChange,
	returnFocus,
}: {
	/** The calls that wait, longest-waiting first, that this computer can open. */
	waitingIds: readonly string[];
	/** The call showing; undefined closes the overlay. */
	openId: string | undefined;
	onOpenIdChange: (id: string | undefined) => void;
	/** Where focus goes when the overlay closes. */
	returnFocus: RefObject<HTMLElement | null>;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const hasDraft = useRef(false);
	const [asking, setAsking] = useState<Leave | undefined>(undefined);
	const position = openId === undefined ? -1 : waitingIds.indexOf(openId);
	// Once answered, a call is no longer among those that wait: "next" is then the first still waiting.
	const previous = position > 0 ? waitingIds[position - 1] : undefined;
	const next = position >= 0 ? waitingIds[position + 1] : waitingIds.find((id) => id !== openId);

	const go = useCallback((leave: Leave) => {
		hasDraft.current = false;
		if (leave.kind === "call") {
			onOpenIdChange(leave.id);
			return;
		}
		onOpenIdChange(undefined);
		if (leave.kind === "page" && openId) void navigate({ to: "/decisions", search: { view: "needs", call: openId } });
		if (leave.kind === "navigate") leave.settle(true);
	}, [navigate, onOpenIdChange, openId]);
	const leave = useCallback((target: Leave) => {
		if (hasDraft.current) setAsking(target);
		else go(target);
	}, [go]);
	// A navigation while the call is open, from a link inside it or from anywhere else, leaves the call first, so
	// its page never opens behind the overlay. Unsent text asks as the overlay's own buttons do; Cancel stays.
	const shouldBlockNavigation = useCallback(({ action }: { action: string }): boolean | Promise<boolean> => {
		// The page behind tidying its own address (a replace, such as the Decisions page settling its view) is not the
		// person leaving the call: the overlay and its text stay.
		if (action === "REPLACE") return false;
		if (!hasDraft.current) {
			go({ kind: "close" });
			return false;
		}
		return new Promise<boolean>((resolve) => setAsking({ kind: "navigate", settle: (leaving) => resolve(!leaving) }));
	}, [go]);
	// After an answer the next waiting call takes this one's place; after the last one the overlay closes.
	const moveOn = useCallback(() => {
		const after = waitingIds.find((id) => id !== openId);
		go(after ? { kind: "call", id: after } : { kind: "close" });
	}, [go, openId, waitingIds]);

	return (
		<>
			{openId !== undefined ? <LeaveOnNavigation shouldBlock={shouldBlockNavigation} /> : null}
			<Dialog open={openId !== undefined} onOpenChange={(open) => { if (!open) leave({ kind: "close" }); }}>
				<DialogContent
					showCloseButton={false}
					aria-describedby={undefined}
					className="h-[min(52rem,calc(100vh-4rem))] max-w-[61rem] gap-0 overflow-hidden p-0 sm:w-[calc(100vw-4rem)]"
					onCloseAutoFocus={(event) => {
						event.preventDefault();
						returnFocus.current?.focus();
					}}
				>
					<div className="flex h-10 shrink-0 items-center gap-1 border-b border-border pl-4 pr-2">
						{/* It names the dialog; the call's own title stays its one heading. */}
						<DialogTitle asChild>
							<p className="mr-auto text-sm font-medium text-muted-foreground">
								{position >= 0 ? t("decisions.overlay.position", { index: position + 1, count: waitingIds.length }) : t("decisions.panelLabel")}
							</p>
						</DialogTitle>
						<Button type="button" size="icon-sm" variant="quiet" aria-label={t("decisions.overlay.previous")} disabled={!previous} onClick={() => previous && leave({ kind: "call", id: previous })}>
							<ChevronLeft aria-hidden="true" />
						</Button>
						<Button type="button" size="icon-sm" variant="quiet" aria-label={t("decisions.overlay.next")} disabled={!next} onClick={() => next && leave({ kind: "call", id: next })}>
							<ChevronRight aria-hidden="true" />
						</Button>
						<Button type="button" size="sm" variant="quiet" onClick={() => leave({ kind: "page" })}>{t("decisions.overlay.openOnPage")}</Button>
						<CloseButton aria-label={t("decisions.close")} size="icon-sm" onClick={() => leave({ kind: "close" })} />
					</div>
					{openId ? (
						<div className="min-h-0 flex-1">
							<DecisionDraftScope key={openId} onDraftChange={(dirty) => { hasDraft.current = dirty; }}>
								<DecisionCallPanel callId={openId} layout="page" onAnswered={moveOn} />
							</DecisionDraftScope>
						</div>
					) : null}
				</DialogContent>
			</Dialog>
			<DiscardDraftDialog
				open={asking !== undefined}
				onConfirm={() => { if (asking) go(asking); }}
				onOpenChange={(open) => {
					if (open) return;
					// Cancelled: a navigation waiting on the answer does not happen. (After a confirm it has already gone.)
					if (asking?.kind === "navigate") asking.settle(false);
					setAsking(undefined);
				}}
			/>
		</>
	);
}

/** Holds a navigation while a call is open, so the overlay can leave first; mounted only while one is. */
function LeaveOnNavigation({ shouldBlock }: { shouldBlock: (navigation: { action: string }) => boolean | Promise<boolean> }) {
	useBlocker({ shouldBlockFn: shouldBlock, enableBeforeUnload: false });
	return null;
}
