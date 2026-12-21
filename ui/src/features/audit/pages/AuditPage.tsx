// 环境审计日志（docs/design/页面设计.md 7.10、7.16，P1）：环境内全部业务写操作审计，游标翻页、只读、敏感字段服务端脱敏、展示签名校验状态。
import { useMemo, useState } from "react";
import { Button, Flex } from "antd";
import { useMe, useNavigation, useSiteTimezone } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { MoreFilters } from "../MoreFilters";
import { ExportButton } from "../ExportButton";
import L from "../messages.json";
import { msg } from "@/i18n";
import { CodeViewer } from "@/components/Code/Code";
import { useRequiredEnvId } from "@/lib/env";
import { useCursorPager, useListState, useWindowQuery } from "@/lib/list";
import { labelOf, statusOptions } from "@/lib/status";
import { formatAuditAction, formatAuditActor, formatAuditObject, formatAuditResourceType, isLongAuditId } from "@/lib/audit/format";
import { identity, useEnvAuditLogs, type EnvAuditEntry, type Scope } from "../api";
import { type Column, CopyText, DataTable, DescriptionList, ForbiddenState, FormDrawer, Mono, Notice, PageLoading, Person, rangeToQuery, RowActions, SectionTitle, Status, StatusBadge, Time, TIME_WIDTH, TimeRangeFilter } from "@/foundation";

const T = msg.audit;
const OUTCOME_OPTIONS = statusOptions("auditOutcome", ["success", "failure", "denied"]);

export function AuditPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const nav = useNavigation(env);
  const actor = identity(env, me.data, nav.data);
  if (me.isFetching || nav.isFetching) return <PageLoading />;
  if (!actor || me.error || nav.error) return <ForbiddenState description={L.denied} />;
  return <AuditScope scope={{ env, actor }} key={actor} />;
}

const filterKeys = ["actor", "actorType", "action", "object", "resourceType", "outcome", "range", "from", "to"];

function AuditScope({ scope }: { scope: Scope }) {
  const list = useListState({ filterKeys });
  const zone = useSiteTimezone();
  const [generation, refresh] = useState(0);
  const [revoked, revoke] = useState(false);
  const { range, from, to, ...fields } = list.filters;
  const fixed = range === "custom" || !range && !!(from || to);
  const key = JSON.stringify([list.q, fields, range ?? (fixed ? "custom" : "7d"), fixed && from, fixed && to, zone, generation]);
  if (revoked) return <ForbiddenState description={L.denied} />;
  return <Results key={key} list={list} scope={scope} zone={zone} generation={generation} reload={() => refresh(n => n + 1)} revoke={() => revoke(true)} />;
}

type Props = { scope: Scope; zone: string; generation: number; list: ReturnType<typeof useListState>; reload: () => void; revoke: () => void };

