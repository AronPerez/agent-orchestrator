/**
 * Orchestrator's read-only A2UI chat catalog, drawn with the app's own
 * primitives and tokens. Nothing falls back to A2UI's basic catalog: the
 * catalog document lists six components and every one is drawn here.
 *
 * Read-only by construction: no view renders a control that acts, or HTML.
 * Text is a React text node (never Markdown), and an EntityLink is a labelled
 * reference that, when the app knows what it names, opens it (entity-open.tsx). The daemon refuses anything else before
 * it is stored; the message processor checks the stored messages again
 * against the same catalog.
 */
import { useContext, type CSSProperties, type ReactNode } from "react";
import { createComponentImplementation, type ReactCatalogComponent } from "@a2ui/react";
import { Catalog, type ComponentApi, type FunctionApi, type FunctionImplementation } from "@a2ui/web_core/v1_0";
import { AoError } from "../../../../../../packages/shared/telemetry/ao-error";
import {
	CircleAlert,
	CircleCheck,
	CircleX,
	File,
	FileText,
	GitBranch,
	GitMerge,
	GitPullRequest,
	ListChecks,
	LoaderCircle,
	QuestionMark,
	SquareTerminal,
} from "@/components/app-icons";
import { Button } from "@/components/ui/button";
import { Table, TableBody, TableHeader } from "@/components/ui/table";
import { CompactTableCell, CompactTableHead, StaticTableRow } from "@/components/ui/compact-table";
import { cn } from "@/lib/utils";
import catalogDocument from "./catalog.json";
import { EntityOpenContext } from "./entity-open";

type Props = Record<string, unknown>;
type View = (p: { props: Props; buildChild: (id: string, basePath?: string) => ReactNode }) => ReactNode;

const text = (value: unknown) => (value == null ? "" : String(value));
const optionalText = (value: unknown) => (value == null ? undefined : String(value));
// The SDK's component hosts use display: contents, so each view's own root is
// the flex item a Row or Column sizes: it applies the component's weight.
const flex = (weight: unknown): string | undefined =>
	typeof weight === "number" && weight > 0 ? `${weight} 1 0%` : undefined;
const GAP = { tight: "gap-1", normal: "gap-2", group: "gap-4" } as const;
const gap = (value: unknown) => GAP[(value as keyof typeof GAP) ?? "normal"] ?? GAP.normal;
const ALIGN: Record<string, string> = { start: "items-start", center: "items-center", end: "items-end", baseline: "items-baseline" };
const JUSTIFY: Record<string, string> = { start: "justify-start", end: "justify-end", spaceBetween: "justify-between" };

function children(props: Props, buildChild: (id: string) => ReactNode): ReactNode[] {
	return Array.isArray(props.children) ? props.children.map((id) => (typeof id === "string" ? buildChild(id) : null)) : [];
}

/**
 * One glyph per state, the same shapes and tokens the sidebar uses (DESIGN.md
 * §5), so colour is never the only signal: a question mark is waiting on you,
 * a red alert is something to fix, an amber alert is a review, a green PR is
 * ready to merge, a green check is checks that passed.
 */
const STATUS: Record<string, { glyph: ReactNode; tone: string }> = {
	working: { glyph: <LoaderCircle className="size-icon-sm animate-spin motion-reduce:animate-none" />, tone: "text-status-working" },
	needsYou: { glyph: <QuestionMark className="size-icon-sm" />, tone: "text-status-in-review" },
	validating: { glyph: <LoaderCircle className="size-icon-sm animate-spin motion-reduce:animate-none" />, tone: "text-status-validating" },
	inReview: { glyph: <CircleAlert className="size-icon-sm" />, tone: "text-status-in-review" },
	ready: { glyph: <GitPullRequest className="size-icon-sm" />, tone: "text-status-ready" },
	passed: { glyph: <CircleCheck className="size-icon-sm" />, tone: "text-status-ready" },
	merged: { glyph: <GitMerge className="size-icon-sm opacity-70" />, tone: "text-status-merged" },
	failed: { glyph: <CircleX className="size-icon-sm" />, tone: "text-destructive" },
	idle: { glyph: <span className="size-2 rounded-full border border-muted-foreground/60" />, tone: "text-muted-foreground" },
};

