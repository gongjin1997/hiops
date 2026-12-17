// 调用记录（docs/design/页面设计.md 7.10，P1）：按时间倒序分页列出对外接口与试调请求；敏感字段已脱敏。
// 详情按地址里的编号读取（api/calls/{id}）：刷新、分享、从试调结果点过来都能打开同一条，只读抽屉查看响应摘要。
import { useMemo } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { Flex, Skeleton, Tag } from "antd";
import { msg } from "@/i18n";
import { CodeViewer } from "@/components/Code/Code";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { isApiError } from "@/lib/request/errors";
import type { Tone } from "@/lib/status";
import { useGatewayCall, useGatewayCalls, useGatewayRules, type GatewayCall } from "../api";
import { CopyText, DataTable, DescriptionList, EmptyState, ErrorState, FormDrawer, Mono, RowActions, SectionTitle, StatusDot, Time, TIME_WIDTH, type Column } from "@/foundation";

const A = msg.api;
const C = A.calls;

const outcomeTone = (o?: string): Tone =>
  o === "success" ? "success" : o === "rate_limited" ? "warning" : o ? "error" : "neutral";

/** 从列表点开时记下来，关闭时退回列表那一条历史；直接打开的地址关闭时换成列表地址。 */
interface OpenedFromList { fromList?: boolean }

export function CallsPage() {
  const env = useRequiredEnvId();
  const { id = "" } = useParams();
  const navigate = useNavigate();
  const location = useLocation();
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

  const ruleOptions = useMemo(
    () => (rules.data?.items ?? []).map((r) => ({ value: r.id, label: r.name })),
    [rules.data],
  );
  const ruleNameMap = useMemo(() => new Map(ruleOptions.map((o) => [o.value, o.label])), [ruleOptions]);

  const listPath = envHref(env, "api/calls");
  const openCall = (row: GatewayCall) =>
    navigate({ pathname: `${listPath}/${encodeURIComponent(row.id)}`, search: location.search }, { state: { fromList: true } satisfies OpenedFromList });
  const close = () => {
    if ((location.state as OpenedFromList | null)?.fromList) navigate(-1);
    else navigate({ pathname: listPath, search: location.search }, { replace: true });
  };

  const columns: Column<GatewayCall>[] = [
    { key: "time", title: C.cols.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "rule", title: C.cols.rule, render: (_, r) => r.name || ruleNameMap.get(r.ruleId) || msg.common.empty },
    { key: "caller", title: C.cols.caller, render: (_, r) => <Mono>{r.appId || r.callerId || msg.common.empty}</Mono> },
    { key: "method", title: C.cols.method, width: 88, render: (_, r) => <Tag variant="outlined"><Mono>{r.method}</Mono></Tag> },
    { key: "status", title: C.cols.status, width: 96, render: (_, r) => (r.status !== undefined ? <Mono>{r.status}</Mono> : msg.common.empty) },
    { key: "elapsed", title: C.cols.elapsed, width: 100, render: (_, r) => (r.elapsedMs !== undefined ? C.ms(r.elapsedMs) : msg.common.empty) },
    {
      key: "outcome",
      title: C.cols.outcome,
      width: 112,
      render: (_, r) => <StatusDot tone={outcomeTone(r.outcome)}>{C.outcomes[r.outcome ?? ""] ?? r.outcome ?? msg.common.empty}</StatusDot>,
    },
    { key: "ops", title: C.cols.actions, width: 88, render: (_, r) => <RowActions actions={[{ key: "detail", label: A.common.detail, onClick: () => openCall(r) }]} /> },
  ];

  return (
    <>
      <DataTable<GatewayCall>
        id="api.calls"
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
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: C.search },
          filters: [
            { key: "ruleId", label: C.rule, value: list.filters.ruleId, onChange: (v) => list.setFilter("ruleId", v), options: ruleOptions, showSearch: true },
            {
              key: "outcome",
              label: C.outcome,
              value: list.filters.outcome,
              onChange: (v) => list.setFilter("outcome", v),
              options: Object.entries(C.outcomes).map(([value, label]) => ({ value, label })),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: calls.dataUpdatedAt,
          onRefresh: () => void calls.refetch(),
          refreshing: calls.isFetching,
        }}
      />
      <FormDrawer open={!!id} title={C.drawerTitle} onClose={close} onSubmit={close} readOnly>
        {id && <CallDetail key={`${env}/${id}`} env={env} id={id} ruleNames={ruleNameMap} />}
      </FormDrawer>
    </>
  );
}

/** 只显示地址里这个编号的记录：换了编号或环境，迟到的旧响应不会显示出来。 */
function CallDetail({ env, id, ruleNames }: { env: string; id: string; ruleNames: Map<string, string> }) {
  const query = useGatewayCall(env, id);
  const call = query.data?.id === id ? query.data : undefined;
  if (query.error) {
    if (isApiError(query.error) && query.error.status === 404) return <EmptyState title={C.notFound} description={C.notFoundDesc(id)} />;
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }
  if (!call) return <Skeleton active paragraph={{ rows: 6 }} />;
  return (
    <Flex vertical gap={24}>
      <DescriptionList
        columns={2}
        items={[
          { label: C.callId, value: <CopyText value={call.id} />, span: 2 },
          { label: C.cols.time, value: <Time value={call.createdAt} /> },
          { label: C.cols.rule, value: call.name || ruleNames.get(call.ruleId) || msg.common.empty },
          { label: C.callerType, value: C.callerTypes[call.callerType] ?? call.callerType },
          { label: C.cols.caller, value: <Mono>{call.appId || call.callerId || msg.common.empty}</Mono> },
          { label: C.cols.method, value: <Mono>{call.method}</Mono> },
          { label: C.requestPath, value: <Mono>{call.requestPath || msg.common.empty}</Mono> },
          { label: C.cols.status, value: call.status !== undefined ? <Mono>{call.status}</Mono> : msg.common.empty },
          { label: C.upstreamStatus, value: call.upstreamStatus !== undefined ? <Mono>{call.upstreamStatus}</Mono> : msg.common.empty },
          { label: C.cols.elapsed, value: call.elapsedMs !== undefined ? C.ms(call.elapsedMs) : msg.common.empty },
          { label: C.cols.outcome, value: <StatusDot tone={outcomeTone(call.outcome)}>{C.outcomes[call.outcome ?? ""] ?? call.outcome ?? msg.common.empty}</StatusDot> },
        ]}
      />
      {call.limitUnit && (
        <DescriptionList
          columns={2}
          items={[
            { label: C.limitInfo, value: `${call.limitUnit}: ${call.observedLimit ?? 0} / ${call.configuredLimit ?? 0}` },
          ]}
        />
      )}
      <Flex vertical gap={12}>
        <SectionTitle>{C.responseInfo}</SectionTitle>
        <CodeViewer value={call.responseInfo || msg.common.empty} language="text" ariaLabel={C.responseInfo} minHeight={140} />
      </Flex>
    </Flex>
  );
}
