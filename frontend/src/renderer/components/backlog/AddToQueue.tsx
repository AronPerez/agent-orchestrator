import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type MutableRefObject } from "react";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { ChevronDown, Plus, Search } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, backlogQueryKey, type Backlog, type BacklogPriority, type BacklogTask } from "../../hooks/useBacklog";
import { apiErrorException } from "../../lib/api-error-exception";
import { namesTicket } from "../../lib/backlog-tickets";
import { clientForSessionHost } from "../../lib/host-clients";
import { cn } from "../../lib/utils";
import { useUiStore } from "../../stores/ui-store";
import { Button } from "../ui/button";
import { Checkbox } from "../ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "../ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "../ui/dropdown-menu";
import { Input } from "../ui/input";
import { Label } from "../ui/label";
import { Skeleton } from "../ui/skeleton";
import { Textarea } from "../ui/textarea";
import { PRIORITY_KEYS, PriorityMark } from "./BacklogParts";

type Ticket = components["schemas"]["TicketResponse"];
type Source = "issues" | "linear" | "write";

const SOURCE_STORAGE_KEY = "ao.backlog.source";
const TEAM_STORAGE_KEY = "ao.backlog.linear-team";
/** Where the picker remembers a project's Linear team; the New tickets page reads it too. */
export const linearTeamKey = (hostId: string | undefined, projectId: string) => `${TEAM_STORAGE_KEY}.${hostId ?? "local"}.${projectId}`;
const SEARCH_DELAY_MS = 250;
const MAX_NAME = 100;

/**
 * What a queued ticket asks of its worker. The ticket's own title and text are
 * left out: the launch adds them as issue context, marked as untrusted.
 */
export const ticketPrompt = (ticket: Pick<Ticket, "ref" | "url">) =>
	`Work on ticket ${ticket.ref}: ${ticket.url}\n` +
	"Its title and description are given to you as issue context. If they are missing, open the link and read them before changing anything.\n" +
	"Implement it, run the relevant checks, and open or update a pull request when ready.";

function useDebounced(value: string) {
	const [debounced, setDebounced] = useState(value);
	useEffect(() => {
		const timer = window.setTimeout(() => setDebounced(value), SEARCH_DELAY_MS);
		return () => window.clearTimeout(timer);
	}, [value]);
	return debounced;
}

export type AddToQueueProps = {
	backlog: Backlog;
	projectId: string;
	hostId?: string;
	/** Ticket ids with a live session, so they are not offered twice. */
	runningIssues?: ReadonlySet<string>;
	/** A dialog picks several and queues them together; a panel queues one per press. */
	mode: "dialog" | "panel";
	onDone?: () => void;
	/** Counts the times the picker was dismissed; a batch stops when it moves. */
	dismissals?: MutableRefObject<number>;
};

function PriorityPicker<T extends BacklogPriority | "ticket">({ value, onChange, withTicket }: { value: T; onChange: (value: T) => void; withTicket?: boolean }) {
	const { t } = useTranslation();
	const label = (option: BacklogPriority | "ticket") => (option === "ticket" ? t("backlog.ticketPriority") : t(PRIORITY_KEYS[option]));
	const options: (BacklogPriority | "ticket")[] = withTicket ? ["ticket", ...BACKLOG_PRIORITIES] : [...BACKLOG_PRIORITIES];
	return (
		<DropdownMenu>
			<DropdownMenuTrigger asChild>
				<Button variant="secondary" size="sm" aria-label={`${t("backlog.priority")}: ${label(value)}`}>
					{value === "ticket" ? null : <PriorityMark priority={value} />}
					{label(value)}
					<ChevronDown aria-hidden="true" />
				</Button>
			</DropdownMenuTrigger>
			<DropdownMenuContent align="start">
				<DropdownMenuRadioGroup value={value} onValueChange={(next) => onChange(next as T)}>
					{options.map((option) => (
						<DropdownMenuRadioItem key={option} value={option}>{label(option)}</DropdownMenuRadioItem>
					))}
				</DropdownMenuRadioGroup>
			</DropdownMenuContent>
		</DropdownMenu>
	);
}

