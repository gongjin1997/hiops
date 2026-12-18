// 时间筛选（DESIGN.md 5.5）：筛选条里做成下拉——快捷项加“自定义范围…”，选自定义时再展开日历。默认近 7 天；起止按现场时区换算，查历史时不能选未来。
import { useState } from "react";
import { DatePicker, Select } from "antd";
import dayjs, { type Dayjs } from "dayjs";
import { msg } from "@/i18n";
import { useSiteTimezone } from "@/lib/auth";
import { EMPTY, formatDate, formatTime } from "@/lib/format";
import { calendarDay, dateLabel, DEFAULT_SITE_TIMEZONE, executionBoundary, siteBoundary, siteTimezone, wallTime, zoneId } from "@/lib/format/calendar";
import { currentSiteTimezone } from "@/lib/format/site";

export type RangeKey = "today" | "7d" | "30d" | "90d" | "custom" | "all";

function resolveZone(zone?: string): string {
  const tz = siteTimezone(zone);
  return zoneId(tz) ? tz : DEFAULT_SITE_TIMEZONE;
}

function shortSiteDate(value: string | undefined, zone: string): string | undefined {
  const raw = value?.trim();
  if (!raw) return undefined;
  const day = dateLabel.test(raw) ? calendarDay(raw) : formatDate(raw, zone);
  return day && day.length === 10 ? day.slice(5) : undefined;
}

function toPickerDayjs(value: string | undefined, zone: string, end: boolean): Dayjs | null {
  const raw = value?.trim();
  if (!raw) return null;
  if (dateLabel.test(raw)) {
    const day = calendarDay(raw);
    return day ? dayjs(`${day} ${end ? "23:59:59" : "00:00:00"}`) : null;
  }
  const full = formatTime(raw, zone);
  return full === EMPTY ? null : dayjs(full);
}

/**
 * 把快捷项或自定义范围换算成接口用的起止时间（RFC 3339，按现场时区计算）。
 * 只在发请求时调用（queryFn 里）；不要把结果放进查询键，否则“近 7 天”的起点每次渲染都变，会反复请求。
 */
export function rangeToQuery(
  range: string | undefined,
  from?: string,
  to?: string,
  fallback: RangeKey = "7d",
  zone: string = currentSiteTimezone(),
  now: Date = new Date(),
): { from?: string; to?: string } {
  const effective = (!range && (from || to) ? "custom" : (range || fallback)) as RangeKey;
  const resolved = resolveZone(zone);
  switch (effective) {
    case "today": {
      const today = wallTime(now.getTime(), resolved).slice(0, 10);
      return { from: executionBoundary(today, resolved, false) };
    }
    case "7d":
      return { from: new Date(now.getTime() - 7 * 86_400_000).toISOString() };
    case "30d":
      return { from: new Date(now.getTime() - 30 * 86_400_000).toISOString() };
    case "90d":
      return { from: new Date(now.getTime() - 90 * 86_400_000).toISOString() };
    case "custom":
      return {
        from: siteBoundary(from, resolved, false),
        to: siteBoundary(to, resolved, true),
      };
    default:
      return {};
  }
}

export function TimeRangeFilter({
  range,
  from,
  to,
  onChange,
  allowAll,
  defaultRange = "7d",
  timezone,
  width = 148,
}: {
  range: string | undefined;
  from?: string;
  to?: string;
  onChange: (v: { range?: string; from?: string; to?: string }) => void;
  allowAll?: boolean;
  defaultRange?: RangeKey;
  timezone?: string;
  width?: number;
}) {
  const T = msg.common.range;
  const siteZone = useSiteTimezone();
  const zone = resolveZone(timezone ?? siteZone);
  const [picking, setPicking] = useState(false);
  const value = (!range && (from || to) ? "custom" : (range || defaultRange)) as RangeKey;
  const fromDay = shortSiteDate(from, zone);
  const toDay = shortSiteDate(to, zone);
  const customLabel =
    value === "custom" && (fromDay || toDay)
      ? T.customValue(fromDay ?? msg.common.empty, toDay ?? T.now)
      : T.custom;
  const options = [
    { value: "today", label: T.today },
    { value: "7d", label: T.d7 },
    { value: "30d", label: T.d30 },
    { value: "90d", label: T.d90 },
    ...(allowAll ? [{ value: "all", label: T.all }] : []),
    { value: "custom", label: customLabel },
  ];
  const siteToday = formatDate(new Date(), zone);
  const pickerDefault: [Dayjs | null, Dayjs | null] | undefined =
    from || to ? [toPickerDayjs(from, zone, false), toPickerDayjs(to, zone, true)] : undefined;
  return (
    <>
      <Select
        style={{ width }}
        aria-label={T.label}
        value={value}
        options={options}
        labelRender={(it) => msg.common.filterValue(T.label, it.label)}
        onChange={(v) => {
          if (v === "custom") setPicking(true);
          else onChange({ range: v === defaultRange ? undefined : v, from: undefined, to: undefined });
        }}
        onSelect={(v) => {
          if (v === "custom") setPicking(true);
        }}
        popupMatchSelectWidth={false}
      />
      {picking && (
        <DatePicker.RangePicker
          open
          autoFocus
          showTime={{ defaultValue: [dayjs("00:00:00", "HH:mm:ss"), dayjs("23:59:59", "HH:mm:ss")] }}
          style={{ width: 340 }}
          defaultValue={pickerDefault}
          disabledDate={(d: Dayjs) => !!siteToday && d.format("YYYY-MM-DD") > siteToday}
          onOpenChange={(o) => { if (!o) setPicking(false); }}
          onChange={(v) => {
            setPicking(false);
            if (!v || (!v[0] && !v[1])) {
              onChange({ range: undefined, from: undefined, to: undefined });
              return;
            }
            const nextFrom = v[0] ? siteBoundary(v[0].format("YYYY-MM-DD HH:mm:ss"), zone, false) : undefined;
            const nextTo = v[1] ? siteBoundary(v[1].format("YYYY-MM-DD HH:mm:ss"), zone, true) : undefined;
            onChange({ range: "custom", from: nextFrom, to: nextTo });
          }}
        />
      )}
    </>
  );
}
