// 调用记录（页面设计「调用记录」，列表模式）：按时间倒序列出对外接口与试调请求，游标翻页（DESIGN.md「分页」）；敏感字段已脱敏。
// 详情按地址里的编号读取（api/calls/{id}）：刷新、分享、从试调结果点过来都能打开同一条，只读抽屉查看响应摘要。
import { useId, useMemo } from 'react'
import { hueOf } from '@/lib/kind'
import { useLocation, useParams } from '@/lib/router'

import { msg } from '@/i18n'
import M from '../gatewayMessages.json'
import { useMe, useNavigation, useSiteTimezone } from '@/lib/auth'
import { CodeViewer } from '@/domain/Code/Code'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useCursorPager, useListState, useWindowQuery } from '@/lib/list'
import { labelOf } from '@/lib/status'
import { isApiError } from '@/lib/request/errors'
import { useGatewayCall, useGatewayCalls, useGatewayRules, type GatewayCall } from '../api'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  EmptyState,
  ErrorState,
  ForbiddenState,
  FormDrawer,
  Loading,
  Mono,
  NameLink,
  Notice,
  SectionTitle,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  useCloseOverlay,
  useOpenOverlay,
} from '@/kit'

const A = msg.api
const C = A.calls
const PAGE_SIZE = 50
/** 接口只能按准确的状态码筛，这里列常见的；从链接带进来的别的码也留着，不然看不出按什么筛了 */
const statusOptions = (picked?: string) =>
  [
    ...(picked && !Object.hasOwn(M.httpStatus, picked) ? [[picked, ''] as const] : []),
    ...Object.entries(M.httpStatus),
  ].map(([value, label]) => ({ value, label: `${value} ${label}`.trim() }))

export function CallsPage() {
  const env = useRequiredEnvId()
  const me = useMe(),
    nav = useNavigation(env)
  if (me.isFetching || nav.isFetching) return null
  if (
    me.error ||
    nav.error ||
    !me.data?.user.id ||
    nav.data?.environmentId !== env ||
    !nav.data.permissions.includes('gateway.call:read')
  )
    return <ForbiddenState />
  const readRules = nav.data.permissions.includes('gateway.rule:read')
  return (
    <CallRecords
      key={JSON.stringify([env, me.data.user.id, me.data.user.subjectType, readRules])}
      env={env}
      readRules={readRules}
    />
  )
}