function WriteTask({ backlog, onDone }: Pick<AddToQueueProps, "backlog" | "onDone">) {
	const { t } = useTranslation();
	const fieldId = useId();
	const [prompt, setPrompt] = useState("");
	const [priority, setPriority] = useState<BacklogPriority>("normal");
	const { enqueue } = backlog;
	const submit = () => {
		if (!prompt.trim() || enqueue.isPending) return;
		enqueue.mutate({ prompt: prompt.trim(), priority }, {
			onSuccess: () => {
				setPrompt("");
				setPriority("normal");
				onDone?.();
			},
		});
	};
	return (
		<div className="flex min-h-0 flex-1 flex-col gap-3">
			<div className="flex flex-col gap-1.5">
				<Label htmlFor={fieldId} className="text-xs text-muted-foreground">{t("backlog.taskLabel")}</Label>
				<Textarea
					id={fieldId}
					rows={6}
					value={prompt}
					placeholder={t("backlog.taskPlaceholder")}
					onChange={(event) => setPrompt(event.target.value)}
					onKeyDown={(event) => {
						if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) submit();
					}}
				/>
			</div>
			{enqueue.error ? <p role="alert" className="text-xs text-destructive">{enqueue.error.message}</p> : null}
			<div className="mt-auto flex flex-wrap items-center gap-2">
				<PriorityPicker value={priority} onChange={setPriority} />
				<span className="text-caption text-passive">{t("backlog.expiryNote")}</span>
				<span className="ml-auto" />
				{onDone ? <Button variant="ghost" size="sm" onClick={onDone}>{t("confirm.cancel")}</Button> : null}
				<Button variant="primary" size="sm" disabled={!prompt.trim() || enqueue.isPending} onClick={submit}>
					{enqueue.isPending ? t("backlog.queueing") : t("backlog.queueTask")}
				</Button>
			</div>
		</div>
	);
}

