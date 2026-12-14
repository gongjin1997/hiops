// 执行记录（DESIGN.md 7.10，P1）：统一汇聚运维作业、应用堆栈、发布、交付与编排的跨引擎执行记录。
import { useMemo } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { DatePicker, Skeleton } from "antd";
import dayjs from "dayjs";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useBootstrapInfo, usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { formatDate } from "@/lib/format";
import { calendarDay, dateLabel, executionBoundary, siteTimezone, zoneId } from "@/lib/format/calendar";
import { useListState } from "@/lib/list";
import { executionHref } from "@/lib/executions/links";
import { useUnifiedExecutions, type UnifiedExecutionRecord } from "../api";
import { execStatusTone } from "../util";
import s from "../ops.module.css";

const R = msg.ops.runs;
const ST = msg.ops.execStatus;
const TP = msg.ops.execType;

export function RunsPage() {
  const env = useRequiredEnvId();
  const boot = useBootstrapInfo();
  const zone = siteTimezone(boot.data?.site?.timezone);
  if (boot.isPending || boot.isFetching) return <Card fill><Skeleton active /></Card>;
  if (boot.error || !zoneId(zone)) {
    return <Card fill><ErrorState error={boot.error ?? new Error(msg.shell.site.invalidHint)} onRetry={() => void boot.refetch()} /></Card>;
  }
  return <RunList key={JSON.stringify([env, zone])} env={env} zone={zone} />;
}

function RunList({ env, zone }: { env: string; zone: string }) {
  const navigate = useNavigate();
  const { has } = usePermissions(env);
  const [params, setParams] = useSearchParams();
  const list = useListState({ filterKeys: ["type", "status", "from", "to"] });
  const { type, status, from, to } = list.filters;
  const bounds = useMemo(() => ({
    from: executionBoundary(from, zone, false),
    to: executionBoundary(to, zone, true),
  }), [zone, from, to]);
  const query = useUnifiedExecutions(env, {
    type, status, ...bounds, q: list.q || undefined, limit: list.pageSize, offset: (list.page - 1) * list.pageSize,
  }, zone);
  const pickerDay = (value?: string) => {
    if (!value) return null;
    const label = dateLabel.test(value) ? calendarDay(value) : formatDate(value, zone);
    return label && calendarDay(label) ? dayjs(label) : null;
  };
  // 筛选成对更新，避免产生只有一个日期或沿用原页码的中间请求。每次导航都能前进、后退。
  function change(values: Record<string, string | undefined>) {
    const next = new URLSearchParams(params);
    next.delete("page");
    next.delete("before");
    for (const [key, value] of Object.entries(values)) {
      if (value) next.set(key, value);
      else next.delete(key);
    }
    setParams(next);
  }
  const reset = () => change({ type: undefined, status: undefined, from: undefined, to: undefined, q: undefined });
  const targetHref = (record: UnifiedExecutionRecord) => executionHref(env, record, has);

  const cols: Column<UnifiedExecutionRecord>[] = [
    {
      key: "name",
      title: R.cols.name,
      render: (_, r) => {
        const to = targetHref(r);
        return to ? <NameLink to={to}>{r.name}</NameLink> : r.name;
      },
    },
    { key: "type", title: R.cols.type, width: 132, render: (_, r) => <Tag>{r.typeLabel || TP[r.type] || msg.common.empty}</Tag> },
    { key: "obj", title: R.cols.object, ellipsis: true, render: (_, r) => (r.object ? <Mono>{r.object}</Mono> : msg.common.empty) },
    {
      key: "st",
      title: R.cols.status,
      width: 132,
      render: (_, r) => <StatusDot tone={execStatusTone(r.status)}>{ST[r.status] ?? r.status}</StatusDot>,
    },
    { key: "actor", title: R.cols.actor, width: 120, render: (_, r) => <Person name={r.actor} /> },
    { key: "start", title: R.cols.startedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.startedAt} /> },
    { key: "end", title: R.cols.finishedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.finishedAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: 96,
      render: (_, r) => {
        const to = targetHref(r);
        return to ? <RowActions actions={[{ key: "d", label: R.detail, onClick: () => navigate(to) }]} /> : msg.common.empty;
      },
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, width: 208, onChange: (q) => change({ q: q.trim() }), placeholder: R.search }}
        filters={[
          {
            key: "type",
            width: 132,
            label: R.type,
            value: type,
            onChange: (v) => change({ type: v }),
            options: Object.entries(TP).map(([value, label]) => ({ value, label })),
          },
          {
            key: "status",
            width: 132,
            label: R.status,
            value: status,
            onChange: (v) => change({ status: v }),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ]}
        moreFilters={
          <DatePicker.RangePicker
            className={s.dates}
            format="YYYY-MM-DD"
            value={[pickerDay(from), pickerDay(to)]}
            allowEmpty={[true, true]}
            onChange={(_, dates) => change({ from: dates?.[0], to: dates?.[1] })}
          />
        }
        filtered={list.filtered}
        onReset={reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
      />
      <DataTable<UnifiedExecutionRecord>
        columns={cols}
        data={query.data?.items}
        total={query.data?.total}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(page, size) => change({
          page: page > 1 ? String(page) : undefined,
          pageSize: size !== 20 ? String(size) : undefined,
        })}
        rowKey={(r) => `${r.type}:${r.id}:${r.detailPath}`}
        query={query}
        empty={{ title: R.empty, description: R.emptyDesc }}
        noMatch={list.filtered && { title: R.noMatch, onClear: reset }}
      />
    </Card>
  );
}
