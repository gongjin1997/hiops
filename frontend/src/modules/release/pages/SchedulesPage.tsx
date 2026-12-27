// 已保存的任务定义不可变，所有调度规则的修改都在提交前完成。
import { useLayoutEffect, useEffect, useMemo, useRef, useState } from 'react'
import { Link } from '@/lib/router'
import type { Dayjs } from 'dayjs'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useBootstrapInfo, useMe, usePermissions, useSiteTimezone } from '@/lib/auth'
import { envHref, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { errorText, useAction } from '@/lib/query/action'
import { enc, newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  cancelSchedule,
  createSchedule,
  updateSchedule,
  pauseSchedule,
  releaseKeys,
  replayScheduleOccurrence,
  resumeSchedule,
  runScheduleNow,
  useScheduleDetail,
  useSchedules,
  useWorkflows,
  type ScheduleOccurrence,
  type ScheduleRecord,
} from '../api'
import { labelOf, statusOf } from '@/lib/status'
import { middleEllipsis, timeHint } from '@/lib/format'
import { formatLocalStartDisplay } from '../util'
import {
  atWeekday,
  localFormat,
  localTimeAt,
  occurrenceReasonText,
  parseLocalStart,
  ruleText,
  scheduleInput,
  zoneName,
  zoneOptions,
  type ScheduleFormValues,
} from '../schedule'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { current as sameActor, type Session } from '../flowProjects/lookup'
import {
  effective,
  receipt,
  recheck,
  sameSteps,
  schedulable,
  type Bindings,
} from '../deploySteps/model'
import { ScheduleBindings, SchedulePreview, useBindingScope } from '../deploySteps/ScheduleBindings'
import D from '../deploySteps/messages.json'
import { useNotificationBinding } from '@/domain/NotificationBinding/NotificationBinding'
import {
  Button,
  type Column,
  DataTable,
  DateTimePicker,
  DescriptionList,
  Form,
  FormDrawer,
  Hint,
  Input,
  Mono,
  Notice,
  ReasonModal,
  RowActions,
  Segmented,
  Select,
  Status,
  Tag,
  TIME_WIDTH,
  Tooltip,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const S = msg.release.schedules

const DISPLAY = 'YYYY-MM-DD HH:mm:ss'

function ScheduleTime({
  value,
  site,
  plan,
}: {
  value?: string | null
  site?: string
  plan: string
}) {
  if (!value) return msg.common.empty
  const instant = new Date(value)
  const displayZone = site ?? 'UTC'
  const date = localTimeAt(instant, displayZone)
  if (!date) return msg.common.empty
  const planned = localTimeAt(instant, plan)
  const browserHint = timeHint(instant, displayZone)
  return (
    <Tooltip
      content={
        <div className="flex flex-col gap-0.5">
          {site && <span>{S.siteAt(site)}</span>}
          <span>{S.planAt(plan)}</span>
          <span>{S.plannedTime(planned?.format(DISPLAY) ?? msg.common.empty)}</span>
          {browserHint && <span>{browserHint}</span>}
          <span>UTC {localTimeAt(instant, 'UTC')?.format(DISPLAY)}</span>
        </div>
      }
    >
      <time tabIndex={0} dateTime={value} className="tabular-nums">
        {date.format(DISPLAY)}
      </time>
    </Tooltip>
  )
}

export function SchedulesPage() {
  const env = useRequiredEnvId()
  const session = useBindingScope(env)
  return <EnvironmentSchedules key={session?.key ?? env} env={env} session={session} />
}

function EnvironmentSchedules({ env, session }: { env: string; session?: Session }) {
  const queryClient = useQueryClient()
  const perms = usePermissions(env)
  const user = useMe().data?.user
  const current = useCurrentEnvironment()
  const siteTimezone = useSiteTimezone()
  const bootstrap = useBootstrapInfo()
  const site = bootstrap.data && localTimeAt(new Date(), siteTimezone) ? siteTimezone : undefined
  const list = useListState()
  const canWrite = perms.has('flow.schedule:write')
  const canExec = perms.has('flow.workflow:execute')
  const canManage = (r: ScheduleRecord) =>
    user?.isAdmin || current.env?.role === 'admin' || user?.id === r.ownerId
  const query = useSchedules(env, session?.key)
  const notifications = useNotificationBinding(
    env,
    'task',
    !perms.error && perms.has('flow.workflow:read'),
    query.data,
    (row) => canWrite && !!user?.id && canManage(row),
  )
  const [createOpen, setCreateOpen] = useState(false)
  const [editTarget, setEditTarget] = useState<ScheduleRecord | null>(null)
  const [historyTarget, setHistoryTarget] = useState<ScheduleRecord | null>(null)
  const detailQuery = useScheduleDetail(env, historyTarget?.id, session?.key)

  const [runTarget, setRunTarget] = useState<{ schedule: ScheduleRecord; occId?: string } | null>(
    null,
  )
  const triggerAttempt = useRef<{ intent: string; key: string } | null>(null)

  const pause = useAction((id: string) => pauseSchedule(env, id), {
    invalidate: [releaseKeys.schedules(env)],
    success: S.paused,
  })
  const resume = useAction((id: string) => resumeSchedule(env, id), {
    invalidate: [releaseKeys.schedules(env)],
    success: S.resumed,
  })
  // 取消是终态：确认框写明保留什么（DESIGN.md「危险操作与生产确认」的普通确认），失败时错误留在确认框里。
  const confirm = useConfirm()
  const cancel = useAction(
    async (id: string) => {
      const result = await cancelSchedule(env, id)
      if (result?.id !== id || result.state !== 'cancelled') throw new Error(S.cancelUnconfirmed)
      return result
    },
    {
      invalidate: [releaseKeys.schedules(env)],
      success: S.cancelled,
      errorToast: false,
      // 被取消的任务离开列表，正开着它的触发记录抽屉一并关闭。
      onSuccess: (result) =>
        setHistoryTarget((target) => (target?.id === result.id ? null : target)),
    },
  )
  const askCancel = (r: ScheduleRecord) =>
    void confirm({
      title: S.cancelTitle(r.name),
      content: S.cancelContent,
      okText: S.cancel,
      cancelText: S.cancelKeep,
      danger: true,
      onOk: () => cancel.mutateAsync(r.id),
    })
  const trigger = useAction(
    async ({
      scheduleId,
      occId,
      reason,
    }: {
      scheduleId: string
      occId?: string
      reason: string
    }) => {
      let key: string | undefined
      if (!occId) {
        // 同一确认框同一意图在无明确回执后重试时复用幂等键；明确受理、受阻或拒绝后清零，新意图使用新键。
        const intent = JSON.stringify([scheduleId, reason])
        if (triggerAttempt.current?.intent !== intent) {
          triggerAttempt.current = { intent, key: newIdempotencyKey() }
        }
        key = triggerAttempt.current.key
      }
      let result: ScheduleOccurrence | undefined
      try {
        result = await (occId
          ? replayScheduleOccurrence(env, scheduleId, occId, reason)
          : runScheduleNow(env, scheduleId, reason, key))
      } catch (err) {
        if (isApiError(err) && err.status < 500) triggerAttempt.current = null
        throw err
      }
      const validBase =
        !!result &&
        typeof result.id === 'string' &&
        !!result.id.trim() &&
        result.scheduleId === scheduleId &&
        (!occId || result.id === occId)
      if (!validBase) throw new Error(S.triggerUnconfirmed)
      if (result.state === 'started') {
        if (typeof result.workflowRunId !== 'string' || !result.workflowRunId.trim()) {
          throw new Error(S.triggerUnconfirmed)
        }
        triggerAttempt.current = null
        return result
      }
      if (result.state === 'blocked' || result.state === 'skipped') {
        triggerAttempt.current = null
        void queryClient.invalidateQueries({ queryKey: releaseKeys.schedules(env) })
        void queryClient.invalidateQueries({ queryKey: releaseKeys.schedule(env, scheduleId) })
        throw new Error(
          (result.state === 'blocked' ? result.blockedReason : '') ||
            result.reason ||
            S.triggerUnconfirmed,
        )
      }
      throw new Error(S.triggerUnconfirmed)
    },
    {
      invalidate: [releaseKeys.schedules(env)],
      success: (_, v) => (v.occId ? S.replayed : S.triggered),
      onSuccess: (_, v) => {
        void queryClient.invalidateQueries({ queryKey: releaseKeys.schedule(env, v.scheduleId) })
        setRunTarget(null)
      },
    },
  )
  const openRunTarget = (next: { schedule: ScheduleRecord; occId?: string }) => {
    triggerAttempt.current = null
    trigger.reset()
    setRunTarget(next)
  }

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase()
    return query.data?.filter(
      (r) => !kw || r.name.toLowerCase().includes(kw) || r.templateName.toLowerCase().includes(kw),
    )
  }, [query.data, list.q])

  const cols: Column<ScheduleRecord>[] = [
    { key: 'name', title: S.cols.name, dataIndex: 'name' },
    {
      key: 'tpl',
      title: S.cols.template,
      width: 160,
      render: (_, r) => S.fixedRevision(r.templateName, r.revision),
    },
    {
      // 时区是规则的补充：辅助色跟在规则后面，不单占一列（DESIGN.md「表格」）。
      key: 'rule',
      title: S.cols.rule,
      width: 220,
      render: (_, r) => (
        <Tooltip content={S.firstAt(formatLocalStartDisplay(r.localStart), r.timezone)}>
          <span>
            {ruleText(r.kind, r.localStart)} <Hint>{zoneName(r.timezone)}</Hint>
          </span>
        </Tooltip>
      ),
    },
    {
      key: 'next',
      title: site ? (
        <Tooltip content={S.siteAt(site)}>
          <span>{S.cols.nextRun}</span>
        </Tooltip>
      ) : (
        S.utcNextRun
      ),
      width: TIME_WIDTH,
      render: (_, r) => <ScheduleTime value={r.nextRunAt} site={site} plan={r.timezone} />,
    },
    {
      key: 'st',
      title: S.cols.state,
      width: 104,
      render: (_, r) => <Status domain="schedule" value={r.state} />,
    },
    {
      key: 'ops',
      title: S.cols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          max={2}
          actions={[
            { key: 'hist', label: S.history, onClick: () => setHistoryTarget(r) },
            canExec && canManage(r)
              ? { key: 'run', label: S.runNow, onClick: () => openRunTarget({ schedule: r }) }
              : false,
            canWrite && canManage(r) && session?.schedule && r.state !== 'completed'
              ? { key: 'edit', label: S.edit, onClick: () => setEditTarget(r) }
              : false,
            canWrite && canManage(r) && r.state === 'active'
              ? { key: 'pause', label: S.pause, onClick: () => pause.mutate(r.id) }
              : false,
            canWrite && canManage(r) && r.state === 'paused'
              ? { key: 'res', label: S.resume, onClick: () => resume.mutate(r.id) }
              : false,
            notifications.action(r.id),
            canWrite && canManage(r)
              ? { key: 'cancel', label: S.cancel, danger: true, onClick: () => askCancel(r) }
              : false,
          ]}
        />
      ),
    },
  ]

  const historyRecord = detailQuery.data?.schedule ?? historyTarget

  const occCols: Column<ScheduleOccurrence>[] = [
    {
      key: 'tr',
      title: S.occCols.trigger,
      width: 100,
      render: (_, r) => <Tag>{labelOf(S.triggerKind, r.trigger, 'schedule.trigger')}</Tag>,
    },
    {
      key: 'at',
      title: site ? S.occCols.scheduledAt : S.utcScheduledAt,
      width: TIME_WIDTH,
      render: (_, r) => (
        <ScheduleTime value={r.scheduledAt} site={site} plan={historyRecord?.timezone ?? 'UTC'} />
      ),
    },
    {
      key: 'st',
      title: S.occCols.state,
      width: 100,
      render: (_, r) => <Status domain="scheduleOccurrence" value={r.state} />,
    },
    {
      key: 'run',
      title: S.occCols.run,
      width: 140,
      render: (_, r) => {
        if (!r.workflowRunId) return msg.common.empty
        const shown = middleEllipsis(r.workflowRunId, 8, 4)
        const link = (
          <Link to={envHref(env, `release/workflows/runs/${enc(r.workflowRunId)}`)}>
            <Mono>{shown}</Mono>
          </Link>
        )
        return shown !== r.workflowRunId ? (
          <Tooltip content={r.workflowRunId}>{link}</Tooltip>
        ) : (
          link
        )
      },
    },
    {
      key: 'msg',
      title: S.occCols.reason,
      ellipsis: true,
      render: (_, r) => {
        const text = occurrenceReasonText(r)
        return text === msg.common.empty ? (
          text
        ) : (
          <Tooltip content={text}>
            <span>{text}</span>
          </Tooltip>
        )
      },
    },
    {
      key: 'ops',
      title: S.occCols.actions,
      width: 96,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec && historyRecord && canManage(historyRecord) && r.state !== 'started'
              ? {
                  key: 'rep',
                  label: S.replay,
                  disabled: r.state === 'skipped',
                  disabledReason: S.skipped,
                  onClick: () => openRunTarget({ schedule: historyRecord, occId: r.id }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<ScheduleRecord>
        id="release.schedules"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: S.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => {
            void query.refetch()
            notifications.refresh()
          },
          refreshing: query.isFetching,
          actions:
            canWrite && session?.schedule ? (
              <Button onClick={() => setCreateOpen(true)}>
                <Plus />
                {S.create}
              </Button>
            ) : undefined,
        }}
        notice={notifications.feedback}
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
      />
      {notifications.dialog}
      {createOpen && canWrite && session && (
        <ScheduleDrawer
          session={session}
          env={env}
          site={bootstrap.data ? siteTimezone : undefined}
          loadingSite={bootstrap.isPending}
          onClose={() => setCreateOpen(false)}
          onCreated={() => {
            setCreateOpen(false)
            if (list.filtered) list.reset()
          }}
        />
      )}
      {editTarget && canWrite && session && (
        <ScheduleDrawer
          key={editTarget.id}
          session={session}
          env={env}
          editing={editTarget}
          site={bootstrap.data ? siteTimezone : undefined}
          loadingSite={bootstrap.isPending}
          onClose={() => setEditTarget(null)}
          onCreated={() => setEditTarget(null)}
        />
      )}
      <FormDrawer
        open={historyTarget !== null}
        title={historyTarget ? S.historyTitle(historyTarget.name) : ''}
        size={960}
        readOnly
        onClose={() => setHistoryTarget(null)}
        onSubmit={() => setHistoryTarget(null)}
      >
        {historyRecord && (
          <div className="flex flex-col gap-6">
            <DescriptionList
              columns={2}
              items={[
                {
                  label: S.template,
                  value: S.fixedRevision(historyRecord.templateName, historyRecord.revision),
                },
                {
                  label: S.cols.rule,
                  value: ruleText(historyRecord.kind, historyRecord.localStart),
                },
                { label: S.localStart, value: formatLocalStartDisplay(historyRecord.localStart) },
                {
                  label: S.cols.timezone,
                  value: S.zoneOption(zoneName(historyRecord.timezone), historyRecord.timezone),
                },
                {
                  label: S.missedPolicy,
                  value: labelOf(S.missed, historyRecord.missedPolicy, 'schedule.missed'),
                },
                { label: S.cols.state, value: statusOf('schedule', historyRecord.state).label },
              ]}
            />
            {session?.deploy && !detailQuery.isFetching && !detailQuery.error && (
              <SchedulePreview
                row={historyRecord}
                detail={detailQuery.data?.schedule}
                session={session}
              />
            )}
            <DataTable<ScheduleOccurrence>
              variant="inset"
              columns={occCols}
              data={
                detailQuery.error || detailQuery.isFetching
                  ? undefined
                  : detailQuery.data?.occurrences
              }
              rowKey={(r) => r.id}
              query={detailQuery}
              empty={{ title: S.noOccs }}
            />
          </div>
        )}
      </FormDrawer>
      <ReasonModal
        open={runTarget !== null}
        title={
          runTarget ? (runTarget.occId ? S.replay : `${S.runNow} · ${runTarget.schedule.name}`) : ''
        }
        label={S.triggerReason}
        optional
        submitText={runTarget?.occId ? S.replay : S.runNow}
        submitting={trigger.isPending}
        onClose={() => {
          if (trigger.isPending) return
          triggerAttempt.current = null
          trigger.reset()
          setRunTarget(null)
        }}
        onSubmit={(reason) =>
          runTarget &&
          trigger.mutateAsync({ scheduleId: runTarget.schedule.id, occId: runTarget.occId, reason })
        }
      >
        {trigger.error ? <Notice type="error">{errorText(trigger.error)}</Notice> : null}
      </ReasonModal>
    </>
  )
}