function Results({ list, scope, zone, generation, reload, revoke }: Props) {
  const { range, from, to, ...fields } = list.filters;
  const relative = range !== "custom" && (!!range || !(from || to));
  // 首次读取冻结相对时间。游标链接同时记录边界，刷新和换条件再建立新范围。
  const [window] = useState(() => {
    if (!relative || (list.before && from && to)) return rangeToQuery("custom", from, to, "7d", zone);
    if (range === "all") return {};
    const start = rangeToQuery(range, undefined, undefined, "7d", zone).from;
    return { from: start, to: new Date().toJSON() };
  });
  const query = { q: list.q || undefined, ...fields, ...window };
  const change = useWindowQuery(relative);
  const [first, setFirst] = useState<string>();
  const logs = useEnvAuditLogs(scope, query, list.before, generation, list.before ? undefined : first);
  const data = logs.error || logs.isFetching ? undefined : logs.data;
  const next = data?.next;
  const pager = useCursorPager({ ...list, setBefore: before => {
    if (!before) setFirst(data?.first);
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
        width: 140,
        render: (_, r) => <Person name={formatAuditActor(r.actorName, r.actorId)} username={r.actorType !== "user" ? labelOf(T.actorType, r.actorType, "audit.actorType") : undefined} />,
      },
      {
        key: "eventAction",
        title: T.cols.action,
        width: 180,
        render: (_, r) => <span title={r.action}>{formatAuditAction(r.action)}</span>,
      },
      {
        key: "object",
        title: T.cols.object,
        width: 180,
        render: (_, r) => {
          const obj = formatAuditObject(r.resourceType, r.resourceId);
          return obj.title ? <span title={obj.title}>{obj.text}</span> : msg.common.empty;
        },
      },
      { key: "outcome", title: T.cols.outcome, width: 96, render: (_, r) => <Status domain="auditOutcome" value={r.outcome} /> },
      { key: "source", title: T.cols.source, width: 136, defaultHidden: true, render: (_, r) => <Mono>{r.sourceIp || msg.common.empty}</Mono> },
      { key: "ops", title: T.cols.actions, width: 76, render: (_, r) => <RowActions actions={[{ key: "detail", label: T.detail, onClick: () => setDetail({ row: r, page: list.before }) }]} /> },
    ],
    [list.before],
  );

  const denied = isApiError(logs.error) && [401, 403, 404].includes(logs.error.status);
  const incomplete = data?.hasMore && !next;
  const canRestart = typeof data?.first === "string" && !!data.first.trim();
  const refresh = () => { change({}); reload(); };
  if (denied) return <ForbiddenState description={L.denied} />;
  return (
    <>
      <DataTable<EnvAuditEntry>
        id="audit.logs"
        toolbar={{
          search: { value: list.q, onChange: q => change({ q: q.trim() }), placeholder: T.search },
          filters: [{
            key: "outcome",
            label: T.outcome,
            value: list.filters.outcome,
            onChange: outcome => change({ outcome }),
            options: OUTCOME_OPTIONS,
          }],
          moreFilters: <MoreFilters values={fields} change={change} />,
          actions: <ExportButton key={list.before} scope={scope} query={query} first={canRestart ? data?.first : undefined} revoke={revoke}
            disabled={!data?.items.length || !!incomplete} />,
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: logs.dataUpdatedAt,
          onRefresh: refresh,
          refreshing: logs.isFetching,
          children: <TimeRangeFilter
            allowAll
            timezone={zone}
            range={relative ? range : "custom"}
            from={list.filters.from}
            to={list.filters.to}
            onChange={v => change({ range: v.range, from: v.from, to: v.to })}
          />,
        }}
        notice={
          <>
            {!!data?.items.length && !canRestart && !incomplete && <Notice type="warning">{L.noExport}</Notice>}
            {incomplete && <Notice type="warning">{L.legacy}</Notice>}
            {logs.error && list.before && <Button onClick={refresh}>{L.firstPage}</Button>}
          </>
        }
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={data?.items}
        query={{ ...logs, error: logs.error ? new Error(L.readFailed) : null }}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav.audit}
      />
      <FormDrawer open={!!open} title={open ? T.drawerTitle(formatAuditAction(open.action)) : ""} onClose={() => setDetail(undefined)} onSubmit={() => setDetail(undefined)} readOnly>
        {open && (
          <Flex vertical gap={24}>
            <DescriptionList
              columns={2}
              items={[
                { label: T.cols.time, value: <Time value={open.occurredAt} /> },
                {
                  label: T.cols.actor,
                  value: open.actorId && isLongAuditId(open.actorId) ? (
                    <Flex gap={8} wrap align="center">
                      <Person name={formatAuditActor(open.actorName, open.actorId)} />
                      <CopyText value={open.actorId} head={8} />
                    </Flex>
                  ) : (
                    <Person name={formatAuditActor(open.actorName, open.actorId)} username={open.actorId} />
                  ),
                },
                {
                  label: T.cols.action,
                  value: (
                    <Flex gap={8} wrap align="center">
                      <span>{formatAuditAction(open.action)}</span>
                      <Mono>{open.action}</Mono>
                    </Flex>
                  ),
                },
                { label: T.cols.outcome, value: <Status domain="auditOutcome" value={open.outcome} /> },
                {
                  label: T.cols.object,
                  value: open.resourceType || open.resourceId ? (
                    <Flex gap={8} wrap align="center">
                      {open.resourceType && <span>{formatAuditResourceType(open.resourceType)}</span>}
                      {open.resourceId && (
                        isLongAuditId(open.resourceId)
                          ? <CopyText value={open.resourceId} head={8} />
                          : <Mono>{open.resourceId}</Mono>
                      )}
                    </Flex>
                  ) : msg.common.empty,
                },
                { label: T.cols.source, value: <Mono>{open.sourceIp}</Mono> },
                { label: L.count, value: <CopyText value={String(open.id)} /> },
                { label: T.requestId, value: open.requestId ? <CopyText value={open.requestId} head={isLongAuditId(open.requestId) ? 8 : undefined} /> : msg.common.empty },
                { label: T.sign, value: <StatusBadge domain="auditSign" value={open.verificationStatus} /> },
              ]}
            />
            <Flex vertical gap={12}>
              <SectionTitle>{T.data}</SectionTitle>
              <Notice type="info">{T.redactedNote}</Notice>
              <CodeViewer value={JSON.stringify(open.detail ?? {}, null, 2)} language="json" ariaLabel={T.data} minHeight={160} />
            </Flex>
          </Flex>
        )}
      </FormDrawer>
    </>
  );
}
