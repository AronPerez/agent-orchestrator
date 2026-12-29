import { Fragment } from "react";
import { Breadcrumb, BreadcrumbItem, BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator } from "./ui/breadcrumb";
import { Button } from "./ui/button";

export type FleetPathStep = {
	key: string;
	label: string;
	/** Absent on the computer and the project, which have no details to show. */
	onSelect?: () => void;
};

/** Team list: the way from the computer down to the session in the details, its last step. */
export function FleetPath({ steps }: { steps: readonly FleetPathStep[] }) {
	return (
		<Breadcrumb className="mx-4 mb-2 shrink-0" size="sm">
			<BreadcrumbList>
				{steps.map(({ key, label, onSelect }, index) => {
					const isLast = index === steps.length - 1;
					const isButton = !isLast && onSelect !== undefined;
					return (
						<Fragment key={key}>
							{/* A button's own padding fills the gap, so every name stands as far from its arrow. */}
							<BreadcrumbItem className={isButton ? "-mx-2" : undefined}>
								{isLast ? <BreadcrumbPage>{label}</BreadcrumbPage>
									: isButton ? <Button className="max-w-full" onClick={onSelect} size="xs" variant="quiet"><span className="truncate">{label}</span></Button>
									: <span className="truncate text-muted-foreground">{label}</span>}
							</BreadcrumbItem>
							{isLast ? null : <BreadcrumbSeparator />}
						</Fragment>
					);
				})}
			</BreadcrumbList>
		</Breadcrumb>
	);
}
