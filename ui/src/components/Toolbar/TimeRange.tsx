// 时间筛选（DESIGN.md 5.5）：筛选条里做成下拉——快捷项加“自定义范围…”，选自定义时再展开日历。默认近 7 天；查历史时不能选未来。
import { useState } from "react";
import { DatePicker, Select } from "antd";
import dayjs, { type Dayjs } from "dayjs";
import { msg } from "@/i18n";

export type RangeKey = "today" | "7d" | "30d" | "90d" | "custom" | "all";

/**
 * 把快捷项换算成接口用的起止时间（RFC 3339）。
 * 只在发请求时调用（queryFn 里）；不要把结果放进查询键，否则“近 7 天”的起点每次渲染都变，会反复请求。
 */
export function rangeToQuery(range: string | undefined, from?: string, to?: string, fallback: RangeKey = "7d"): { from?: string; to?: string } {
  const r = (range || fallback) as RangeKey;
  const now = dayjs();
  switch (r) {
    case "today":
      return { from: now.startOf("day").toISOString() };
    case "7d":
      return { from: now.subtract(7, "day").toISOString() };
    case "30d":
      return { from: now.subtract(30, "day").toISOString() };
    case "90d":
      return { from: now.subtract(90, "day").toISOString() };
    case "custom":
      return { from: from || undefined, to: to || undefined };
    default:
      return {};
  }
}

export function TimeRangeFilter({ range, from, to, onChange, allowAll, width = 148 }: {
  range: string | undefined;
  from?: string;
  to?: string;
  onChange: (v: { range?: string; from?: string; to?: string }) => void;
  allowAll?: boolean;
  width?: number;
}) {
  const T = msg.common.range;
  const [picking, setPicking] = useState(false);
  const value = (range || "7d") as RangeKey;
  const options = [
    { value: "today", label: T.today },
    { value: "7d", label: T.d7 },
    { value: "30d", label: T.d30 },
    { value: "90d", label: T.d90 },
    ...(allowAll ? [{ value: "all", label: T.all }] : []),
    { value: "custom", label: value === "custom" && from ? T.customValue(dayjs(from).format("MM-DD"), to ? dayjs(to).format("MM-DD") : T.now) : T.custom },
  ];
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
          else onChange({ range: v === "7d" ? undefined : v, from: undefined, to: undefined });
        }}
        popupMatchSelectWidth={false}
      />
      {picking && (
        <DatePicker.RangePicker
          open
          autoFocus
          showTime
          style={{ width: 340 }}
          defaultValue={from ? [dayjs(from), to ? dayjs(to) : dayjs()] : undefined}
          disabledDate={(d: Dayjs) => d.isAfter(dayjs().endOf("day"))}
          onOpenChange={(o) => { if (!o) setPicking(false); }}
          onChange={(v) => {
            setPicking(false);
            if (v?.[0]) onChange({ range: "custom", from: v[0].toISOString(), to: v[1]?.toISOString() });
          }}
        />
      )}
    </>
  );
}
