import { createContext, useCallback, useContext, useId, useLayoutEffect, useRef, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ConfirmDialog } from "./ConfirmDialog";

type ReportDraft = (formId: string, dirty: boolean) => void;

const DecisionDraftContext = createContext<ReportDraft | undefined>(undefined);

/**
 * Gathers whether any form of one decision holds text that has not been sent,
 * and tells its owner when that changes. The Decisions page uses it to ask
 * before closing a tab that would throw such text away.
 */
export function DecisionDraftScope({ onDraftChange, children }: { onDraftChange: (dirty: boolean) => void; children: ReactNode }) {
	const dirtyForms = useRef(new Set<string>());
	const latest = useRef(onDraftChange);
	latest.current = onDraftChange;
	const report = useCallback<ReportDraft>((formId, dirty) => {
		const before = dirtyForms.current.size > 0;
		if (dirty) dirtyForms.current.add(formId);
		else dirtyForms.current.delete(formId);
		const after = dirtyForms.current.size > 0;
		if (before !== after) latest.current(after);
	}, []);
	return <DecisionDraftContext.Provider value={report}>{children}</DecisionDraftContext.Provider>;
}

/**
 * A form says whether it holds unsent text. Outside a scope this does nothing.
 * It reports as soon as the form has updated, before the next key is handled,
 * so closing right after typing still knows there is text to lose.
 */
export function useDecisionDraft(dirty: boolean): void {
	const report = useContext(DecisionDraftContext);
	const formId = useId();
	useLayoutEffect(() => {
		report?.(formId, dirty);
	}, [report, formId, dirty]);
	// A form that goes away, sent or not, no longer holds anything.
	useLayoutEffect(() => () => report?.(formId, false), [report, formId]);
}

/** Asks before closing a decision whose unsent text would be lost; Cancel takes focus so a repeated Enter keeps it. */
export function DiscardDraftDialog({ open, onConfirm, onOpenChange, onCloseAutoFocus }: {
	open: boolean;
	onConfirm: () => void;
	onOpenChange: (open: boolean) => void;
	onCloseAutoFocus?: (event: Event) => void;
}) {
	const { t } = useTranslation();
	return (
		<ConfirmDialog
			open={open}
			title={t("decisions.tabs.discardTitle")}
			description={t("decisions.tabs.discardBody")}
			confirmLabel={t("decisions.tabs.discardConfirm")}
			destructive
			initialFocus="cancel"
			// The prompt's own confirm button does not close it; the choice is made, so it closes here.
			onConfirm={() => {
				onConfirm();
				onOpenChange(false);
			}}
			onOpenChange={onOpenChange}
			onCloseAutoFocus={onCloseAutoFocus}
		/>
	);
}