function CallRecords({ env, readRules }: { env: string; readRules: boolean }) {
  const zone = useSiteTimezone()
  const { id = '' } = useParams()
  const location = useLocation()
  const list = useListState({ filterKeys: ['ruleId', 'status', 'outcome', 'range', 'from', 'to'] })
  const { ruleId, status, outcome, range, from, to } = list.filters
  const relative = range !== 'custom'
  const rules = useGatewayRules(env, readRules)
  // 仅在本次打开的列表内共用翻页快照，切换身份或重新进入后重读。
  const scope = useId()
  const calls = useGatewayCalls(
    env,
    {
      caller: list.q || undefined,
      ruleId,
      status,
      outcome,
      limit: PAGE_SIZE,
      before: list.before || undefined,
    },
    { range, from, to },
    scope,
    zone,
  )
  const fresh = calls.error || calls.isFetching ? undefined : calls.data

  // 几个查询参数一次写进地址：换条件/回第一页清游标并释放相对时段冻结的起止，翻页时把实际起止随游标写入地址。
  const change = useWindowQuery(relative)
  const pager = useCursorPager(
    {
      ...list,
      setBefore: (before) =>
        change(
          !before
            ? {}
            : fresh
              ? { before, from: fresh.window.from, to: fresh.window.to }
              : { before },
          !!before,
        ),
    },
    fresh?.next,
  )
  const expired = !!list.before && isApiError(calls.error) && calls.error.status === 400
  // 起止写进地址只是为了翻页，不算筛选条件
  const filtered = !!(list.q || ruleId || status || outcome || range)

  const ruleOptions = useMemo(
    () =>
      (!readRules || rules.error ? [] : (rules.data?.items ?? [])).map((r) => ({
        value: r.id,
        label: r.name,
      })),
    [readRules, rules.data, rules.error],
  )
  const ruleNameMap = useMemo(
    () => new Map(ruleOptions.map((o) => [o.value, o.label])),
    [ruleOptions],
  )

  // 详情抽屉盖在列表上（DESIGN.md「弹出层」）：从列表点开的关闭时退回那一条历史，直接打开的地址关闭时换成列表地址
  const listPath = envHref(env, 'api/calls')
  const open = useOpenOverlay()
  const openCall = (row: GatewayCall) =>
    open({ pathname: `${listPath}/${encodeURIComponent(row.id)}`, search: location.search })
  const close = useCloseOverlay(listPath + location.search)

  const columns: Column<GatewayCall>[] = [
    {
      key: 'time',
      title: C.cols.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'rule',
      title: C.cols.rule,
      render: (_, r) => (
        <NameLink onClick={() => openCall(r)}>
          {r.name || ruleNameMap.get(r.ruleId) || r.ruleId || r.id}
        </NameLink>
      ),
    },
    {
      key: 'caller',
      title: C.cols.caller,
      render: (_, r) => <Mono>{r.appId || r.callerId || msg.common.empty}</Mono>,
    },
    {
      key: 'method',
      title: C.cols.method,
      width: 88,
      render: (_, r) => (
        <Tag hue={hueOf('method', r.method)}>
          <Mono>{r.method}</Mono>
        </Tag>
      ),
    },
    {
      key: 'status',
      title: C.cols.status,
      width: 96,
      render: (_, r) => (r.status !== undefined ? <Mono>{r.status}</Mono> : msg.common.empty),
    },
    {
      key: 'elapsed',
      title: C.cols.elapsed,
      width: 100,
      align: 'right',
      render: (_, r) => (r.elapsedMs !== undefined ? C.ms(r.elapsedMs) : msg.common.empty),
    },
    {
      key: 'outcome',
      title: C.cols.outcome,
      width: 112,
      render: (_, r) => <Status domain="gatewayCall" value={r.outcome} />,
    },
  ]

  return (
    <>
      <DataTable<GatewayCall>
        id="api.calls"
        columns={columns}
        rowKey={(r) => r.id}
        data={calls.error ? undefined : calls.data?.items}
        query={calls}
        cursor={pager}
        notice={
          expired && (
            <Notice
              type="warning"
              action={
                <Button variant="outline" size="sm" onClick={() => change({})}>
                  {C.fromStart}
                </Button>
              }
            >
              {C.cursorExpired}
            </Notice>
          )
        }
        empty={{ title: C.emptyTitle, description: C.emptyDesc }}
        noMatch={filtered && { title: C.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['api.calls']}
        toolbar={{
          search: {
            value: list.q,
            onChange: (q) => change({ q: q.trim() }),
            placeholder: C.search,
          },
          filters: [
            ...(readRules
              ? [
                  {
                    key: 'ruleId',
                    label: C.rule,
                    value: ruleId,
                    onChange: (v?: string) => change({ ruleId: v }),
                    options: ruleOptions,
                    searchable: true,
                  },
                ]
              : []),
            {
              key: 'outcome',
              label: C.outcome,
              value: outcome,
              onChange: (v) => change({ outcome: v }),
              options: Object.entries(msg.status.gatewayCall).map(([value, label]) => ({
                value,
                label,
              })),
            },
            {
              key: 'status',
              label: M.statusHint,
              value: status,
              onChange: (v) => change({ status: v }),
              options: statusOptions(status),
              searchable: true,
            },
          ],
          filtered,
          onReset: list.reset,
          updatedAt: calls.dataUpdatedAt,
          onRefresh: () => void calls.refetch(),
          refreshing: calls.isFetching,
          range: {
            allowAll: true,
            timezone: zone,
            range,
            // 相对时段翻页时冻结在地址里的起止不算用户选的
            from: relative ? undefined : from,
            to: relative ? undefined : to,
            onChange: (v) => change({ range: v.range, from: v.from, to: v.to }),
          },
        }}
      />
      <FormDrawer open={!!id} title={C.drawerTitle} onClose={close} onSubmit={close} readOnly>
        {id && <CallDetail key={`${env}/${id}`} env={env} id={id} ruleNames={ruleNameMap} />}
      </FormDrawer>
    </>
  )
}

/** 只显示地址里这个编号的记录：换了编号或环境，迟到的旧响应不会显示出来。 */
function CallDetail({
  env,
  id,
  ruleNames,
}: {
  env: string
  id: string
  ruleNames: Map<string, string>
}) {
  const query = useGatewayCall(env, id)
  const call = query.data?.id === id ? query.data : undefined
  if (query.error) {
    if (isApiError(query.error) && query.error.status === 404)
      return <EmptyState title={C.notFound} description={C.notFoundDesc(id)} />
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  if (!call && query.isSuccess)
    return (
      <Notice
        type="error"
        action={
          <Button variant="outline" onClick={() => void query.refetch()}>
            {msg.common.retry}
          </Button>
        }
      >
        {M.incorrectRecord}
      </Notice>
    )
  if (!call) return <Loading rows={6} />
  return (
    <div className="flex flex-col gap-6">
      <DescriptionList
        columns={2}
        items={[
          { label: C.callId, value: <CopyText value={call.id} />, span: 2 },
          { label: C.cols.time, value: <Time value={call.createdAt} /> },
          {
            label: C.cols.rule,
            value: call.name || ruleNames.get(call.ruleId) || msg.common.empty,
          },
          { label: C.callerType, value: labelOf(C.callerTypes, call.callerType, 'api.callerType') },
          {
            label: C.cols.caller,
            value: <Mono>{call.appId || call.callerId || msg.common.empty}</Mono>,
          },
          call.callerId &&
          call.appId &&
          (call.callerType === 'user' || call.callerType === 'personal_token')
            ? { label: M.accountId, value: <CopyText value={call.callerId} />, span: 2 }
            : undefined,
          { label: C.cols.method, value: <Mono>{call.method}</Mono> },
          { label: C.requestPath, value: <Mono>{call.requestPath || msg.common.empty}</Mono> },
          {
            label: C.cols.status,
            value: call.status !== undefined ? <Mono>{call.status}</Mono> : msg.common.empty,
          },
          {
            label: C.upstreamStatus,
            value:
              call.upstreamStatus !== undefined ? (
                <Mono>{call.upstreamStatus}</Mono>
              ) : (
                msg.common.empty
              ),
          },
          {
            label: C.cols.elapsed,
            value: call.elapsedMs !== undefined ? C.ms(call.elapsedMs) : msg.common.empty,
          },
          { label: C.cols.outcome, value: <Status domain="gatewayCall" value={call.outcome} /> },
        ]}
      />
      {call.limitUnit && (
        <DescriptionList
          columns={2}
          items={[
            {
              label: C.limitInfo,
              value: `${call.limitUnit}: ${call.observedLimit ?? 0} / ${call.configuredLimit ?? 0}`,
            },
          ]}
        />
      )}
      <div className="flex flex-col gap-3">
        <SectionTitle>{C.responseInfo}</SectionTitle>
        <CodeViewer
          value={call.responseInfo || msg.common.empty}
          language="text"
          ariaLabel={C.responseInfo}
          minHeight={140}
        />
      </div>
    </div>
  )
}
