import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Check, ChevronDown, CircleAlert, Copy, Loader2, RotateCw, Trash2 } from "@/components/app-icons";
import { Button } from "../ui/button";
import { cn } from "../../lib/utils";
import { ProseWithInlineImages } from "./ChatTimelineItems";
import { labelInlineImages } from "./messageAttachments";

/**
 * A sent message whose delivery was never confirmed, shown above the composer.
 * It keeps the box free: the person sees exactly what Retry would send, retries
 * it with the same delivery id, or discards it (with a short undo). New task asks by
 * itself whether the message started a task, so there it only waits.
 */
export function UnsentMessageStrip(props:
	| {
		discarded?: false;
		text: string;
		attachmentCount: number;
		/** Its staged pictures, drawn where their paths stand in the text; named instead while their host cannot be reached. */
		images?: { paths: string[]; sessionId: string; apiBaseUrl: string | undefined };
		/** What it holds when nothing was typed (its notes, say); its attachments are counted apart. */
		emptyText?: string;
		/** The retry is in flight. */
		sending: boolean;
		retryDisabled: boolean;
		onRetry: () => void;
		/** Absent where the message may have arrived, so it cannot be thrown away. */
		onDiscard?: () => void;
		/** Said instead of "Not sent". */
		label?: string;
		/** The app is finding out what became of it, so there is nothing to retry. */
		checking?: boolean;
	}
	| { discarded: true; onUndo: () => void; checking?: boolean },
) {
	const { t } = useTranslation();
	const [expanded, setExpanded] = useState(false);

	if (props.discarded) {
		return (
			<div className="overflow-hidden rounded-[var(--radius-chat-composer)] border border-border bg-surface" data-testid="unsent-message-strip" role="status">
				<div className="flex h-10 w-full min-w-0 items-center gap-2.5 px-3 text-xs text-muted-foreground">
					<Check aria-hidden="true" className="size-icon-sm shrink-0" />
					<span className="min-w-0 flex-1 truncate">{t(props.checking ? "newTask.checkDiscarded" : "chat.unsent.discarded")}</span>
					<Button type="button" variant="quiet" size="sm" onClick={props.onUndo}>{t("chat.unsent.undo")}</Button>
				</div>
			</div>
		);
	}

	const { text, attachmentCount, images, emptyText, sending, retryDisabled, onRetry, onDiscard, label, checking } = props;
	const waits = sending || checking;
	const discardLabel = t(checking ? "newTask.checkDiscard" : "chat.unsent.discard");
	const hasText = Boolean(text.trim());
	const preview = text.replace(/\s+/g, " ").trim() || emptyText || t("chat.unsent.attachmentsOnly");
	const withLabels = (shown: string) => labelInlineImages(shown, images?.paths ?? [], (index) => t("chat.image.numbered", { index }));
	// Drawn as the sent message draws it; Retry and Copy keep the text as written.
	const withPictures = (shown: string) => images?.apiBaseUrl === undefined
		? withLabels(shown)
		: <ProseWithInlineImages text={shown} attachments={images.paths} sessionId={images.sessionId} apiBaseUrl={images.apiBaseUrl} renderText={(plain) => plain} />;
	return (
		<div className="overflow-hidden rounded-[var(--radius-chat-composer)] border border-border bg-surface" data-testid="unsent-message-strip">
			<div className="flex h-10 w-full min-w-0 items-center gap-2.5 overflow-hidden pl-3 pr-1.5">
				{waits ? (
					<Loader2 aria-hidden="true" className="size-icon-sm shrink-0 animate-spin text-muted-foreground motion-reduce:animate-none" />
				) : (
					<CircleAlert aria-hidden="true" className="size-icon-sm shrink-0 text-status-needs-you" />
				)}
				<span className={cn("shrink-0 text-xs font-medium", waits ? "text-muted-foreground" : "text-status-needs-you")}>
					{checking ? t("newTask.checkingStarted") : sending ? t("chat.unsent.sending") : label ?? t("chat.unsent.label")}
				</span>
				{/* The padding keeps a picture's focus ring whole. Focus scrolls the line to a picture past its end, where
				    text-ellipsis draws nothing, so it is off until focus leaves and the line returns to its start. */}
				<p
					className={cn("-m-1 min-w-0 flex-1 truncate p-1 text-xs leading-relaxed focus-within:text-clip", sending ? "text-muted-foreground" : "text-foreground")}
					title={expanded ? undefined : withLabels(text)}
					onBlur={(event) => { event.currentTarget.scrollLeft = 0; }}
				>
					{expanded ? checking ? null : t("chat.unsent.retryHint") : withPictures(preview)}
				</p>
				{sending ? null : (
					<div className="flex shrink-0 items-center gap-0.5 whitespace-nowrap">
						<Button
							type="button"
							variant="quiet"
							size="icon-sm"
							onClick={() => setExpanded((open) => !open)}
							aria-expanded={expanded}
							aria-label={t(expanded ? "chat.unsent.collapse" : "chat.unsent.expand")}
							title={t(expanded ? "chat.unsent.collapse" : "chat.unsent.expand")}
						>
							<ChevronDown aria-hidden="true" className={cn("size-icon-sm shrink-0 transition-transform duration-normal motion-reduce:transition-none", expanded && "rotate-180")} />
						</Button>
						{checking ? null : <Button type="button" variant="quiet" size="sm" disabled={retryDisabled} onClick={onRetry} title={t("chat.unsent.retryHint")} className="gap-1.5">
							<RotateCw aria-hidden="true" className="size-icon-sm shrink-0" />
							{t("chat.unsent.retry")}
						</Button>}
						{onDiscard ? (
							<Button
								type="button"
								variant="destructive-ghost"
								size="icon-sm"
								onClick={onDiscard}
								aria-label={discardLabel}
								title={discardLabel}
							>
								<Trash2 aria-hidden="true" className="size-icon-sm shrink-0" />
							</Button>
						) : null}
					</div>
				)}
			</div>
			{expanded && !sending ? (
				<div className="border-t border-border">
					{/* A message with nothing typed (notes alone) says what it holds instead. */}
					{hasText
						? <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words px-3 py-2.5 font-mono text-xs leading-relaxed text-muted-foreground">{withPictures(text)}</pre>
						: <p className="px-3 py-2.5 text-xs leading-relaxed text-muted-foreground">{preview}</p>}
					<div className="flex items-center justify-between px-3 pb-2 text-xs text-muted-foreground">
						<span>{attachmentCount > 0 ? t("chat.unsent.attachments", { count: attachmentCount }) : null}</span>
						{hasText ? (
							<Button type="button" variant="quiet" size="sm" onClick={() => void navigator.clipboard?.writeText(text)} className="gap-1.5">
								<Copy aria-hidden="true" className="size-icon-sm shrink-0" />
								{t("chat.unsent.copy")}
							</Button>
						) : null}
					</div>
				</div>
			) : null}
		</div>
	);
}
