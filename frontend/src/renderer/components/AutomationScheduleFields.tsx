import { useTranslation } from "react-i18next";
import { type AppIcon } from "@/components/app-icons";
import type { SchedulePreview } from "../hooks/useAutomations";
import { REPEAT_INTERVALS, WEEKDAY_CODES, dateInZone, type ScheduleEnd, type ScheduleFields, type WeekdayCode } from "../lib/automation-schedule";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "./ui/select";

const CAPTION = "text-xs font-medium text-muted-foreground";
const ROW = "grid grid-cols-[4.5rem_minmax(0,1fr)] items-center gap-2";
const ROW_LABEL = "text-xs text-muted-foreground";

export function AutomationSelect({
	label,
	value,
	onValueChange,
	options,
	icon: Icon,
	disabled,
	describedBy,
}: {
	icon?: AppIcon;
	label: string;
	describedBy?: string;
	value: string;
	onValueChange: (value: string) => void;
	options: Array<{ value: string; label: string; disabled?: boolean }>;
	disabled?: boolean;
}) {
	return (
		<Select value={value} onValueChange={onValueChange} disabled={disabled}>
			<SelectTrigger size="sm" className="w-full text-control" aria-label={label} aria-describedby={describedBy}>
				<span className="flex min-w-0 items-center gap-2">
					{Icon ? <Icon aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" /> : null}
					<SelectValue />
				</span>
			</SelectTrigger>
			<SelectContent position="popper" side="bottom" align="start" sideOffset={4} className="max-h-64">
				{options.map((option) => (
					<SelectItem key={option.value} value={option.value} disabled={option.disabled}>
						{option.label}
					</SelectItem>
				))}
			</SelectContent>
		</Select>
	);
}

/** A clock hour as the person reads it; 24 reads as midnight. */
export function hourLabel(hour: number, locale: string | undefined) {
	return new Intl.DateTimeFormat(locale, { hour: "numeric", minute: "2-digit", timeZone: "UTC" }).format(new Date(Date.UTC(2000, 0, 1, hour % 24)));
}

export function shortWeekday(day: WeekdayCode, locale: string | undefined) {
	return new Intl.DateTimeFormat(locale, { weekday: "short", timeZone: "UTC" }).format(new Date(Date.UTC(2026, 0, 5 + WEEKDAY_CODES.indexOf(day))));
}

/** "Every", "Between" and "On" for a schedule that runs several times a day. */
export function RepeatFields({ schedule, onChange }: { schedule: ScheduleFields; onChange: (patch: Partial<ScheduleFields>) => void }) {
	const { t, i18n } = useTranslation();
	const locale = i18n.resolvedLanguage;
	const hours = (from: number) => Array.from({ length: 24 }, (_, index) => ({ value: String(index + from), label: hourLabel(index + from, locale) }));
	const toggle = (day: WeekdayCode) => {
		const next = schedule.days.includes(day) ? schedule.days.filter((item) => item !== day) : [...schedule.days, day];
		// A schedule needs at least one day.
		if (next.length) onChange({ days: WEEKDAY_CODES.filter((code) => next.includes(code)) });
	};
	return (
		<div className="flex flex-col gap-2">
			<div className={ROW}>
				<span className={ROW_LABEL}>{t("automations.repeat.every")}</span>
				<AutomationSelect
					label={t("automations.repeat.every")}
					value={String(schedule.every)}
					onValueChange={(value) => onChange({ every: Number(value) })}
					options={REPEAT_INTERVALS.map((minutes) => ({
						value: String(minutes),
						label: minutes < 60 ? t("automations.repeat.minutes", { count: minutes }) : t("automations.repeat.hours", { count: minutes / 60 }),
					}))}
				/>
			</div>
			<div className={ROW}>
				<span className={ROW_LABEL}>{t("automations.repeat.between")}</span>
				<div className="flex min-w-0 items-center gap-2">
					<AutomationSelect label={t("automations.repeat.fromHour")} value={String(schedule.fromHour)} onValueChange={(value) => onChange({ fromHour: Number(value) })} options={hours(0)} />
					<span className={ROW_LABEL}>{t("automations.repeat.and")}</span>
					<AutomationSelect label={t("automations.repeat.toHour")} value={String(schedule.toHour)} onValueChange={(value) => onChange({ toHour: Number(value) })} options={hours(1)} />
				</div>
			</div>
			<div className={ROW}>
				<span className={ROW_LABEL}>{t("automations.repeat.on")}</span>
				<div role="group" aria-label={t("automations.repeat.on")} className="flex min-w-0 gap-1">
					{WEEKDAY_CODES.map((day) => (
						<Button key={day} type="button" size="sm" variant="quiet" aria-pressed={schedule.days.includes(day)} aria-label={t(`automations.weekday.${day}`)} className="min-w-0 flex-1 px-0" onClick={() => toggle(day)}>
							{shortWeekday(day, locale)}
						</Button>
					))}
				</div>
			</div>
		</div>
	);
}

/** When a schedule starts and ends. */
export function ScheduleLimitFields({ schedule, timezone, errors, onChange }: {
	schedule: ScheduleFields;
	timezone: string;
	errors: { endDate?: string; runs?: string };
	onChange: (patch: Partial<ScheduleFields>) => void;
}) {
	const { t } = useTranslation();
	const tomorrow = () => dateInZone(new Date(Date.now() + 86_400_000), timezone);
	return (
		<section className="flex flex-col gap-2" aria-labelledby="automation-limits">
			<h3 id="automation-limits" className={CAPTION}>{t("automations.limits.title")}</h3>
			<div className={ROW}>
				<span className={ROW_LABEL}>{t("automations.limits.starts")}</span>
				<div className="flex min-w-0 items-center gap-2">
					<AutomationSelect
						label={t("automations.limits.starts")}
						value={schedule.startDate ? "date" : "now"}
						onValueChange={(value) => onChange({ startDate: value === "date" ? tomorrow() : "" })}
						options={[{ value: "now", label: t("automations.limits.now") }, { value: "date", label: t("automations.limits.onDate") }]}
					/>
					{schedule.startDate ? <Input type="date" aria-label={t("automations.limits.startDate")} value={schedule.startDate} onChange={(event) => onChange({ startDate: event.target.value })} /> : null}
				</div>
			</div>
			<div className={ROW}>
				<span className={ROW_LABEL}>{t("automations.limits.ends")}</span>
				<div className="flex min-w-0 items-center gap-2">
					<AutomationSelect
						label={t("automations.limits.ends")}
						value={schedule.endMode}
						onValueChange={(value) => onChange({ endMode: value as ScheduleEnd, ...(value === "date" && !schedule.endDate ? { endDate: tomorrow() } : {}) })}
						options={[{ value: "never", label: t("automations.limits.never") }, { value: "date", label: t("automations.limits.onDate") }, { value: "runs", label: t("automations.limits.afterRuns") }]}
					/>
					{schedule.endMode === "date" ? <Input id="automation-end-date" type="date" aria-label={t("automations.limits.endDate")} aria-invalid={Boolean(errors.endDate) || undefined} value={schedule.endDate} onChange={(event) => onChange({ endDate: event.target.value })} /> : null}
					{schedule.endMode === "runs" ? <Input id="automation-runs" inputMode="numeric" autoComplete="off" aria-label={t("automations.limits.runs")} aria-invalid={Boolean(errors.runs) || undefined} className="tabular-nums" value={schedule.runs} onChange={(event) => onChange({ runs: event.target.value.replace(/\D/g, "").slice(0, 5) })} /> : null}
				</div>
			</div>
			{errors.endDate || errors.runs ? <p className="text-xs text-destructive">{errors.endDate ?? errors.runs}</p> : null}
		</section>
	);
}

/** The next runs, as the daemon that will run them computes them. */
export function SchedulePreviewBox({ preview, error, timezone, repeating }: { preview?: SchedulePreview; error?: string; timezone: string; repeating: boolean }) {
	const { t, i18n } = useTranslation();
	if (!preview && !error) return null;
	const format = new Intl.DateTimeFormat(i18n.resolvedLanguage, { weekday: "short", day: "numeric", month: "short", hour: "numeric", minute: "2-digit", timeZone: timezone });
	return (
		<div className="mt-auto flex flex-col gap-1 rounded-lg border border-border px-4 py-3" aria-live="polite">
			<span className="text-xs text-muted-foreground">{t("automations.preview.title", { timezone })}</span>
			{error ? (
				<span className="text-sm text-destructive">{error}</span>
			) : (
				<>
					<ol className="flex flex-col text-sm text-foreground tabular-nums">
						{preview!.nextRuns?.map((run) => <li key={run}>{format.format(new Date(run))}</li>)}
					</ol>
					{repeating ? (
						<>
							<span className="text-xs text-muted-foreground">{t("automations.preview.perDay", { count: preview!.runsPerDay })}</span>
							<span className="text-xs text-muted-foreground">{t("automations.preview.skips")}</span>
						</>
					) : null}
				</>
			)}
		</div>
	);
}
