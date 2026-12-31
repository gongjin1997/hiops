// 告警事件（页面设计「告警事件」，列表模式）：来源、对象、首次/最近发生时间、状态；行操作接手/关闭（带处置说明）；详情抽屉展示时间线。
import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { hueOf } from '@/lib/kind'
import { useListState, localPage } from '@/lib/list'
import { isApiError } from '@/lib/request/errors'
import { useSearchParams } from '@/lib/router'
import { labelOf, statusOptions } from '@/lib/status'
import {
  allowsIncidentAction,
  incidentProblem,
  incidentReasonError,
  type IncidentAction,
  type IncidentProblem,
} from '../incident'
import T from '../incidentMessages.json'
import { monitorApi, monitorKeys, useIncidentDetail, useIncidents, type Incident } from '../api'
import { episodeDuration, episodeSeconds, IncidentSource, LatestCheck } from '../incidentSource'
import { incidentName } from '@/lib/overview/incidentName'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  Form,
  FormDrawer,
  FormModal,
  Hint,
  internalError,
  NameLink,
  Notice,
  RowActions,
  SectionTitle,
  Status,
  StatusDot,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  Timeline,
  type TimelineItem,
  toast,
} from '@/kit'

const M = msg.monitor
const A = M.alerts
const ALERT_STATE_OPTIONS = [
  { value: 'active', label: M.metrics.statAlerts },
  ...statusOptions('alert', ['open', 'acknowledged', 'resolved', 'closed']),
]

export function AlertsPage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const me = useMe()
  const user = me.error ? undefined : me.data?.user
  const canHandle =
    !!user?.id &&
    !nav.error &&
    nav.data?.environmentId === env &&
    nav.data.permissions?.includes('observe.alert:handle') === true
  // 环境、主体或权限变动时卸载旧表单、确认框和旧列表的占位数据。
  return (
    <EnvironmentAlerts
      key={JSON.stringify([env, user?.id, user?.subjectType, canHandle])}
      env={env}
      canHandle={canHandle}
    />
  )
}

