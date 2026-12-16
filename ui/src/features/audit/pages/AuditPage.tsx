// 环境审计日志（DESIGN.md 7.10、7.16，P1）：环境内全部业务写操作审计，游标翻页、只读、敏感字段服务端脱敏、展示签名校验状态。
import { useMemo, useState } from "react";
import { useSearchParams } from "react-router";
import { Button, Skeleton } from "antd";
import { useMe, useNavigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { ForbiddenState } from "@/components/States/States";
import { MoreFilters } from "../MoreFilters";
import { ExportButton } from "../ExportButton";
import L from "../messages.json";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { CodeViewer } from "@/components/Code/Code";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, StatusTag } from "@/components/Status/Status";
import { rangeToQuery, TimeRangeFilter } from "@/components/Toolbar/TimeRange";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useRequiredEnvId } from "@/lib/env";
import { useCursorPager, useListState } from "@/lib/list";
import type { Tone } from "@/lib/status";
import { identity, useEnvAuditLogs, type EnvAuditEntry, type Scope } from "../api";

const T = msg.audit;

const outcomeTone = (o: string): Tone => (o === "success" ? "success" : o === "denied" || o === "failure" || o === "failed" ? "error" : "neutral");
const signTone = (v: string): Tone => (v === "verified" ? "success" : v === "invalid" ? "error" : "warning");

export function AuditPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const nav = useNavigation(env);
  const actor = identity(env, me.data, nav.data);
  if (me.isFetching || nav.isFetching) return <Skeleton active />;
  if (!actor || me.error || nav.error) return <ForbiddenState description={L.denied} />;
  return <AuditScope scope={{ env, actor }} key={actor} />;
}

const filterKeys = ["actor", "actorType", "action", "object", "resourceType", "outcome", "range", "from", "to"];

function AuditScope({ scope }: { scope: Scope }) {
  const list = useListState({ filterKeys });
  const [generation, refresh] = useState(0);
  const [revoked, revoke] = useState(false);
  const { range, from, to, ...fields } = list.filters;
  const fixed = range === "custom" || !range && !!(from || to);
  const key = JSON.stringify([list.q, fields, range ?? (fixed ? "custom" : "7d"), fixed && from, fixed && to, generation]);
  if (revoked) return <ForbiddenState description={L.denied} />;
  return <Results key={key} list={list} scope={scope} generation={generation} reload={() => refresh(n => n + 1)} revoke={() => revoke(true)} />;
}

type Props = { scope: Scope; generation: number; list: ReturnType<typeof useListState>; reload: () => void; revoke: () => void };

function Results({ list, scope, generation, reload, revoke }: Props) {
  const [params, setParams] = useSearchParams();
  const { range, from, to, ...fields } = list.filters;
  const relative = range !== "custom" && (!!range || !(from || to));
  // 首次读取冻结相对时间。游标链接同时记录边界，刷新和换条件再建立新范围。
  const [window] = useState(() => {
    if (!relative || (list.before && from && to)) return { from, to };
    if (range === "all") return {};
    const start = rangeToQuery(range).from;
    return { from: start, to: new Date().toJSON() };
  });
  const query = { q: list.q || undefined, ...fields, ...window };
  const change = (changes: Record<string, string | undefined>, paging = false) => {
    const next = new URLSearchParams(params);
    if (!paging) {
      next.delete("before");
      if (relative) { next.delete("from"); next.delete("to"); }
    }
    for (const [name, value] of Object.entries(changes)) {
      if (value) next.set(name, value);
      else next.delete(name);
    }
    setParams(next, { replace: true });
  };
  const logs = useEnvAuditLogs(scope, query, list.before, generation);
  const data = logs.error || logs.isFetching ? undefined : logs.data;
  const next = data?.next;
  const pager = useCursorPager({ ...list, setBefore: before => {
    change({ before, ...window, range: range ?? (relative ? "7d" : "custom") }, true);
  } }, next);
  const [detail, setDetail] = useState<{ row: EnvAuditEntry; page: string }>();
  const open = detail && detail.page === list.before && data?.items.includes(detail.row) ? detail.row : null;

  const columns: Column<EnvAuditEntry>[] = useMemo(
    () => [
      { key: "time", title: T.cols.time, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.occurredAt} /> },
      {
        key: "actor",
        title: T.cols.actor,
        render: (_, r) => <Person name={r.actorName || r.actorId} username={r.actorType !== "user" ? T.actorType[r.actorType] ?? r.actorType : undefined} />,
      },
      { key: "action", title: T.cols.action, render: (_, r) => <Mono>{r.action}</Mono> },
      {
        key: "object",
        title: T.cols.object,
        render: (_, r) => (r.resourceType || r.resourceId ? <Mono>{[r.resourceType, r.resourceId].filter(Boolean).join(" / ")}</Mono> : msg.common.empty),
      },
      { key: "outcome", title: T.cols.outcome, width: 112, render: (_, r) => <StatusDot tone={outcomeTone(r.outcome)}>{T.outcomes[r.outcome] ?? r.outcome}</StatusDot> },
      { key: "source", title: T.cols.source, render: (_, r) => <Mono>{r.sourceIp || msg.common.empty}</Mono> },
      { key: "ops", title: T.cols.actions, width: 88, render: (_, r) => <RowActions actions={[{ key: "detail", label: T.detail, onClick: () => setDetail({ row: r, page: list.before }) }]} /> },
    ],
    [list.before],
  );

  const denied = isApiError(logs.error) && [401, 403, 404].includes(logs.error.status);
  const incomplete = data?.hasMore && !next;
  const refresh = () => { change({}); reload(); };
  if (denied) return <ForbiddenState description={L.denied} />;
  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: q => change({ q: q.trim() }), placeholder: T.search }}
        filters={[{
          key: "outcome",
          label: T.outcome,
          value: list.filters.outcome,
          onChange: outcome => change({ outcome }),
          options: Object.entries(T.outcomes).map(([value, label]) => ({ value, label })),
        }]}
        moreFilters={<MoreFilters values={fields} change={change} />}
        actions={<ExportButton key={list.before} scope={scope} query={query} revoke={revoke}
          disabled={!data?.items.length || !!incomplete} />}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={logs.dataUpdatedAt}
        onRefresh={refresh}
        refreshing={logs.isFetching}
      >
        <TimeRangeFilter
          allowAll
          range={relative ? range : "custom"}
          from={list.filters.from}
          to={list.filters.to}
          onChange={v => change({ range: v.range, from: v.from, to: v.to })}
        />
      </Toolbar>
      {incomplete && <Notice type="warning">{L.legacy}</Notice>}
      {logs.error && list.before && <Button onClick={refresh}>{L.firstPage}</Button>}
      <DataTable<EnvAuditEntry>
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={data?.items}
        query={{ ...logs, error: logs.error ? new Error(L.readFailed) : null }}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav.audit}
      />
      <FormDrawer open={!!open} title={open ? T.drawerTitle(open.action) : ""} onClose={() => setDetail(undefined)} onSubmit={() => setDetail(undefined)} readOnly>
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