export function A2uiStatus({ state, label, style }: { state: string; label: string; style?: CSSProperties }) {
	const status = STATUS[state] ?? STATUS.idle;
	return (
		<span className="inline-flex min-w-0 items-center gap-1.5 text-sm text-foreground" data-a2ui-status={state} data-a2ui-weighted={(style as Record<string, unknown> | undefined)?.["--a2ui-flex"] ? "" : undefined} style={style}>
			<span aria-hidden="true" className={cn("inline-flex size-4 shrink-0 items-center justify-center", status.tone)}>
				{status.glyph}
			</span>
			<span className="min-w-0">{label}</span>
		</span>
	);
}

const ENTITY_ICON: Record<string, ReactNode> = {
	session: <SquareTerminal className="size-icon-sm" />,
	pullRequest: <GitPullRequest className="size-icon-sm" />,
	artifact: <FileText className="size-icon-sm" />,
	decision: <ListChecks className="size-icon-sm" />,
	file: <File className="size-icon-sm" />,
	branch: <GitBranch className="size-icon-sm" />,
};
// Code-like references read in mono (DESIGN.md §7).
const MONO_KINDS = new Set(["session", "file", "branch"]);

/**
 * A typed reference the agent named, openable when the app knows it. It
 * always wraps, even inside a table cell that keeps other values on one line,
 * so a long label, path or branch is readable in full without hovering; a
 * labelled reference names the reference on hover.
 */
export function A2uiEntity({ kind, refId, label, style }: { kind: string; refId: string; label?: string; style?: CSSProperties }) {
	const open = useContext(EntityOpenContext)(kind, refId);
	const shown = label || refId;
	const props = {
		className: "inline-flex min-w-0 max-w-full items-start",
		"data-a2ui-weighted": (style as Record<string, unknown> | undefined)?.["--a2ui-flex"] ? "" : undefined,
		"data-a2ui-entity": kind,
		style,
		title: label && label !== refId ? refId : undefined,
	};
	const content = (
		<>
			<span aria-hidden="true" className="inline-flex h-5 shrink-0 items-center text-muted-foreground">
				{ENTITY_ICON[kind] ?? ENTITY_ICON.file}
			</span>
			<span
				className={cn(
					"min-w-0 whitespace-normal",
					label ? "break-words" : "break-all",
					MONO_KINDS.has(kind) && !label && "font-mono text-xs",
				)}
			>
				{shown}
			</span>
		</>
	);
	if (!open) return <span {...props} className={cn(props.className, "text-sm text-foreground gap-1.5")}>{content}</span>;
	return (
		<Button type="button" variant="link-reference" {...props} className={cn(props.className, "shrink justify-start whitespace-normal text-left")} onClick={open}>
			{content}
		</Button>
	);
}

const TEXT_VARIANT: Record<string, string> = {
	body: "text-foreground",
	secondary: "text-sm text-muted-foreground",
	caption: "text-caption text-muted-foreground",
	heading: "text-subtitle font-semibold text-foreground",
	code: "font-mono text-xs text-foreground",
};

type Cell = { state?: unknown; label?: unknown; kind?: unknown; ref?: unknown } | string | number | null | undefined;

function TableCellContent({ kind, value }: { kind: string; value: Cell }) {
	if (value && typeof value === "object" && "state" in value) return <A2uiStatus state={text(value.state)} label={text(value.label)} />;
	if (value && typeof value === "object" && "ref" in value) {
		return <A2uiEntity kind={text(value.kind)} refId={text(value.ref)} label={optionalText(value.label)} />;
	}
	if (kind === "code") return <span className="font-mono text-xs">{text(value)}</span>;
	return <>{text(value)}</>;
}