function ScheduleDrawer({
  env,
  site,
  loadingSite,
  onClose,
  onCreated,
  session,
  editing,
}: {
  session: Session
  env: string
  site?: string
  loadingSite: boolean
  onClose: () => void
  onCreated: () => void
  /** 修改已有计划（R-08）：表单带出原设置，保存时替换原计划。 */
  editing?: ScheduleRecord
}) {
  const workflows = useWorkflows(env, session.key)
  const client = useQueryClient()
  const [bindings, setBindings] = useState<Bindings>(() => editing?.bindings ?? {})
  const active = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => active.current?.abort(), [])
  const [form] = Form.useForm<ScheduleFormValues>()
  const [dirty, setDirty] = useState(false)
  useUnsavedGuard(dirty)
  const manualZone = useRef(!!editing)
  const manualStart = useRef(!!editing)
  const submitting = useRef(false)
  const attempt = useRef<{ body: string; key: string } | null>(null)
  const formBox = useRef<HTMLDivElement>(null)

  const kind = Form.useWatch('kind', form)
  const zone = Form.useWatch('timezone', form)
  const start = Form.useWatch('localStart', form)
  const now = localTimeAt(new Date(), zone)
  const zones = zoneOptions(site ?? '', zone)

  // 现场设置可能晚于抽屉到达。用户已指定时区或当地时间时，保留对应字段。
  useEffect(() => {
    if (!site || manualZone.current || editing) return
    const fields: { name: keyof ScheduleFormValues; value: unknown; errors: string[] }[] = [
      { name: 'timezone', value: site, errors: [] },
    ]
    if (!manualStart.current) {
      fields.push({
        name: 'localStart',
        value: localTimeAt(new Date(), site, 30)?.startOf('minute'),
        errors: [],
      })
    }
    form.setFields(fields)
  }, [form, site, editing])

  const templateKey = Form.useWatch('templateKey', form)
  const templates = workflows.error ? [] : (workflows.data?.templates ?? [])
  const find = (key: string) => templates.find((t) => t.id + ':' + t.revision === key)
  const selected = find(templateKey)

  const create = useAction(
    async (v: ScheduleFormValues) => {
      const original = find(v.templateKey)
      if (!original || !schedulable(original) || workflows.isFetching)
        throw new Error(D.unsupported)
      const ctrl = new AbortController()
      active.current = ctrl
      const valid = () => !ctrl.signal.aborted && session.schedule && sameActor(client, session)
      if (!valid()) throw new Error(D.denied)
      const body = scheduleInput(v, bindings)
      const rows = effective(original, bindings)
      if (rows.length) {
        if (!session.deploy) throw new Error(D.denied)
        const latest = await workflows.refetch()
        const exact = latest.data?.templates.filter(
          (t) => t.id === body.templateId && t.revision === body.revision,
        )
        if (
          !valid() ||
          latest.error ||
          exact?.length !== 1 ||
          !sameSteps(original.spec.steps, exact[0].spec?.steps)
        )
          throw new Error(D.conflict)
        const why = await recheck(env, rows, ctrl.signal)
        if (why || !valid()) throw new Error(why || D.denied)
      }
      // 同一份输入在无回执后重试复用幂等键；修改请求体再提交使用新键。
      const serialized = JSON.stringify(body)
      if (attempt.current?.body !== serialized)
        attempt.current = { body: serialized, key: newIdempotencyKey() }
      const record = editing
        ? await updateSchedule(env, editing.id, body, ctrl.signal)
        : await createSchedule(env, body, attempt.current.key, ctrl.signal)
      if (!valid() || !receipt(env, body, record)) throw new Error(S.missingReceipt)
      if (rows.length) {
        const result = await api
          .get<{ schedule: ScheduleRecord }>(envApi(env, '/schedules/' + enc(record.id)), {
            signal: ctrl.signal,
            expectedStatus: 200,
            get skipAuthRedirect() {
              return ctrl.signal.aborted
            },
          })
          .catch(() => undefined)
        if (!valid() || !result || !receipt(env, body, result.schedule, record.id))
          throw new Error(D.unconfirmed)
      }
      return record
    },
    {
      form,
      fieldMap: { templateId: 'templateKey', revision: 'templateKey' },
      errorToast: false,
      invalidate: [releaseKeys.schedules(env)],
      success: editing ? S.edited : S.created,
      onSuccess: onCreated,
    },
  )

  // 当后端 422 仅命中嵌套步骤绑定字段（bindings.<stepKey>.*）时，在表单恢复可编辑后滚到对应步骤控件并聚焦。
  useEffect(() => {
    if (create.isPending || !isApiError(create.error)) return
    const fields = create.error.fieldErrors
    if (!fields.length) return
    const topFields = new Set([
      'name',
      'templateId',
      'revision',
      'templateKey',
      'kind',
      'timezone',
      'localStart',
      'missedPolicy',
    ])
    if (fields.some((f) => topFields.has(f.field))) return
    const target = fields.find((f) => f.field.startsWith('bindings.'))
    if (!target || !formBox.current) return
    const rest = target.field.slice('bindings.'.length)
    const dot = rest.indexOf('.')
    const stepKey = dot >= 0 ? rest.slice(0, dot) : rest
    const subField = dot >= 0 ? rest.slice(dot + 1) : ''
    const stepEl = Array.from(
      formBox.current.querySelectorAll<HTMLElement>('[data-binding-step]'),
    ).find((el) => el.dataset.bindingStep === stepKey)
    const fieldEl =
      subField && stepEl
        ? Array.from(stepEl.querySelectorAll<HTMLElement>('[data-field]')).find(
            (el) => el.dataset.field === subField,
          )
        : undefined
    const container = fieldEl ?? stepEl
    if (!container) return
    container.scrollIntoView?.({ block: 'center' })
    const control = container.querySelector<HTMLElement>(
      'input[role="combobox"]:not(:disabled), input:not([type="checkbox"]):not(:disabled), textarea:not(:disabled), input[type="checkbox"]:not(:disabled), button:not(:disabled)',
    )
    control?.focus({ preventScroll: true })
  }, [create.error, create.isPending])

  function changed(fields: Partial<ScheduleFormValues>) {
    setDirty(true)
    if (create.error) create.reset()
    if (
      'templateKey' in fields &&
      fields.templateKey !== (editing && editing.templateId + ':' + editing.revision)
    )
      setBindings({})
    if (fields.timezone) {
      manualZone.current = true
      if (!manualStart.current)
        form.setFieldValue(
          'localStart',
          localTimeAt(new Date(), fields.timezone, 30)?.startOf('minute'),
        )
    }
    if ('localStart' in fields) manualStart.current = true
  }

  const dayOptions = [1, 2, 3, 4, 5, 6, 0].map((value) => ({ value, label: S.weekdays[value] }))
  const templateHelp = workflows.error ? (
    <>
      {errorText(workflows.error)}{' '}
      <Button variant="link" onClick={() => void workflows.refetch()}>
        {msg.common.retry}
      </Button>
    </>
  ) : !workflows.isPending && !templates.length ? (
    <>
      {S.templateMissing}
      <Link to={envHref(env, 'release/workflows')}>{S.goTemplates}</Link>
    </>
  ) : undefined

  return (
    <FormDrawer
      open
      dirty={dirty}
      size={720}
      title={editing ? S.editTitle(editing.name) : S.createTitle}
      submitting={create.isPending}
      error={create.error ? errorText(create.error) : undefined}
      onClose={() => {
        if (!submitting.current) onClose()
      }}
      onSubmit={form.submit}
    >
      <div ref={formBox}>
        {editing && (
          <Hint>
            {editing.state === 'paused' ? `${S.editHint}${S.editPausedHint}` : S.editHint}
          </Hint>
        )}
        <Form
          form={form}
          initialValues={
            editing
              ? {
                  name: editing.name,
                  templateKey: editing.templateId + ':' + editing.revision,
                  kind: editing.kind,
                  timezone: editing.timezone,
                  localStart: parseLocalStart(editing.localStart) ?? undefined,
                  missedPolicy: editing.missedPolicy,
                }
              : { kind: 'daily', missedPolicy: 'skip' }
          }
          disabled={create.isPending}
          scrollToFirstError={{ focus: true }}
          onValuesChange={changed}
          onFinish={(v) => {
            if (submitting.current) return
            submitting.current = true
            create.mutate(v, {
              onSettled: () => {
                submitting.current = false
              },
            })
          }}
        >
          <Form.Item
            name="name"
            label={S.name}
            rules={[{ required: true, whitespace: true, message: S.nameRequired }]}
          >
            <Input
              autoFocus
              maxLength={150}
              onEnter={(e) => {
                e.preventDefault()
                form.submit()
              }}
            />
          </Form.Item>
          <Form.Item
            name="templateKey"
            label={S.template}
            extra={templateHelp}
            rules={[{ required: true, message: S.templateRequired }]}
          >
            <Select
              searchable
              loading={workflows.isPending}
              placeholder={S.templateRequired}
              options={templates.map((t) => ({
                value: t.id + ':' + t.revision,
                label: S.fixedRevision(t.name, t.revision),
                title: schedulable(t) ? undefined : D.unsupported,
              }))}
            />
          </Form.Item>
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item name="kind" label={S.ruleKind} rules={[{ required: true }]}>
                <Segmented
                  block
                  options={Object.entries(S.kind).map(([value, label]) => ({ value, label }))}
                />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="timezone"
                label={S.timezone}
                extra={
                  !zone
                    ? loadingSite
                      ? S.timezonePending
                      : S.timezoneError
                    : !now && S.timezoneInvalid
                }
                rules={[
                  { required: true, message: S.zonePlaceholder },
                  {
                    validator: (_, value) =>
                      !value || localTimeAt(new Date(), value)
                        ? Promise.resolve()
                        : Promise.reject(new Error(S.timezoneInvalid)),
                  },
                ]}
              >
                <Select searchable placeholder={S.zonePlaceholder} options={zones} />
              </Form.Item>
            </div>
          </div>
          {kind === 'weekly' && (
            <Form.Item label={S.weekday}>
              <Segmented
                block
                aria-label={S.weekday}
                options={dayOptions}
                value={start?.day() ?? -1}
                onChange={(value) => {
                  const base = start ?? localTimeAt(new Date(), zone, 30)?.startOf('minute')
                  const current = localTimeAt(new Date(), zone)
                  if (!base || !current) {
                    form.setFields([
                      { name: 'timezone', errors: [zone ? S.timezoneInvalid : S.zonePlaceholder] },
                    ])
                    return
                  }
                  const localStart = atWeekday(base, Number(value), current)
                  changed({ localStart })
                  form.setFields([{ name: 'localStart', value: localStart, errors: [] }])
                }}
              />
            </Form.Item>
          )}
          <Form.Item
            name="localStart"
            label={S.localStart}
            extra={
              <span aria-live="polite">
                {kind === 'weekly' && start && zone
                  ? S.weeklyHelp(ruleText('weekly', start.format(localFormat)), zoneName(zone))
                  : S.localStartHelp}
              </span>
            }
            dependencies={['timezone', 'kind']}
            getValueProps={(v?: Dayjs) => ({ value: v?.format('YYYY-MM-DD HH:mm:ss') })}
            normalize={(v?: string) =>
              v ? parseLocalStart(v.slice(0, 16).replace(' ', 'T')) : undefined
            }
            rules={[
              { required: true, message: S.localStartPlaceholder },
              {
                validator: (_, v?: Dayjs) => {
                  const current = localTimeAt(new Date(), form.getFieldValue('timezone'))
                  // 修改重复执行的计划时，起始时间可以早于现在，之后从现在起按规则继续。
                  if (editing && form.getFieldValue('kind') !== 'once') return Promise.resolve()
                  return !v || !current || v.isAfter(current, 'minute')
                    ? Promise.resolve()
                    : Promise.reject(new Error(S.futureStart))
                },
              },
            ]}
          >
            <DateTimePicker
              minutes
              min={(!editing || kind === 'once') && now ? now.format('YYYY-MM-DD') : undefined}
              placeholder={S.localStartPlaceholder}
            />
          </Form.Item>
          <Form.Item name="missedPolicy" label={S.missedPolicy} rules={[{ required: true }]}>
            <Select
              options={Object.entries(S.missed).map(([value, label]) => ({ value, label }))}
            />
          </Form.Item>
          {selected && (
            <ScheduleBindings
              session={session}
              template={selected}
              busy={create.isPending}
              errors={isApiError(create.error) ? create.error.fieldErrors : undefined}
              value={bindings}
              update={(next) => {
                setDirty(true)
                setBindings(next)
                create.reset()
              }}
            />
          )}
        </Form>
      </div>
    </FormDrawer>
  )
}