function TicketList({ source, backlog, projectId, hostId, runningIssues, mode, onDone, dismissals }: AddToQueueProps & { source: "issues" | "linear" }) {
	const { t } = useTranslation();
	const linear = source === "linear";
	const teamKey = linearTeamKey(hostId, projectId);
	const [search, setSearch] = useState("");
	const [team, setTeam] = useState(() => (linear ? (window.localStorage.getItem(teamKey) ?? "") : ""));
	const [mine, setMine] = useState(false);
	const [picked, setPicked] = useState<Ticket[]>([]);
	const [priority, setPriority] = useState<BacklogPriority | "ticket">("ticket");
	const [busy, setBusy] = useState(false);
	const q = useDebounced(search.trim());
	const debouncedTeam = useDebounced(team.trim());
	const query = useQuery({
		queryKey: ["backlog-tickets", hostId ?? "local", projectId, source, q, debouncedTeam, mine],
		retry: false,
		queryFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/projects/{id}/tickets", {
				params: {
					path: { id: projectId },
					query: {
						q: q || undefined,
						source: linear ? "linear" : undefined,
						team: (linear && debouncedTeam) || undefined,
						assignee: linear && mine ? "me" : undefined,
					},
				},
			});
			if (error) throw apiErrorException(error);
			return { repo: data?.repo ?? "", tickets: data?.tickets ?? [] };
		},
	});

	const queryClient = useQueryClient();
	// Read at each send, not at the press: the batch spans several requests.
	const running = useRef(runningIssues);
	running.current = runningIssues;
	const stateIn = (ticket: Ticket, tasks: BacklogTask[]) => {
		const task = tasks.find((candidate) => namesTicket(ticket, candidate.issueId));
		if (task?.status === "queued" || task?.status === "starting") return t("backlog.queued");
		return task || [...(running.current ?? [])].some((issueId) => namesTicket(ticket, issueId)) ? t("backlog.ticketRunning") : undefined;
	};
	const taken = (ticket: Ticket) => stateIn(ticket, backlog.query.data?.tasks ?? []);
	// Someone else may queue a ticket while it is picked here.
	const chosen = picked.filter((ticket) => !taken(ticket));
	// Dismissing the picker stops a batch: what was not sent yet is not queued.
	const ownDismissals = useRef(0);
	const dismissed = dismissals ?? ownDismissals;
	useEffect(() => () => void (dismissed.current += 1), [dismissed]);

	// One request per ticket; a failure keeps what is left selected.
	const queue = async (tickets: Ticket[]) => {
		setBusy(true);
		const started = dismissed.current;
		try {
			for (const ticket of tickets) {
				if (dismissed.current !== started) return;
				const latest = queryClient.getQueryData<{ tasks: BacklogTask[] } | null>(backlogQueryKey(projectId, hostId));
				if (stateIn(ticket, latest?.tasks ?? [])) continue;
				await backlog.enqueue.mutateAsync({
					prompt: ticketPrompt(ticket),
					name: [...ticket.title].slice(0, MAX_NAME).join(""),
					issueId: ticket.id,
					priority: priority === "ticket" ? (ticket.priority ?? "normal") : priority,
				});
				setPicked((current) => current.filter((candidate) => candidate.id !== ticket.id));
			}
			if (mode === "dialog") onDone?.();
		} catch {
			// The mutation holds the error; it is shown below.
		} finally {
			setBusy(false);
		}
	};
	const toggle = (ticket: Ticket) =>
		setPicked((current) => (current.some((candidate) => candidate.id === ticket.id) ? current.filter((candidate) => candidate.id !== ticket.id) : [...current, ticket]));

	return (
		<div className="flex min-h-0 flex-1 flex-col gap-2">
			<div className="flex flex-wrap items-center gap-2">
				<label className="flex h-8 min-w-40 flex-1 items-center gap-2 rounded-md bg-input px-2.5">
					<Search className="size-icon-sm shrink-0 text-passive" aria-hidden="true" />
					<input
						data-field="none"
						aria-label={t("backlog.searchTickets")}
						placeholder={t("backlog.searchTickets")}
						className="min-w-0 flex-1 bg-transparent text-control text-foreground outline-none placeholder:text-passive"
						value={search}
						onChange={(event) => setSearch(event.target.value)}
					/>
				</label>
				{linear ? (
					<>
						<Input
							aria-label={t("backlog.team")}
							placeholder={t("backlog.team")}
							className="h-8 w-28"
							value={team}
							onChange={(event) => {
								setTeam(event.target.value);
								window.localStorage.setItem(teamKey, event.target.value);
							}}
						/>
						<Button variant="ghost" size="xs" shape="pill" aria-pressed={mine} onClick={() => setMine(!mine)}>{t("backlog.assignedToMe")}</Button>
					</>
				) : query.data ? (
					<span className="truncate text-caption text-passive">{query.data.repo}</span>
				) : null}
			</div>

			<div className="min-h-0 flex-1 overflow-y-auto">
				{query.isError ? (
					<div role="alert" className="flex flex-col items-center gap-2 px-4 py-8 text-center">
						<p className="max-w-sm text-xs leading-row text-muted-foreground">{query.error.message}</p>
						<div className="flex gap-2">
							{linear ? (
								<Button variant="secondary" size="sm" onClick={() => { onDone?.(); useUiStore.getState().openGlobalSettings("connectors", { hostId }); }}>
									{t("backlog.openConnectors")}
								</Button>
							) : null}
							<Button variant="ghost" size="sm" onClick={() => void query.refetch()}>{t("backlog.retry")}</Button>
						</div>
					</div>
				) : !query.data ? (
					<div className="flex flex-col gap-2" aria-busy="true">
						{[0, 1, 2, 3].map((row) => <Skeleton key={row} className="h-11 w-full rounded-md" />)}
					</div>
				) : query.data.tickets.length === 0 ? (
					<p className="py-8 text-center text-xs text-muted-foreground">{t("backlog.noTickets")}</p>
				) : (
					<ul className="divide-y divide-border overflow-hidden rounded-md bg-card">
						{query.data.tickets.map((ticket) => {
							const state = taken(ticket);
							const detail = [...ticket.labels, ...ticket.assignees].join(", ");
							return (
								<li key={ticket.id} className={cn("flex items-start gap-2.5 px-3 py-2", state && "opacity-60")}>
									{mode === "dialog" ? (
										<Checkbox
											className="mt-0.5"
											aria-label={`${ticket.ref} ${ticket.title}`}
											disabled={Boolean(state) || busy}
											checked={chosen.some((candidate) => candidate.id === ticket.id)}
											onCheckedChange={() => toggle(ticket)}
										/>
									) : null}
									<span className="min-w-0 flex-1">
										<span className="block break-words text-xs leading-4 text-foreground">{ticket.title}</span>
										<span className="mt-0.5 flex items-center gap-1.5 text-caption text-muted-foreground">
											{ticket.priority ? <PriorityMark priority={ticket.priority} /> : null}
											<span className="shrink-0 font-mono">{ticket.ref}</span>
											{detail ? <span className="truncate">· {detail}</span> : null}
										</span>
									</span>
									{state ? (
										<span className="shrink-0 text-caption text-muted-foreground">{state}</span>
									) : mode === "panel" ? (
										<Button variant="secondary" size="xs" disabled={busy} aria-label={`${t("backlog.queueOne")}: ${ticket.ref}`} onClick={() => void queue([ticket])}>
											<Plus aria-hidden="true" />
											{t("backlog.queueOne")}
										</Button>
									) : null}
								</li>
							);
						})}
					</ul>
				)}
			</div>

			{backlog.enqueue.error ? <p role="alert" className="text-xs text-destructive">{backlog.enqueue.error.message}</p> : null}
			{mode === "dialog" ? (
				<div className="flex flex-wrap items-center gap-2">
					<PriorityPicker value={priority} onChange={setPriority} withTicket />
					<span className="text-caption text-passive">{t("backlog.expiryNote")}</span>
					<span className="ml-auto" />
					<Button variant="ghost" size="sm" onClick={onDone}>{t("confirm.cancel")}</Button>
					<Button variant="primary" size="sm" disabled={chosen.length === 0 || busy} onClick={() => void queue(chosen)}>
						{busy ? t("backlog.queueing") : chosen.length > 0 ? t("backlog.queueSelected", { count: chosen.length }) : t("backlog.queueOne")}
					</Button>
				</div>
			) : null}
		</div>
	);
}