const views: Record<string, View> = {
	Text: ({ props }) => (
		<span
			className={cn("min-w-0 whitespace-pre-line break-words", TEXT_VARIANT[text(props.variant) || "body"] ?? TEXT_VARIANT.body)}
			data-a2ui-weighted={flex(props.weight) ? "" : undefined} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined}
		>
			{text(props.text)}
		</span>
	),
	Column: ({ props, buildChild }) =>
		props.divided ? (
			// A shared list: one filled surface with hairlines between rows (DESIGN.md shared-list rule).
			<div className="flex min-w-0 flex-col divide-y divide-border rounded-md bg-secondary/40" data-a2ui-weighted={flex(props.weight) ? "" : undefined} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined}>
				{children(props, buildChild).map((child, i) => (
					<div key={i} className="flex min-w-0 items-center px-3 py-2.5">
						{child}
					</div>
				))}
			</div>
		) : (
			<div className={cn("flex min-w-0 flex-col", gap(props.gap))} data-a2ui-weighted={flex(props.weight) ? "" : undefined} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined}>
				{children(props, buildChild)}
			</div>
		),
	Row: ({ props, buildChild }) => (
		<div
			className={cn(
				"flex min-w-0",
				gap(props.gap),
				ALIGN[text(props.align) || "center"],
				JUSTIFY[text(props.justify) || "start"],
				props.wrap ? "flex-wrap" : undefined,
			)}
			data-a2ui-weighted={flex(props.weight) ? "" : undefined} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined}
		>
			{children(props, buildChild)}
		</div>
	),
	Table: ({ props }) => {
		const columns = (Array.isArray(props.columns) ? props.columns : []) as { key: string; label: string; kind?: string }[];
		const rows = (Array.isArray(props.rows) ? props.rows : []) as Record<string, Cell>[];
		// The agent cannot know the reply column's width. Prose cells wrap; short
		// values (code, numbers, statuses, references) stay on one line; anything
		// still too wide scrolls inside the table's own container.
		return (
			// Row hairlines take the border token (the table primitive leaves them currentColor).
			<div className="min-w-0 [&_tbody_tr]:border-border [&_thead_tr]:border-border-strong" data-a2ui-table="" data-a2ui-weighted={flex(props.weight) ? "" : undefined} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined}>
				{props.caption ? <div className="mb-1 text-sm font-medium text-foreground">{text(props.caption)}</div> : null}
				<Table className="w-auto min-w-full">
					<TableHeader>
						<StaticTableRow>
							{columns.map((column) => (
								<CompactTableHead
									key={column.key}
									className={cn(column.kind === "number" && "text-right")}
								>
									{text(column.label)}
								</CompactTableHead>
							))}
						</StaticTableRow>
					</TableHeader>
					<TableBody>
						{rows.map((row, i) => (
							<StaticTableRow key={i}>
								{columns.map((column) => (
									<CompactTableCell
										key={column.key}
										numeric={column.kind === "number"}
										className={cn(
											(column.kind ?? "text") === "text" && "min-w-32 max-w-80 whitespace-normal break-words",
											column.kind === "number" && "text-right",
											column.kind === "entity" && "max-w-72",
										)}
									>
										<TableCellContent kind={column.kind ?? "text"} value={row[column.key]} />
									</CompactTableCell>
								))}
							</StaticTableRow>
						))}
					</TableBody>
				</Table>
			</div>
		);
	},
	Status: ({ props }) => <A2uiStatus state={text(props.state)} label={text(props.label)} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined} />,
	EntityLink: ({ props }) => (
		<A2uiEntity kind={text(props.kind)} refId={text(props.ref)} label={optionalText(props.label)} style={flex(props.weight) ? { "--a2ui-flex": flex(props.weight) } as CSSProperties : undefined} />
	),
};

/** The catalog id the daemon stores surfaces under. */
export const A2UI_CATALOG_ID = catalogDocument.catalogId;

/**
 * Loads the catalog document and binds each component to its view. A component
 * the document names with no view, or any function, is a build error rather
 * than a fallback to A2UI's own styling.
 */
export function createChatCatalog(): Catalog<ReactCatalogComponent, FunctionImplementation> {
	const schemas = Catalog.fromJson(catalogDocument as never);
	const components = [...schemas.components.entries()].map(([name, api]) => {
		const view = views[name];
		if (!view) throw new AoError("A2UI_CATALOG_VIEW_MISSING", `The A2UI chat catalog offers ${name} and nothing draws it`);
		return createComponentImplementation(api, view as never);
	});
	if (schemas.functions.size > 0) throw new AoError("A2UI_CATALOG_FUNCTIONS_UNSUPPORTED", "The read-only A2UI chat catalog offers no functions");
	return (schemas as unknown as Catalog<ComponentApi, FunctionApi>).withEntries(components as never, [] as never) as unknown as Catalog<
		ReactCatalogComponent,
		FunctionImplementation
	>;
}
