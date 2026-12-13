// 调用记录（DESIGN.md 7.10，P1）：按时间倒序分页列出对外接口与试调请求；敏感字段已脱敏，只读详情抽屉查看响应摘要。
import { useMemo, useState } from "react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { CodeViewer } from "@/components/Code/Code";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { TimeRangeFilter } from "@/components/Toolbar/TimeRange";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import type { Tone } from "@/lib/status";
import { useGatewayCalls, useGatewayRules, type GatewayCall } from "../api";

const A = msg.api;
const C = A.calls;

const outcomeTone = (o?: string): Tone =>
  o === "success" ? "success" : o === "rate_limited" ? "warning" : o ? "error" : "neutral";

export function CallsPage() {
  const env = useRequiredEnvId();
  const list = useListState({ filterKeys: ["ruleId", "outcome", "range", "from", "to"] });
  const rules = useGatewayRules(env);
  const calls = useGatewayCalls(env, {
    caller: list.q || undefined,
    ruleId: list.filters.ruleId,
    outcome: list.filters.outcome,
    range: list.filters.range,
    from: list.filters.from,
    to: list.filters.to,
    limit: list.pageSize,
    offset: (list.page - 1) * list.pageSize,
  });
  const [open, setOpen] = useState<GatewayCall | null>(null);

  const ruleOptions = useMemo(
    () => (rules.data?.items ?? []).map((r) => ({ value: r.id, label: r.name })),
    [rules.data],
  );
  const ruleNameMap = useMemo(() => new Map(ruleOptions.map((o) => [o.value, o.label])), [ruleOptions]);

  const columns: Column<GatewayCall>[] = [
    { key: "time", title: C.cols.time, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "rule", title: C.cols.rule, render: (_, r) => r.name || ruleNameMap.get(r.ruleId) || msg.common.empty },
    { key: "caller", title: C.cols.caller, render: (_, r) => <Mono>{r.appId || r.callerId || msg.common.empty}</Mono> },
    { key: "method", title: C.cols.method, width: 88, render: (_, r) => <Tag outline><Mono>{r.method}</Mono></Tag> },
    { key: "status", title: C.cols.status, width: 96, render: (_, r) => (r.status !== undefined ? <Mono>{r.status}</Mono> : msg.common.empty) },
    { key: "elapsed", title: C.cols.elapsed, width: 100, render: (_, r) => (r.elapsedMs !== undefined ? C.ms(r.elapsedMs) : msg.common.empty) },
    {
      key: "outcome",
      title: C.cols.outcome,
      width: 112,
      render: (_, r) => <StatusDot tone={outcomeTone(r.outcome)}>{C.outcomes[r.outcome ?? ""] ?? r.outcome ?? msg.common.empty}</StatusDot>,
    },
    { key: "ops", title: C.cols.actions, width: 88, render: (_, r) => <RowActions actions={[{ key: "detail", label: A.common.detail, onClick: () => setOpen(r) }]} /> },
  ];

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search }}
        filters={[
          { key: "ruleId", label: C.rule, value: list.filters.ruleId, onChange: (v) => list.setFilter("ruleId", v), options: ruleOptions, showSearch: true },
          {
            key: "outcome",
            label: C.outcome,
            value: list.filters.outcome,
            onChange: (v) => list.setFilter("outcome", v),
            options: Object.entries(C.outcomes).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={calls.dataUpdatedAt}
        onRefresh={() => void calls.refetch()}
        refreshing={calls.isFetching}
      >
        <TimeRangeFilter
          range={list.filters.range}
          from={list.filters.from}
          to={list.filters.to}
          onChange={(v) => { list.setFilter("range", v.range); list.setFilter("from", v.from); list.setFilter("to", v.to); }}
        />
      </Toolbar>
      <DataTable<GatewayCall>
        columns={columns}
        rowKey={(r) => r.id}
        data={calls.data?.items}
        query={calls}
        total={calls.data?.total ?? 0}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{ title: C.emptyTitle, description: C.emptyDesc }}
        noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav["api.calls"]}
      />
      <FormDrawer open={!!open} title={C.drawerTitle} onClose={() => setOpen(null)} onSubmit={() => setOpen(null)} readOnly>
        {open && (
          <VStack gap={24}>
            <Descriptions
              columns={2}
              items={[
                { label: C.cols.time, value: <Time value={open.createdAt} /> },
                { label: C.cols.rule, value: open.name || ruleNameMap.get(open.ruleId) || msg.common.empty },
                { label: C.callerType, value: C.callerTypes[open.callerType] ?? open.callerType },
                { label: C.cols.caller, value: <Mono>{open.appId || open.callerId || msg.common.empty}</Mono> },
                { label: C.cols.method, value: <Mono>{open.method}</Mono> },
                { label: C.requestPath, value: <Mono>{open.requestPath || msg.common.empty}</Mono> },
                { label: C.cols.status, value: open.status !== undefined ? <Mono>{open.status}</Mono> : msg.common.empty },
                { label: C.upstreamStatus, value: open.upstreamStatus !== undefined ? <Mono>{open.upstreamStatus}</Mono> : msg.common.empty },
                { label: C.cols.elapsed, value: open.elapsedMs !== undefined ? C.ms(open.elapsedMs) : msg.common.empty },
                { label: C.cols.outcome, value: <StatusDot tone={outcomeTone(open.outcome)}>{C.outcomes[open.outcome ?? ""] ?? open.outcome ?? msg.common.empty}</StatusDot> },
              ]}
            />
            {open.limitUnit && (
              <Descriptions
                columns={2}
                items={[
                  { label: C.limitInfo, value: `${open.limitUnit}: ${open.observedLimit ?? 0} / ${open.configuredLimit ?? 0}` },
                ]}
              />
            )}
            <VStack gap={12}>
              <SectionTitle>{C.responseInfo}</SectionTitle>
              <CodeViewer value={open.responseInfo || msg.common.empty} language="text" ariaLabel={C.responseInfo} minHeight={140} />
            </VStack>
          </VStack>
        )}
      </FormDrawer>
    </PageCard>
  );
}
