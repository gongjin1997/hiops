// 调用记录（页面设计「调用记录」，列表模式）：按时间倒序列出对外接口与试调请求，游标翻页（DESIGN.md「分页」）；敏感字段已脱敏。
// 详情按地址里的编号读取（api/calls/{id}）：刷新、分享、从试调结果点过来都能打开同一条，在只读抽屉核对转发状态和上游状态。
import { formatMs } from '@/lib/format'
import { useId, useMemo } from 'react'
import { hueOf } from '@/lib/kind'
import { useLocation, useParams } from '@/lib/router'

import { msg } from '@/i18n'
import M from '../gatewayMessages.json'
import { useMe, useNavigation, useSiteTimezone } from '@/lib/auth'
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
  Digits,
  EmptyState,
  ErrorState,
  ForbiddenState,
  FormDrawer,
  Loading,
  Mono,
  NameLink,
  Notice,
  PageLoading,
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
const STATUSES = [...Object.entries(M.statusGroup), ...Object.entries(M.httpStatus)]
/** 4xx、5xx 整段筛，下面列常见的；从链接带进来的别的码也留着，不然看不出按什么筛了 */
const statusOptions = (picked?: string) =>
  [
    ...(picked && !STATUSES.some(([value]) => value === picked) ? [[picked, ''] as const] : []),
    ...STATUSES,
  ].map(([value, label]) => ({ value, label: `${value} ${label}`.trim() }))

export function CallsPage() {
  const env = useRequiredEnvId()
  const me = useMe(),
    nav = useNavigation(env)
  if (me.isFetching || nav.isFetching) return <PageLoading />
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
      sort: list.sort || undefined,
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

  // 详情抽屉盖在列表上（DESIGN.md「弹出层」）：从列表点开的关闭时退回那一条历史，直接打开的地址关闭时换成列表地址
  const listPath = envHref(env, 'api/calls')
  const open = useOpenOverlay()
  const openCall = (row: GatewayCall) =>
    open({ pathname: `${listPath}/${encodeURIComponent(row.id)}`, search: location.search })
  const close = useCloseOverlay(listPath + location.search)

  const columns: Column<GatewayCall>[] = [
    {
      key: 'time',
      sort: '-createdAt',
      title: C.cols.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'rule',
      phone: 'title',
      title: C.cols.rule,
      render: (_, r) => (
        <NameLink onClick={() => openCall(r)}>{r.name || r.ruleId || r.id}</NameLink>
      ),
    },
    {
      key: 'caller',
      title: C.cols.caller,
      render: (_, r) => r.appId || r.callerId || msg.common.empty,
    },
    {
      key: 'method',
      title: C.cols.method,
      width: 88,
      render: (_, r) => (
        <Tag hue={hueOf('method', r.method)}>
          <Digits>{r.method}</Digits>
        </Tag>
      ),
    },
    {
      key: 'status',
      title: C.cols.status,
      width: 96,
      render: (_, r) => (r.status !== undefined ? <Digits>{r.status}</Digits> : msg.common.empty),
    },
    {
      key: 'elapsed',
      sort: '-duration',
      title: C.cols.elapsed,
      width: 100,
      align: 'right',
      render: (_, r) => formatMs(r.elapsedMs),
    },
    {
      key: 'outcome',
      phone: 'corner',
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
        sort={{
          value: list.sort,
          onChange: (sort) => change({ sort }),
          initial: '-createdAt',
        }}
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
        {id && <CallDetail key={`${env}/${id}`} env={env} id={id} />}
      </FormDrawer>
    </>
  )
}

/** 只显示地址里这个编号的记录：换了编号或环境，迟到的旧响应不会显示出来。 */
function CallDetail({ env, id }: { env: string; id: string }) {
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
    <DescriptionList
      columns={2}
      items={[
        // 先看结果和快慢，再看是谁调了哪个接口
        { label: C.cols.outcome, value: <Status domain="gatewayCall" value={call.outcome} /> },
        { label: C.cols.elapsed, value: formatMs(call.elapsedMs) },
        {
          label: C.cols.status,
          value: call.status !== undefined ? <Digits>{call.status}</Digits> : msg.common.empty,
        },
        {
          label: C.upstreamStatus,
          value:
            call.upstreamStatus !== undefined ? (
              <Digits>{call.upstreamStatus}</Digits>
            ) : (
              msg.common.empty
            ),
        },
        {
          label: C.cols.rule,
          value: call.name || call.ruleId || msg.common.empty,
        },
        { label: C.cols.time, value: <Time value={call.createdAt} /> },
        { label: C.cols.method, value: <Digits>{call.method}</Digits> },
        { label: C.requestPath, value: <Mono>{call.requestPath || msg.common.empty}</Mono> },
        { label: C.callerType, value: labelOf(C.callerTypes, call.callerType, 'api.callerType') },
        {
          label: C.cols.caller,
          value: call.appId || call.callerId || msg.common.empty,
        },
        { label: C.callId, value: <CopyText value={call.id} /> },
        call.callerId &&
        call.appId &&
        (call.callerType === 'user' || call.callerType === 'personal_token')
          ? { label: M.accountId, value: <CopyText value={call.callerId} /> }
          : undefined,
      ]}
    />
  )
}
