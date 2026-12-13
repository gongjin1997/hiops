// 首页和运行指标共用同一份 UTC 日数据和筛选口径。
import { useQuery } from "@tanstack/react-query";
import type { KeyboardEvent } from "react";
import { msg } from "@/i18n";
import { envApi, envHref } from "@/lib/env";
import { api } from "@/lib/request/client";
import { formatNumber } from "@/lib/format";

export interface OverviewDay {
  day: string;
  total: number;
  done: number;
  failed?: number;
}

export interface EnvOverview {
  nodes: number;
  online: number;
  artifacts: number;
  configs: number;
  days?: OverviewDay[];
}

export function useExecutionOverview(env: string, enabled: boolean) {
  return useQuery({
    queryKey: [env, "overview", 14, "UTC"],
    queryFn: () => api.get<EnvOverview>(envApi(env, "/overview"), { query: { days: 14, timezone: "UTC" } }),
    enabled,
    staleTime: 20_000,
  });
}

function failures(days: OverviewDay[]) {
  if (days.length !== 7) return;
  let count = 0;
  for (const { failed } of days) {
    if (failed == null || !Number.isInteger(failed) || failed < 0) return;
    count += failed;
  }
  return count;
}

export function executionTrend(input: OverviewDay[] = []) {
  // 缺日不能拼成连续七天。日期串本身就是 UTC 日历标签，不转换为本地时间。
  const days = Array.isArray(input) && input.every((d, i) => {
    if (!d || !/^\d{4}-\d{2}-\d{2}$/.test(d.day) || !Number.isInteger(d.total) || d.total < 0) return false;
    const t = Date.parse(d.day);
    return new Date(t).getUTCDate() === Number(d.day.slice(-2)) && (!i || t - Date.parse(input[i - 1].day) === 86400000);
  }) ? input : [];
  const last = days.slice(-7);
  const failed = failures(last);
  const previous = failures(days.slice(-14, -7));
  return {
    days,
    total: days.reduce((n, d) => n + d.total, 0),
    done: days.every((d) => Number.isInteger(d.done) && d.done >= 0) ? days.reduce((n, d) => n + d.done, 0) : undefined,
    from: last[0]?.day,
    to: last.at(-1)?.day,
    failed,
    delta: failed !== undefined && previous !== undefined ? failed - previous : undefined,
  };
}

export function activateSpace(e: KeyboardEvent) {
  if (e.key !== " " || !(e.target instanceof HTMLAnchorElement) || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
  e.preventDefault();
  if (!e.repeat) e.target.click();
}

export function failedTile(env: string, trend: ReturnType<typeof executionTrend>, canRead: boolean) {
  const { failed, from, to } = trend;
  return {
    label: msg.home.stats.failed7d,
    value: failed !== undefined ? formatNumber(failed) : msg.common.empty,
    unit: msg.home.stats.unitCount,
    to: canRead && failed !== undefined ? envHref(env, `ops/runs?from=${from}&to=${to}&status=failed`) : undefined,
  };
}

export function dayLink(env: string, d: OverviewDay) {
  const K = msg.monitor.metrics;
  const label = [d.day, K.chartTotal + d.total, K.chartDone + (d.done ?? msg.common.empty),
    K.chartFailed + (d.failed ?? msg.common.empty)].join(" · ");
  return { to: envHref(env, `ops/runs?from=${d.day}&to=${d.day}`), "aria-label": label, onKeyDown: activateSpace };
}
