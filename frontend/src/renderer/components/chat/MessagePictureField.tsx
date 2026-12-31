import { forwardRef, useContext, useImperativeHandle, useLayoutEffect, useMemo, useRef } from "react";
import { useTranslation } from "react-i18next";
import { useLatestCallback } from "../../hooks/useStable";
import { originalAttachmentName } from "../../lib/chat-attachment-names";
import { sessionUiKey } from "../../lib/hosts";
import { ChatHostId } from "./ChatTimelineItems";
import { ComposerEditor, type ComposerEditorHandle, type ComposerEditorSnapshot } from "./ComposerEditor";
import { attachmentName, attachmentURL, splitInlineImagePaths } from "./messageAttachments";

/** Whether a message's words hold one of its own pictures. */
export function holdsPicture(body: string, images: readonly string[]): boolean {
	return splitInlineImagePaths(body, (path) => images.includes(path)).some((segment) => segment.path !== undefined);
}

export type MessagePictureFieldHandle = {
	focus(): void;
	/** The text as it is now: onChange reports what was typed a moment later. */
	text(): string | undefined;
};

/**
 * The text of a sent message being edited, with its pictures drawn where they sit
 * in the words. A picture is one piece: it can be deleted, not half edited. What
 * comes out is the text as it was written, with each picture's path in its place.
 */
export const MessagePictureField = forwardRef<MessagePictureFieldHandle, {
	/** Read when `revision` changes; what is typed goes out through onChange. */
	text: string;
	revision: number;
	images: string[];
	sessionId: string;
	apiBaseUrl: string | null;
	describedBy?: string;
	readOnly: boolean;
	onChange: (text: string) => void;
	onCancel: () => void;
	onSubmit: (text: string) => void;
}>(function MessagePictureField({ text, revision, images, sessionId, apiBaseUrl, describedBy, readOnly, onChange, onCancel, onSubmit }, ref) {
	const { t } = useTranslation();
	const editor = useRef<ComposerEditorHandle>(null);
	const root = useRef<HTMLDivElement>(null);
	const written = useRef(text);
	const chat = sessionUiKey(sessionId, useContext(ChatHostId));
	const imageKey = images.join("\n");
	const drawn = useMemo(() => {
		return imageKey.split("\n").map((path) => ({
			path,
			name: originalAttachmentName(path, chat) ?? attachmentName(path),
			src: apiBaseUrl === null ? undefined : attachmentURL(apiBaseUrl, sessionId, path),
		}));
	}, [apiBaseUrl, chat, imageKey, sessionId]);

	useImperativeHandle(ref, () => ({
		focus: () => editor.current?.focus(),
		text: () => editor.current?.getSnapshot().text,
	}), []);

	const opened = useRef(false);
	useLayoutEffect(() => {
		const focus = opened.current ? Boolean(root.current?.contains(document.activeElement)) : !readOnly;
		opened.current = true;
		editor.current?.setText(text, "end", [], { attached: images, preserveFocus: !focus });
		// Taking the text over is not an edit, whatever the editor makes of its line ends.
		written.current = editor.current?.getSnapshot().text ?? text;
		if (focus) editor.current?.focus();
	}, [revision]);

	// The editor registers its listeners again when these change.
	const changed = useLatestCallback((snapshot: ComposerEditorSnapshot) => {
		// It also reports a moved caret.
		if (snapshot.text === written.current) return;
		written.current = snapshot.text;
		onChange(snapshot.text);
	});
	const entered = useLatestCallback((snapshot: ComposerEditorSnapshot, event: globalThis.KeyboardEvent) => {
		if (!event.metaKey && !event.ctrlKey) return false;
		onSubmit(snapshot.text);
		return true;
	});

	return (
		<div ref={root}>
			<ComposerEditor
				ref={editor}
				bare
				enterSends={false}
				readOnly={readOnly}
				label={t("chat.edit.label")}
				describedBy={describedBy}
				placeholder=""
				menuOpen={false}
				menuId=""
				activeIndex={-1}
				images={drawn}
				onChange={changed}
				onComplete={noCompletion}
				onEnter={entered}
				onCompositionChange={ignore}
				onKeyDown={(event) => {
					if (event.key !== "Escape") return;
					event.preventDefault();
					onCancel();
				}}
				onPaste={ignore}
			/>
		</div>
	);
});

const noCompletion = () => undefined;
const ignore = () => {};
