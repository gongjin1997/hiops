import { msg } from '@/i18n'
import { useMedia } from '@/lib/compat/useMedia'
import { isApiError } from '@/lib/request/errors'
import { useCheckRuns, type CheckDefinition, type CheckRun, type useChecks } from '../api'
import { useCheckSwitch } from './checkLink'
import T from '../incidentMessages.json'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatActorName, formatDuration, secondsBetween } from '@/lib/format'
import { usePermissions } from '@/lib/auth'
import L from './detailMessages.json'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  Drawer,
  FormDrawer,
  internalError,
  Loading,
  Mono,
  NameLink,
  Notice,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'

const C = msg.monitor.checks

function label(labels: Record<string, string>, value: string) {
  if (typeof value !== 'string' || !value) return L.unknown
  return Object.hasOwn(labels, value) ? labels[value] : value
}

const triggers = {
  ...C.triggers,
  delivery_start: L.deliveryStart,
  delivery_test: L.deliveryTest,
  stack: L.stack,
}

function failure(error: unknown, retry: () => void, runs = false) {
  const status = isApiError(error) ? error.status : undefined
  const text =
    status === 403
      ? L.denied
      : status === 404
        ? runs
          ? L.missingRuns
          : L.missing
        : (internalError(error)?.text ?? (runs ? L.unavailableRuns : L.unavailable))
  return (
    <Notice
      type="error"
      action={
        status !== 403 &&
        status !== 404 && (
          <Button variant="outline" size="sm" onClick={retry}>
            {msg.common.retry}
          </Button>
        )
      }
    >
      {text}
    </Notice>
  )
}

const columns: Column<CheckRun>[] = [
  {
    key: 'startedAt',
    title: C.runCols.startedAt,
    width: TIME_WIDTH,
    render: (_, r) => <Time value={r.startedAt} />,
  },
  {
    key: 'trigger',
    title: C.runCols.trigger,
    width: 96,
    render: (_, r) => label(triggers, r.triggerType),
  },
  {
    key: 'status',
    title: C.runCols.status,
    width: 96,
    render: (_, r) => <Status domain="checkVerdict" value={r.status} />,
  },
  {
    key: 'passRate',
    title: C.runCols.passRate,
    width: 96,
    render: (_, r) => (Number.isFinite(r.passRate) ? `${r.passRate}%` : msg.common.empty),
  },
  {
    key: 'actor',
    title: T.actor,
    width: 120,
    defaultHidden: true,
    render: (_, r) =>
      r.startedBy === 'scheduler' ? T.scheduler : formatActorName(r.startedBy) || T.unknownActor,
  },
  {
    key: 'elapsed',
    title: T.elapsed,
    width: 96,
    defaultHidden: true,
    render: (_, r) =>
      r.finishedAt ? formatDuration(secondsBetween(r.startedAt, r.finishedAt)) : msg.common.empty,
  },
  {
    key: 'summary',
    title: C.runCols.summary,
    render: (_, r) => (typeof r.summary === 'string' && r.summary ? r.summary : msg.common.empty),
  },
]

function History({ env, id }: { env: string; id: string }) {
  const runs = useCheckRuns(env, id)
  const items = runs.data?.items
  if (
    runs.error ||
    (!runs.isPending &&
      (!Array.isArray(items) ||
        items.some(
          (r: CheckRun & { projectId?: string }) =>
            !r || r.checkId !== id || (r.projectId !== undefined && r.projectId !== env),
        )))
  ) {
    return failure(runs.error, () => void runs.refetch(), true)
  }
  return (
    <DataTable<CheckRun>
      variant="inset"
      noFoot
      columns={columns}
      rowKey={(r) => r.id}
      data={items}
      query={runs}
      empty={{ title: C.noRuns }}
      ariaLabel={C.runsHistory}
    />
  )
}

