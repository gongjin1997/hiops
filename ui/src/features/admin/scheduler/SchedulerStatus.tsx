// 集成配置 › 运行与保留的“后台任务”（docs/design/页面设计.md 7.10，P6-15）：读 GET /system/scheduler/status，
// 每类后台任务一行（排队、执行中、需要关注），展开行看这类任务最近 10 次失败。表格嵌在分区里，全部列在约 700 宽内放得下（DESIGN.md 5.6）。
import { useMemo } from "react";
import { Button, Flex } from "antd";
import type { FailureSummary, KindStatus } from "@/api/schema";
import { msg } from "@/i18n";
import { formatDuration } from "@/lib/format";
import { labelOf } from "@/lib/status";
import { useSchedulerStatus, useSystemEnvironments } from "../api";
import L from "./messages.json";
import s from "../admin.module.css";
import { DataTable, Hint, LOADED, Mono, SectionTitle, Status, StatusTag, Time, TIME_WIDTH, rowExpansion, type Column } from "@/foundation";

const n = (v?: number) => v ?? 0;
const fill = (text: string, key: string, value: string | number) => text.replace(`{${key}}`, String(value));
const kindName = (k: KindStatus) => labelOf(L.kinds, k.name, "admin.schedulerKind");

function Queue({ k }: { k: KindStatus }) {
  const lag = n(k.maxLagSeconds);
  return (
    <Flex vertical>
      <span>{n(k.queuedCount)}</span>
      {lag > 0 && <Hint>{fill(L.lag, "time", formatDuration(lag))}</Hint>}
    </Flex>
  );
}

function Attention({ k }: { k: KindStatus }) {
  const tags = [
    n(k.expiredRunningCount) > 0 && <StatusTag key="e" tone="warning">{fill(L.expired, "n", n(k.expiredRunningCount))}</StatusTag>,
    n(k.reconcileCount) > 0 && <StatusTag key="r" tone="warning">{fill(L.reconcile, "n", n(k.reconcileCount))}</StatusTag>,
    n(k.failedCount24h) > 0 && <StatusTag key="f" tone="error">{fill(L.failed, "n", n(k.failedCount24h))}</StatusTag>,
  ].filter(Boolean);
  return tags.length ? <Flex wrap gap={4}>{tags}</Flex> : <Hint>{L.normal}</Hint>;
}

function Failures({ k, envName }: { k: KindStatus; envName: (id?: string) => string }) {
  const cols: Column<FailureSummary>[] = [
    { key: "time", title: L.cols.time, width: TIME_WIDTH, render: (_, f) => <Time value={f.updatedAt} /> },
    { key: "env", title: L.cols.env, width: 120, render: (_, f) => envName(f.env) },
    { key: "state", title: L.cols.state, width: 104, render: (_, f) => <Status domain="schedulerFailure" value={f.state} /> },
    { key: "attempts", title: L.cols.attempts, width: 72, render: (_, f) => n(f.attempts) },
    { key: "error", title: L.cols.error, render: (_, f) => <Mono>{f.lastError || msg.common.empty}</Mono> },
  ];
  return (
    <DataTable<FailureSummary>
      variant="inset"
      noFoot
      rowKey={(f) => String(f.taskId)}
      columns={cols}
      data={k.recentFailures ?? []}
      query={LOADED}
      empty={{ title: L.noFailures }}
      ariaLabel={`${L.show} · ${kindName(k)}`}
    />
  );
}

export function SchedulerStatus() {
  const status = useSchedulerStatus();
  const envs = useSystemEnvironments();
  const envName = useMemo(() => {
    const names = new Map((envs.data ?? []).map((e) => [e.id, e.name]));
    return (id?: string) => (id ? names.get(id) ?? id : L.platform);
  }, [envs.data]);

  const cols: Column<KindStatus>[] = [
    {
      key: "name",
      title: L.cols.name,
      render: (_, k) => (
        <Flex vertical>
          <span>{kindName(k)}</span>
          <Mono secondary>{k.name}</Mono>
        </Flex>
      ),
    },
    { key: "queued", title: L.cols.queued, width: 120, render: (_, k) => <Queue k={k} /> },
    { key: "running", title: L.cols.running, width: 88, render: (_, k) => n(k.runningCount) },
    { key: "attention", title: L.cols.attention, width: 200, render: (_, k) => <Attention k={k} /> },
  ];

  return (
    <div className={s.formCard}>
      <SectionTitle
        extra={<>
          {status.data?.generatedAt && <Hint>{L.updated} <Time value={status.data.generatedAt} /></Hint>}
          <Button size="small" onClick={() => void status.refetch()} loading={status.isFetching}>{msg.common.refresh}</Button>
        </>}
      >
        {L.title}
      </SectionTitle>
      <Hint>{L.intro}</Hint>
      <DataTable<KindStatus>
        variant="inset"
        noFoot
        rowKey={(k) => k.name ?? ""}
        columns={cols}
        data={status.data?.kinds}
        query={status}
        empty={{ title: L.empty }}
        expandable={rowExpansion<KindStatus>({ show: L.show, hide: L.hide, name: kindName, render: (k) => <Failures k={k} envName={envName} /> })}
        ariaLabel={L.title}
      />
    </div>
  );
}
