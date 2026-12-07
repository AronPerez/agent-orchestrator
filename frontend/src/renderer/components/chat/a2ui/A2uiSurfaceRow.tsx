/**
 * A read-only A2UI surface an agent published into its thread (the A2UI chat
 * surfaces beta). Loaded lazily, so the @a2ui packages are fetched only when a
 * chat holds a surface.
 *
 * The daemon validated the messages against the catalog before storing them;
 * the message processor checks them again here. A surface it refuses is not
 * drawn in part: the row says it could not be shown.
 */
import { useContext, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { A2uiSurface, type ReactCatalogComponent } from "@a2ui/react";
import { MessageProcessor, STRICT_VALIDATION } from "@a2ui/web_core/v1_0";
import { A2uiChatContext } from "../../../lib/a2ui";
import type { A2uiRef } from "../../../types/conversation";
import { createChatCatalog } from "./catalog-views";
import { ChatEntityOpener } from "./entity-open";

let catalog: ReturnType<typeof createChatCatalog> | undefined;
function chatCatalog() {
	catalog ??= createChatCatalog();
	return catalog;
}

/**
 * A v1.0 surface resolves its components through its createSurface catalog,
 * with no fallback, so a create message stored without one gets the catalog
 * the daemon checked it against.
 */
function withCatalog(messages: readonly unknown[], catalogId: string): unknown[] {
	return messages.map((message) => {
		const create = (message as { createSurface?: Record<string, unknown> } | null)?.createSurface;
		if (!create || typeof create !== "object" || create.catalogId) return message;
		return { ...(message as object), createSurface: { ...create, catalogId } };
	});
}

/** Processes a stored surface. Exported for tests. */
export function processA2uiSurface(messages: readonly unknown[], catalogId: string) {
	// No action handler: the catalog has no component that could send one.
	const processor = new MessageProcessor<ReactCatalogComponent>([chatCatalog()], undefined, {
		version: "1.0",
		validationConfig: STRICT_VALIDATION,
	});
	let errors: unknown[];
	try {
		errors = processor.processMessagesWithErrors(withCatalog(messages, catalogId));
	} catch (error) {
		errors = [error];
	}
	return { surfaces: [...processor.getSurfaces().values()], errors };
}

export default function A2uiSurfaceRow({ surface, activityId }: { surface: A2uiRef; activityId: string }) {
	const { t } = useTranslation();
	const chat = useContext(A2uiChatContext);
	const { surfaces, errors } = useMemo(() => processA2uiSurface(surface.messages, surface.catalogId), [surface.messages, surface.catalogId]);

	if (errors.length > 0 || surfaces.length === 0) {
		return (
			<p className="text-sm text-muted-foreground" data-chat-activity-id={activityId} data-a2ui-refused="">
				{t("chat.a2ui.unavailable", { title: surface.title })}
			</p>
		);
	}
	const drawn = surfaces.map((model) => <A2uiSurface key={model.id} surface={model} />);
	return (
		<section aria-label={surface.title} className="min-w-0 text-foreground" data-a2ui-surface={surface.surfaceId} data-chat-activity-id={activityId}>
			{chat ? <ChatEntityOpener chat={chat}>{drawn}</ChatEntityOpener> : drawn}
		</section>
	);
}
