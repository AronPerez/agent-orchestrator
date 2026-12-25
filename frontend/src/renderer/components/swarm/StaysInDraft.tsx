import { useTranslation } from "react-i18next";
import type { AppIcon } from "../app-icons";
import { X } from "../app-icons";
import { Button } from "../ui/button";

export type DraftNote = { id: string; icon: AppIcon; label: string; disabled?: boolean; onRemove: () => void };

/** Notes a swarm does not take along, said so while Swarm is on. */
export function StaysInDraft({ notes }: { notes: DraftNote[] }) {
	const { t } = useTranslation();
	const label = t("swarm.staysInDraft");
	return (
		<div role="group" aria-label={label} className="flex min-w-0 cursor-default flex-wrap items-center gap-x-4 gap-y-1 px-1.75 text-xs text-muted-foreground">
			<span className="text-control">{label}</span>
			{notes.map(({ id, icon: Icon, label: name, disabled, onRemove }) => (
				<span key={id} className="flex min-w-0 items-center gap-1.5">
					<Icon aria-hidden="true" className="size-icon-sm shrink-0" />
					<span className="min-w-0 max-w-48 truncate" title={name}>{name}</span>
					<Button type="button" variant="quiet" size="icon-xs" disabled={disabled} aria-label={t("swarm.removeNote", { name })} onClick={onRemove}>
						<X aria-hidden="true" className="size-icon-xs" />
					</Button>
				</span>
			))}
		</div>
	);
}