function EnvironmentAlerts({ env, canHandle }: { env: string; canHandle: boolean }) {
  const list = useListState({ filterKeys: ['kind', 'state', 'checkId'] })
  const { state, kind, checkId } = list.filters
  const incidents = useIncidents(env, { state, kind, checkId })
  const history = !state || state === 'closed' || state === 'resolved'
  const limited = history && !incidents.error && (incidents.data?.length ?? 0) >= 300
  // 打开的详情写在地址里：总览的待办、别人发来的链接都能直接定位到这一条
  const [params, setParams] = useSearchParams()
  const detailId = Number(params.get('alert')) || null
  const setDetailId = (id: number | null) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (id) next.set('alert', String(id))
        else next.delete('alert')
        return next
      },
      { replace: true },
    )
  const [acting, setActing] = useState<{ item: Incident; action: IncidentAction } | null>(null)

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    // 待处理的在最前，处理中的其次，已经结束的在后；同一种里新的在前（接口就是这个顺序）
    const order = (it: Incident) => (it.state === 'open' ? 0 : it.state === 'acknowledged' ? 1 : 2)
    const matched = (incidents.data ?? []).filter((it) => {
      if (kind && it.kind !== kind) return false
      if (checkId && (it.kind !== 'service_check' || it.sourceId !== checkId)) return false
      if (state === 'active') {
        if (it.state !== 'open' && it.state !== 'acknowledged') return false
      } else if (state && it.state !== state) return false
      if (!q) return true
      return incidentName(it).toLowerCase().includes(q) || it.sourceId.toLowerCase().includes(q)
    })
    return matched.sort((a, b) => order(a) - order(b))
  }, [incidents.data, list.q, kind, state, checkId])

  const pending = rows.filter((it) => it.state === 'open').length

  const columns: Column<Incident>[] = [
    {
      key: 'name',
      title: A.cols.name,
      render: (_, r) => <NameLink onClick={() => setDetailId(r.id)}>{incidentName(r)}</NameLink>,
    },
    {
      key: 'kind',
      title: A.cols.kind,
      width: 124,
      render: (_, r) => (
        <Tag hue={hueOf('alert', r.kind)}>{labelOf(A.kinds, r.kind, 'monitor.alertKind')}</Tag>
      ),
    },
    {
      key: 'state',
      title: A.cols.state,
      width: 104,
      render: (_, r) => <Status domain="alert" value={r.state} />,
    },
    {
      key: 'firstSeen',
      sort: '-firstSeen',
      title: A.cols.firstSeen,
      width: TIME_WIDTH,
      showFrom: 1440,
      render: (_, r) => <Time value={r.firstSeen} />,
    },
    {
      key: 'lastSeen',
      sort: '-lastSeen',
      title: A.cols.lastSeen,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastSeen} />,
    },
    {
      key: 'duration',
      sort: '-duration',
      optional: true,
      title: T.duration,
      width: 132,
      showFrom: 860,
      render: (_, r) => episodeDuration(r),
    },
    {
      key: 'handler',
      title: T.handler,
      width: 104,
      showFrom: 960,
      render: (_, r) => formatActorName(r.handler ?? '') || msg.common.empty,
    },
    {
      key: 'resolvedAt',
      title: A.cols.resolvedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.sourceResolvedAt} />,
    },
    ...(canHandle
      ? [
          {
            key: 'ops',
            title: A.cols.actions,
            width: 124,
            render: (_: unknown, r: Incident) => (
              <RowActions
                actions={[
                  ...(!incidents.error && allowsIncidentAction(r, 'ack')
                    ? [
                        {
                          key: 'ack',
                          label: A.ack,
                          onClick: () => setActing({ item: r, action: 'ack' }),
                        },
                      ]
                    : []),
                  ...(!incidents.error && allowsIncidentAction(r, 'close')
                    ? [
                        {
                          key: 'close',
                          label: A.close,
                          onClick: () => setActing({ item: r, action: 'close' }),
                        },
                      ]
                    : []),
                ]}
              />
            ),
          },
        ]
      : []),
  ]

  return (
    <>
      <DataTable<Incident>
        id="monitor.alerts"
        notice={
          (checkId || limited) && (
            <Notice
              type={limited ? 'warning' : 'info'}
              action={
                checkId && (
                  <Button variant="outline" size="sm" onClick={list.reset}>
                    {T.allAlerts}
                  </Button>
                )
              }
            >
              {[checkId && T.checkOnly, limited && T.recentLimit].filter(Boolean).join(' · ')}
            </Notice>
          )
        }
        columns={columns}
        footExtra={pending > 0 && <StatusDot tone="error">{A.pending(pending)}</StatusDot>}
        rowKey={(r) => String(r.id)}
        {...localPage(list, !incidents.error && incidents.data ? rows : undefined, {
          firstSeen: (r) => r.firstSeen,
          lastSeen: (r) => r.lastSeen,
          duration: (r) => episodeSeconds(r),
        })}
        query={incidents}
        empty={{ title: A.emptyTitle, description: A.emptyDesc }}
        noMatch={list.filtered && { title: A.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['monitor.alerts']}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: A.search },
          filters: [
            {
              key: 'kind',
              label: A.kind,
              value: list.filters.kind,
              onChange: (v) => list.setFilter('kind', v),
              options: Object.entries(A.kinds).map(([value, label]) => ({ value, label })),
            },
            {
              key: 'state',
              label: A.state,
              value: list.filters.state,
              onChange: (v) => list.setFilter('state', v),
              options: ALERT_STATE_OPTIONS,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: incidents.dataUpdatedAt,
          onRefresh: () => void incidents.refetch(),
          refreshing: incidents.isFetching,
        }}
      />
      {detailId !== null && !incidents.error && (
        <IncidentDrawer env={env} id={detailId} onClose={() => setDetailId(null)} />
      )}
      {canHandle && acting && (
        <ConfirmProvider key={acting.item.id + acting.action}>
          <IncidentActionModal
            env={env}
            {...acting}
            onClose={() => setActing(null)}
            current={incidents.data?.find((row) => row.id === acting.item.id)}
            readError={incidents.error}
          />
        </ConfirmProvider>
      )}
    </>
  )
}

