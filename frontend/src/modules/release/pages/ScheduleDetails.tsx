import { useState } from 'react'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { middleEllipsis, timeHint } from '@/lib/format'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useDisplayedPage } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { Link } from '@/lib/router'
import { labelOf, statusOf } from '@/lib/status'
import {
  Button,
  Hint,
  Time,
  type Column,
  DataTable,
  DescriptionList,
  Drawer,
  ErrorState,
  Loading,
  Mono,
  RowActions,
  Status,
  SubTabs,
  Tag,
  TIME_WIDTH,
  Tooltip,
} from '@/kit'
import { useScheduleDetail, type ScheduleOccurrence, type ScheduleRecord } from '../api'
import { SchedulePreview } from '../deploySteps/ScheduleBindings'
import type { Session } from '../flowProjects/lookup'
import { localTimeAt, occurrenceReasonText, ruleText, zoneName } from '../schedule'
import { formatLocalStartDisplay } from '../util'

const S = msg.release.schedules
const DISPLAY = 'YYYY-MM-DD HH:mm:ss'

export function ScheduleTime({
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

export function ScheduleResult({
  value,
}: {
  value: Pick<ScheduleOccurrence, 'state' | 'runState'>
}) {
  return value.runState ? (
    <Status domain="workflowRun" value={value.runState} />
  ) : (
    <Status domain="scheduleOccurrence" value={value.state} />
  )
}

export type ScheduleTarget = { row: ScheduleRecord; initial: 'definition' | 'history' }

type ScheduleDetailsProps = {
  env: string
  scope: string
  session?: Session
  site?: string
  target: ScheduleTarget
  canReplay: boolean
  onReplay: (schedule: ScheduleRecord, occId: string) => void
  onClose: () => void
}

export function ScheduleDetails(props: ScheduleDetailsProps) {
  const { row, initial } = props.target
  const [tab, setTab] = useState<string>(initial)
  const [plans, setPlans] = useState([row.id])
  const selected = plans[plans.length - 1]
  return (
    <Drawer
      open
      size={960}
      title={row.name}
      onClose={props.onClose}
      bodyClassName="flex flex-col overflow-hidden p-0"
    >
      <SubTabs
        aria-label={row.name}
        items={[
          { key: 'definition', label: S.definition },
          { key: 'history', label: S.history },
        ]}
        active={tab}
        onChange={setTab}
      />

      {/* 每个计划有自己的翻页记录，换计划时丢弃上一版的游标。 */}
      <Plan key={selected} {...props} tab={tab} plans={plans} onPlans={setPlans} />
    </Drawer>
  )
}

function Plan({
  env,
  scope,
  session,
  site,
  target,
  canReplay,
  onReplay,
  tab,
  plans,
  onPlans,
}: ScheduleDetailsProps & {
  tab: string
  plans: string[]
  onPlans: (plans: string[]) => void
}) {
  const row = target.row
  const selected = plans[plans.length - 1]
  const historical = plans.length > 1
  const [before, setBefore] = useState<string>()
  const query = useScheduleDetail(env, selected, scope, before)
  const current = query.error || query.isFetching ? undefined : query.data
  const page = useDisplayedPage(
    JSON.stringify([scope, selected]),
    current,
    query.isFetching && !query.error,
  )
  const pager = useCursorPager({ before: before ?? '', setBefore }, current?.nextCursor)
  const record = page?.schedule ?? row
  const occurrences = page?.occurrences
  const replayable =
    !historical &&
    canReplay &&
    record.state !== 'cancelled' &&
    occurrences?.some((r) => r.state === 'blocked' || r.state === 'skipped')
  const hasRuns = occurrences?.some((r) => !!r.workflowRunId)
  const hasSchedule = occurrences?.some((r) => !!r.scheduledAt)
  const cols: Column<ScheduleOccurrence>[] = [
    {
      key: 'created',
      title: site ? S.occCols.createdAt : S.utcCreatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <ScheduleTime value={r.createdAt} site={site} plan={record.timezone} />,
    },
    {
      key: 'tr',
      title: S.occCols.trigger,
      width: 100,
      render: (_, r) => (
        <Tag hue={hueOf('trigger', r.trigger)}>
          {labelOf(S.triggerKind, r.trigger, 'schedule.trigger')}
        </Tag>
      ),
    },
    {
      key: 'st',
      title: S.occCols.state,
      width: 100,
      render: (_, r) => <ScheduleResult value={r} />,
    },
    {
      key: 'run',
      title: S.occCols.run,
      width: 140,
      render: (_, r) => {
        if (!r.workflowRunId) return msg.common.empty
        if (!current) return <Mono>{middleEllipsis(r.workflowRunId, 8, 4)}</Mono>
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
      key: 'at',
      title: site ? S.occCols.scheduledAt : S.utcScheduledAt,
      width: TIME_WIDTH,
      render: (_, r) => <ScheduleTime value={r.scheduledAt} site={site} plan={record.timezone} />,
    },
  ]
  if (replayable) {
    cols.push({
      key: 'ops',
      title: S.occCols.actions,
      width: 96,
      render: (_, r) => (
        <RowActions
          actions={[
            r.state === 'blocked' || r.state === 'skipped'
              ? {
                  key: 'rep',
                  label: S.replay,
                  disabled: !current || r.state === 'skipped',
                  disabledReason: !current ? msg.common.loading : S.skipped,
                  onClick: () => onReplay(record, r.id),
                }
              : false,
          ]}
        />
      ),
    })
  }

  const previous = page?.previousScheduleId
  return (
    <>
      {(historical || previous) && (
        <div className="flex shrink-0 flex-wrap items-center gap-2 border-b px-5 py-2 max-md:px-4">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            {historical ? <Tag>{S.previousPlan}</Tag> : <Tag>{S.currentPlan}</Tag>}
            {page && (
              <>
                {historical && <span className="break-all">{record.name}</span>}
                <Hint>
                  <Time value={record.createdAt} />
                </Hint>
              </>
            )}
          </div>
          <div className="ml-auto flex flex-wrap items-center gap-2">
            {previous && !plans.includes(previous) && (
              <Button
                variant="outline"
                disabled={!current}
                onClick={() => onPlans([...plans, previous])}
              >
                {S.olderPlan}
              </Button>
            )}
            {plans.length > 2 && (
              <Button variant="outline" onClick={() => onPlans(plans.slice(0, -1))}>
                {S.newerPlan}
              </Button>
            )}
            {historical && (
              <Button variant="outline" onClick={() => onPlans([row.id])}>
                {S.backToCurrent}
              </Button>
            )}
          </div>
        </div>
      )}
      {tab === 'history' ? (
        <DataTable<ScheduleOccurrence>
          variant="drawer"
          columns={cols.filter((c) => {
            if (c.key === 'run') return hasRuns
            if (c.key === 'at') return hasSchedule
            return true
          })}
          flexMinWidth={112}
          data={occurrences}
          cursor={
            before || page?.nextCursor
              ? {
                  ...pager,
                  hasPrev: !!current && pager.hasPrev,
                  hasNext: !!current && pager.hasNext,
                }
              : undefined
          }
          rowKey={(r) => r.id}
          query={query}
          empty={{ title: S.noOccs }}
        />
      ) : query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : !page ? (
        <Loading />
      ) : (
        <div className="flex min-h-0 flex-1 flex-col gap-6 overflow-y-auto p-5 max-md:p-4">
          <DescriptionList
            columns={2}
            items={[
              {
                label: S.template,
                value: S.fixedRevision(record.templateName, record.revision),
              },
              {
                label: S.cols.rule,
                value: ruleText(record.kind, record.localStart),
              },
              { label: S.localStart, value: formatLocalStartDisplay(record.localStart) },
              {
                label: S.cols.timezone,
                value: S.zoneOption(zoneName(record.timezone), record.timezone),
              },
              {
                label: S.missedPolicy,
                value: labelOf(S.missed, record.missedPolicy, 'schedule.missed'),
              },
              { label: S.cols.state, value: statusOf('schedule', record.state).label },
            ]}
          />

          {session?.deploy && (
            <SchedulePreview
              row={historical ? record : row}
              detail={page.schedule}
              session={session}
            />
          )}
        </div>
      )}
    </>
  )
}