/** Where queued work comes from: the project's issues, Linear, or a written task. */
export function AddToQueue(props: AddToQueueProps) {
	const { t } = useTranslation();
	const [source, setSource] = useState<Source>(() => (window.localStorage.getItem(SOURCE_STORAGE_KEY) as Source | null) ?? "issues");
	const tabs: [Source, string][] = [
		["issues", t("backlog.sourceIssues")],
		["linear", t("backlog.sourceLinear")],
		["write", t("backlog.sourceWrite")],
	];
	return (
		<div className="flex min-h-0 flex-1 flex-col gap-3">
			<div className="flex gap-1" role="tablist" aria-label={t("backlog.sourceLabel")}>
				{tabs.map(([id, label]) => (
					<Button
						key={id}
						role="tab"
						aria-selected={source === id}
						data-active={source === id}
						variant="ghost"
						size="sm"
						onClick={() => {
							setSource(id);
							window.localStorage.setItem(SOURCE_STORAGE_KEY, id);
							props.backlog.enqueue.reset();
						}}
					>
						{label}
					</Button>
				))}
			</div>
			{source === "write" ? <WriteTask backlog={props.backlog} onDone={props.onDone} /> : <TicketList key={source} {...props} source={source} />}
		</div>
	);
}

export function AddToQueueDialog({ open, onOpenChange, where, ...props }: Omit<AddToQueueProps, "mode" | "onDone"> & {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	/** Project, and machine when it is not this one. */
	where: string;
}) {
	const { t } = useTranslation();
	// The content stays mounted for the close animation, so the batch is told here.
	const dismissals = useRef(0);
	const close = (next: boolean) => {
		if (!next) {
			dismissals.current += 1;
			props.backlog.enqueue.reset();
		}
		onOpenChange(next);
	};
	return (
		<Dialog open={open} onOpenChange={close}>
			<DialogContent showCloseButton={false} className="flex h-[34rem] max-h-[calc(100vh-4rem)] w-full max-w-xl flex-col gap-3">
				<div className="flex flex-col gap-1">
					<DialogTitle className="text-subtitle font-semibold">{t("backlog.dialogTitle")}</DialogTitle>
					<DialogDescription className="text-xs text-muted-foreground">{where}</DialogDescription>
				</div>
				<AddToQueue {...props} mode="dialog" onDone={() => close(false)} dismissals={dismissals} />
			</DialogContent>
		</Dialog>
	);
}