function IncidentDrawer({ env, id, onClose }: { env: string; id: number; onClose: () => void }) {
  const detail = useIncidentDetail(env, id)
  const inc = !detail.error && detail.data?.incident?.id === id ? detail.data.incident : undefined
  const history = detail.data?.history ?? []

  const items: TimelineItem[] = history.map((h) => ({
    key: String(h.revision),
    title: A.historyEntry(
      labelOf(A.historyActions, h.action, 'monitor.alertAction'),
      h.action === 'resolve' ? T.system : formatActorName(h.actor),
      h.reason,
    ),
    description: <Time value={h.at} />,
    tone: h.action === 'resolve' || h.action === 'close' ? 'success' : 'processing',
  }))
  if (inc) {
    items.unshift({
      key: 'start',
      title: T.start,
      description: <Time value={inc.firstSeen} />,
      tone: 'error',
    })
    if (inc.sourceResolvedAt && !history.some((h) => h.action === 'resolve')) {
      items.push({
        key: 'recovered',
        tone: 'success',
        title: T.recovered,
        description: <Time value={inc.sourceResolvedAt} />,
      })
    }
  }

  return (
    <FormDrawer open title={A.drawerTitle} onClose={onClose} onSubmit={onClose} readOnly>
      {!inc && <Hint>{detail.isLoading ? T.reading : T.unknown}</Hint>}
      {inc && (
        <div className="flex flex-col gap-8">
          <DescriptionList
            columns={2}
            items={[
              { label: T.source, value: <IncidentSource env={env} item={inc} />, span: 2 },
              { label: A.cols.kind, value: labelOf(A.kinds, inc.kind, 'monitor.alertKind') },
              { label: A.cols.state, value: <Status domain="alert" value={inc.state} /> },
              { label: A.cols.firstSeen, value: <Time value={inc.firstSeen} /> },
              { label: A.cols.lastSeen, value: <Time value={inc.lastSeen} /> },
              { label: A.cols.resolvedAt, value: <Time value={inc.sourceResolvedAt} /> },
              { label: T.duration, value: episodeDuration(inc) },
              {
                label: T.handler,
                value: inc.handler ? formatActorName(inc.handler) : msg.common.empty,
              },
            ]}
          />
          {inc.kind === 'service_check' && (
            <div className="flex flex-col gap-4">
              <SectionTitle>{T.result}</SectionTitle>
              <LatestCheck env={env} id={inc.sourceId} />
            </div>
          )}
          <div className="flex flex-col gap-4">
            <SectionTitle>{A.timeline}</SectionTitle>
            <Timeline items={items} />
          </div>
        </div>
      )}
    </FormDrawer>
  )
}

interface ActionProps {
  env: string
  item: Incident
  current?: Incident
  readError: unknown
  action: IncidentAction
  onClose: () => void
}

