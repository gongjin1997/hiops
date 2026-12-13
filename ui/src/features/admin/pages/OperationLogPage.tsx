// 操作日志（DESIGN.md 7.10，P1）：全平台的系统操作日志、登录与账号事件；敏感字段已脱敏；游标翻页；只对平台管理员显示。
import { useMemo, useState } from "react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { TimeRangeFilter } from "@/components/Toolbar/TimeRange";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { StatusDot, StatusTag } from "@/components/Status/Status";
import { Mono, Time, CopyText, Person } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { FormDrawer } from "@/components/Overlay/Forms";
import { CodeViewer } from "@/components/Code/Code";
import { Notice } from "@/components/Notice/Notice";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { useCursorPager, useListState } from "@/lib/list";
import type { Tone } from "@/lib/status";
import { useOperationLogs, type AuditEntry } from "../api";

const T = msg.admin.opLog;

const outcomeTone = (o: string): Tone => (o === "success" ? "success" : o === "denied" || o === "failure" || o === "failed" ? "error" : "neutral");
const signTone = (v: string): Tone => (v === "verified" ? "success" : v === "invalid" ? "error" : "warning");

export function OperationLogPage() {
  const list = useListState({ filterKeys: ["outcome", "range", "from", "to"] });
  const query = {
    q: list.q || undefined,
    outcome: list.filters.outcome,
    range: list.filters.range,
    from: list.filters.from,
    to: list.filters.to,
    before: list.before || undefined,
  };
  const logs = useOperationLogs(query);
  const items = logs.data?.items ?? [];
  const next = logs.data?.hasMore ? String(items[items.length - 1]?.id ?? "") : undefined;
  const pager = useCursorPager(list, next);
  const [open, setOpen] = useState<AuditEntry | null>(null);

  const columns: Column<AuditEntry>[] = useMemo(
    () => [
      { key: "time", title: T.cols.time, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.occurredAt} /> },
      { key: "actor", title: T.cols.actor, render: (_, r) => <Person name={r.actorName || r.actorId} username={r.actorType !== "user" ? T.actorType[r.actorType] ?? r.actorType : undefined} /> },
      { key: "action", title: T.cols.action, render: (_, r) => <Mono>{r.action}</Mono> },
      { key: "object", title: T.cols.object, render: (_, r) => (r.resourceType || r.resourceId ? <Mono>{[r.resourceType, r.resourceId].filter(Boolean).join(" / ")}</Mono> : msg.common.empty) },
      { key: "outcome", title: T.cols.outcome, width: 120, render: (_, r) => <StatusDot tone={outcomeTone(r.outcome)}>{T.outcomes[r.outcome] ?? r.outcome}</StatusDot> },
      { key: "source", title: T.cols.source, render: (_, r) => <Mono>{r.sourceIp || msg.common.empty}</Mono> },
      { key: "ops", title: T.cols.actions, render: (_, r) => <RowActions actions={[{ key: "detail", label: T.detail, onClick: () => setOpen(r) }]} /> },
    ],
    [],
  );

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: T.search }}
        filters={[
          {
            key: "outcome", label: T.outcome, value: list.filters.outcome, onChange: (v) => list.setFilter("outcome", v),
            options: Object.entries(T.outcomes).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={logs.dataUpdatedAt}
        onRefresh={() => void logs.refetch()}
        refreshing={logs.isFetching}
      >
        <TimeRangeFilter
          range={list.filters.range}
          from={list.filters.from}
          to={list.filters.to}
          onChange={(v) => { list.setFilter("range", v.range); list.setFilter("from", v.from); list.setFilter("to", v.to); }}
        />
      </Toolbar>
      <DataTable<AuditEntry>
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={logs.data?.items}
        query={logs}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav["admin.operationLog"]}
      />
      <FormDrawer open={!!open} title={open ? T.drawerTitle(open.action) : ""} onClose={() => setOpen(null)} onSubmit={() => setOpen(null)} readOnly>
        {open && (
          <VStack gap={24}>
            <Descriptions
              columns={2}
              items={[
                { label: T.cols.time, value: <Time value={open.occurredAt} /> },
                { label: T.cols.actor, value: <Person name={open.actorName || open.actorId} username={open.actorId} /> },
                { label: T.cols.action, value: <Mono>{open.action}</Mono> },
                { label: T.cols.outcome, value: <StatusDot tone={outcomeTone(open.outcome)}>{T.outcomes[open.outcome] ?? open.outcome}</StatusDot> },
                { label: T.cols.object, value: <Mono>{[open.resourceType, open.resourceId].filter(Boolean).join(" / ") || msg.common.empty}</Mono> },
                { label: T.cols.source, value: <Mono>{open.sourceIp}</Mono> },
                { label: T.requestId, value: <CopyText value={open.requestId} /> },
                { label: T.sign, value: <StatusTag tone={signTone(open.verificationStatus)}>{T.signStatus[open.verificationStatus] ?? open.verificationStatus}</StatusTag> },
              ]}
            />
            <VStack gap={12}>
              <SectionTitle>{T.data}</SectionTitle>
              <Notice type="info">{T.redactedNote}</Notice>
              <CodeViewer value={JSON.stringify(open.detail ?? {}, null, 2)} language="json" ariaLabel={T.data} minHeight={160} />
            </VStack>
          </VStack>
        )}
      </FormDrawer>
    </PageCard>
  );
}