function Facts({
  check,
  compact,
  longName,
}: {
  check: CheckDefinition
  compact: boolean
  longName: boolean
}) {
  const env = useRequiredEnvId()
  const permission = usePermissions(env)
  const scope =
    check.scopeType === 'service' ? T.service : check.scopeType === 'stack' ? T.stack : T.periodic
  const verdict = check.lastVerdict || 'pending'
  return (
    <DescriptionList
      columns={compact ? 1 : 2}
      items={[
        { label: T.scope, value: [scope, check.scopeId].filter(Boolean).join(' · ') },
        !!check.stage && {
          label: T.stage,
          value:
            check.stage === 'start'
              ? T.checkStart
              : check.stage === 'test'
                ? T.checkTest
                : check.stage,
        },
        check.scopeType === 'service' &&
          !permission.error &&
          permission.has('delivery.project:read') && {
            label: T.source,
            value: <NameLink to={envHref(env, 'delivery/service-catalog')}>{T.catalog}</NameLink>,
          },
        Array.isArray(check.config?.targetHosts) &&
          !!check.config.targetHosts.length &&
          check.config.targetHosts.every((h) => typeof h === 'string') && {
            label: T.targetHosts,
            value: check.config.targetHosts.join(T.targetSeparator),
            span: 'all',
          },
        longName && { label: C.cols.name, value: check.name, span: 'all' },
        { label: L.id, value: <Mono>{check.id}</Mono> },
        { label: C.form.status, value: label(C.statuses, check.status) },
        { label: C.cols.type, value: label(C.types, check.checkType) },
        { label: C.cols.executor, value: label(C.executors, check.executor) },
        { label: C.cols.verdict, value: <Status domain="checkVerdict" value={verdict} /> },
        { label: C.cols.lastRun, value: <Time value={check.lastRunAt} /> },
        {
          label: C.cols.period,
          value: Number.isFinite(check.periodSeconds)
            ? C.periodSec(check.periodSeconds)
            : msg.common.empty,
        },
        {
          label: C.cols.failures,
          value:
            Number.isFinite(check.consecutiveFailures) && Number.isFinite(check.alertAfterFailures)
              ? C.failurePair(check.consecutiveFailures, check.alertAfterFailures)
              : msg.common.empty,
        },
      ]}
    />
  )
}

// The shared drawer initially focuses a wrapper outside role="dialog".
// Keep keyboard focus on this read-only panel, including retry/copy controls.
function focusDetail(node: HTMLDivElement | null) {
  const dialog = node?.closest<HTMLElement>('[role="dialog"]')
  if (!dialog) return
  const controls = () =>
    Array.from(
      dialog.querySelectorAll<HTMLElement>('button:enabled, input:enabled, a[href]'),
    ).filter((el) => el.tabIndex >= 0)
  const frame = requestAnimationFrame(() => {
    if (!dialog.contains(document.activeElement)) controls()[0]?.focus({ preventScroll: true })
  })
  function cycle(event: KeyboardEvent) {
    if (event.key !== 'Tab' || event.ctrlKey || event.metaKey || event.altKey) return
    const buttons = controls()
    const first = buttons[0]
    const last = buttons.at(-1)
    if (event.target === (event.shiftKey ? first : last)) {
      event.preventDefault()
      ;(event.shiftKey ? last : first)?.focus()
    }
  }
  dialog.addEventListener('keydown', cycle)
  return () => {
    cancelAnimationFrame(frame)
    dialog.removeEventListener('keydown', cycle)
  }
}

interface Props {
  env: string
  id: string
  checks: ReturnType<typeof useChecks>
  row: CheckDefinition | null | undefined
  onClose: () => void
}

export function CheckDetail({ env, id, checks, row, onClose }: Props) {
  useCheckSwitch()
  const compact = useMedia('(max-width: 767px)')
  let content
  let title = L.title
  if (!id) content = <Notice type="error">{L.invalid}</Notice>
  else if (checks.isPending || checks.isPlaceholderData || checks.isFetching) content = <Loading />
  else if (checks.error || !Array.isArray(checks.data?.items) || row === null) {
    content = failure(checks.error, () => void checks.refetch())
  } else if (!row || row.id !== id) {
    content = <Notice type="error">{L.missing}</Notice>
  } else {
    // The header does not wrap unbroken names. Keep the full value in the facts instead.
    const longName = Array.from(row.name).length > (compact ? 14 : 32)
    if (!longName) title = C.runsDrawerTitle(row.name)
    content = (
      <div className="flex flex-col gap-6">
        <Facts check={row} compact={compact} longName={longName} />
        <SectionTitle>{C.runsHistory}</SectionTitle>
        <History env={env} id={row.id} />
      </div>
    )
  }
  const body = <div ref={focusDetail}>{content}</div>
  if (compact)
    return (
      <Drawer
        open
        size="full"
        title={title}
        onClose={onClose}
        footer={
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button variant="outline" onClick={onClose}>
              {msg.common.close}
            </Button>
          </div>
        }
      >
        {body}
      </Drawer>
    )
  return (
    <FormDrawer open title={title} readOnly onClose={onClose} onSubmit={onClose}>
      {body}
    </FormDrawer>
  )
}