function IncidentActionModal({ env, item, current, readError, action, onClose }: ActionProps) {
  const [form] = Form.useForm<{ reason: string }>()
  const client = useQueryClient()
  const [dirty, setDirty] = useState(false)
  const [busy, setBusy] = useState(false)
  const [issue, setIssue] = useState<IncidentProblem>()
  const [conflict, setConflict] = useState<number>()
  const alert = useRef<HTMLDivElement>(null)
  const active = useRef(false)
  const lock = useRef(false)

  const same = current && current.kind === item.kind && current.sourceId === item.sourceId
  const blocked =
    !same || !allowsIncidentAction(current, action) || current.revision < item.revision
  const needsRead =
    !!readError ||
    issue?.reread ||
    (!blocked && conflict !== undefined && current.revision <= conflict)
  const readOnly = issue?.locked || (!readError && blocked)
  const changed = same && !readError && current.revision !== item.revision
  const readFailure = internalError(readError)
  const notice =
    issue?.notice ??
    (readError
      ? T.readFailed
      : !same
        ? T.unavailable
        : blocked
          ? T.blocked
          : needsRead
            ? T.conflict
            : changed
              ? T.changed
              : undefined)

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])

  useLayoutEffect(() => {
    if (busy || (!issue && conflict === undefined && !readError)) return
    const frame = requestAnimationFrame(() => {
      if (issue?.reason) form.scrollToField('reason', { focus: true, block: 'center' })
      else if (issue || !(document.activeElement instanceof HTMLTextAreaElement))
        alert.current?.focus()
    })
    return () => cancelAnimationFrame(frame)
  }, [busy, form, issue, conflict, readError])

  // 列表键也是详情的前缀。使两者失效，只重新获取当前显示的查询。
  const refresh = () => client.invalidateQueries({ queryKey: monitorKeys.incidents(env) })

  async function submit({ reason }: { reason: string }) {
    if (!active.current || lock.current || readOnly || needsRead || !current) return
    lock.current = true
    setBusy(true)
    setIssue(undefined)
    try {
      const result = await monitorApi.actIncident(env, item.id, {
        action,
        reason,
        revision: current.revision,
      })
      if (!active.current) return
      const next = action === 'ack' ? 'acknowledged' : 'closed'
      if (
        result?.id !== item.id ||
        result.state !== next ||
        result.revision !== current.revision + 1
      ) {
        setIssue({ notice: T.unknown, locked: true })
        await refresh()
        return
      }
      await refresh()
      if (active.current) {
        void toast.success(action === 'ack' ? A.acked : A.closed)
        onClose()
      }
    } catch (error) {
      if (!active.current) return
      if (isApiError(error) && error.status === 409) {
        setConflict(current.revision)
        await refresh()
      } else {
        const problem = incidentProblem(error)
        if (problem.reason) form.setFields([{ name: 'reason', errors: [problem.reason] }])
        setIssue(problem)
      }
    } finally {
      lock.current = false
      if (active.current) setBusy(false)
    }
  }

  async function reread() {
    if (lock.current || !active.current) return
    lock.current = true
    setBusy(true)
    setIssue(undefined)
    try {
      await refresh()
    } finally {
      lock.current = false
      if (active.current) setBusy(false)
    }
  }

  return (
    <FormModal
      open
      title={action === 'ack' ? A.ackTitle(incidentName(item)) : A.closeTitle(incidentName(item))}
      onClose={() => {
        if (!lock.current && active.current) onClose()
      }}
      onSubmit={() => (needsRead ? void reread() : form.submit())}
      submitting={busy}
      readOnly={readOnly}
      cancelText={readOnly ? T.back : undefined}
      submitText={needsRead ? T.reread : action === 'ack' ? A.ackSubmit : A.closeSubmit}
      error={
        notice && (
          <div ref={alert} tabIndex={-1}>
            {notice}
            {changed && A.states[current.state] && (
              <div>
                {A.states[item.state]} · {T.version} {item.revision} → {A.states[current.state]} ·{' '}
                {T.version} {current.revision}
              </div>
            )}
            {readFailure && !issue?.notice && <div>{readFailure.content ?? readFailure.text}</div>}
          </div>
        )
      }
      dirty={dirty}
    >
      <Form
        form={form}
        disabled={busy}
        onFinish={submit}
        scrollToFirstError={{ focus: true }}
        onValuesChange={() => {
          setDirty(true)
          if (!issue?.reread) setIssue(undefined)
        }}
      >
        <Form.Item
          name="reason"
          label={A.reasonLabel}
          extra={T.hint}
          rules={[
            {
              validator: (_, raw = '') => {
                const problem = incidentReasonError(raw)
                return problem ? Promise.reject(new Error(problem)) : Promise.resolve()
              },
            },
          ]}
        >
          <Textarea
            autoResize={{ minRows: 3, maxRows: 6 }}
            readOnly={readOnly}
            placeholder={A.reasonPlaceholder}
            autoFocus
          />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
