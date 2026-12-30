import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from '@/lib/router'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { HexGrid, HexLegend, hexSizeFor, type HexGroup } from '@/domain/Hex/HexGrid'
import { ViewSwitch } from '@/domain/Hex/ViewSwitch'
import { errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import {
  deliveryKeys,
  runSitePrecheck,
  useLatestPrecheck,
  waivePrecheckItem,
  type PrecheckItem,
} from '../api'
import { commandError, rejectedCommand } from '../projectActions'
import { labelOf } from '@/lib/status'
import { ServiceTarget } from './ServiceTarget'
import {
  Button,
  DataTable,
  EmptyState,
  ErrorState,
  Loading,
  Notice,
  ReasonModal,
  RowActions,
  SectionTitle,
  SegmentBar,
  Segmented,
  Status,
  StatusDot,
  Time,
} from '@/kit'

const D = msg.delivery

function countHexStates(groups: HexGroup[]): Record<string, number> {
  const counts: Record<string, number> = {}
  for (const g of groups) {
    for (const it of g.items) counts[it.state] = (counts[it.state] ?? 0) + 1
  }
  return counts
}

const resultOrder = (item: PrecheckItem) =>
  item.status === 'failed' ? 0 : item.status === 'warning' ? 1 : 2

/** 没通过又不能豁免的：只能修好再查，话写在原因下面，不放进操作列。 */
const locked = (item: PrecheckItem) => item.status === 'failed' && !item.waivable

interface VersionPrecheckProps {
  env: string
  projectId: string
  versionId: string
  label: string
  blocked: boolean
  canExec: boolean
}

type Operation =
  { action: 'run' } | { action: 'waive'; runId: string; itemId: string; reason: string }

export function VersionPrecheck({
  env,
  projectId,
  versionId,
  label,
  blocked,
  canExec,
}: VersionPrecheckProps) {
  const client = useQueryClient()
  const precheck = useLatestPrecheck(env, projectId, versionId)
  const run = precheck.data
  const [params] = useSearchParams()
  const inspect = params.has('precheckId') && params.get('versionId') === versionId
  const exact =
    inspect &&
    !precheck.isFetching &&
    !precheck.error &&
    !!run &&
    params.getAll('precheckId').length === 1 &&
    params.getAll('versionId').length === 1 &&
    run.id === params.get('precheckId')
  const marker = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (exact) {
      marker.current?.focus({ preventScroll: true })
      marker.current?.scrollIntoView?.({ block: 'center' })
    }
  }, [exact, run?.id])
  const [view, setView] = useState<'table' | 'hex'>('table')
  const [hidden, setHidden] = useState<string[]>([])
  const [requested, setRequested] = useState<PrecheckItem | null>(null)
  const key = deliveryKeys.precheck(env, projectId, versionId)
  const pending = useIsMutating({ mutationKey: key }) > 0
  useEffect(() => {
    if (rejectedCommand(precheck.error))
      void client.invalidateQueries({ queryKey: deliveryKeys.project(env, projectId) })
  }, [client, env, projectId, precheck.error])
  const operation = useMutation({
    mutationKey: key,
    mutationFn: (op: Operation) =>
      op.action === 'run'
        ? runSitePrecheck(env, versionId, projectId)
        : waivePrecheckItem(env, op.runId, op.itemId, op.reason),
    onSuccess: () => setRequested(null),
    onSettled: async (_, error) => {
      if (error && !rejectedCommand(error)) return
      await Promise.all([
        client.invalidateQueries({ queryKey: key }),
        client.invalidateQueries({ queryKey: deliveryKeys.project(env, projectId) }),
      ])
    },
  })
  const busy = precheck.isFetching || operation.isPending || pending
  const expired =
    isApiError(precheck.error) &&
    ['precheck_expired', 'precheck_stale'].includes(precheck.error.code)
  const error = operation.isError
    ? errorText(rejectedCommand(operation.error) ? commandError(operation.error) : operation.error)
    : ''
  const submit = (op: Operation) => {
    if (!canExec || busy || client.isMutating({ mutationKey: key })) return
    operation.mutate(op)
  }
  // 不通过、警告在前，通过的在后；同一种结果保持检查的先后
  const items = useMemo(
    () => [...(run?.items ?? [])].sort((a, b) => resultOrder(a) - resultOrder(b)),
    [run],
  )
  const issues = useMemo(() => items.filter((it) => resultOrder(it) < 2), [items])
  const [everything, setEverything] = useState(false)
  // 有要处理的时候先只列要处理的，几十条“通过”不盖住两条“不通过”
  const partial = issues.length > 0 && issues.length < items.length
  const shown = partial && !everything ? issues : items
  const maintenance = useMemo(
    () => [
      ...new Set(
        items.flatMap((it) =>
          it.category === 'node_maintenance' &&
          it.status === 'warning' &&
          it.targetHost &&
          it.runId === run?.id
            ? [it.targetHost]
            : [],
        ),
      ),
    ],
    [items, run?.id],
  )
  const waivable = (item: PrecheckItem) =>
    canExec &&
    !!run &&
    item.runId === run.id &&
    !!item.id &&
    !precheck.error &&
    item.status === 'failed' &&
    item.waivable
  // 原记录被其他人重查或豁免时，旧弹窗不能沿用到新记录。
  const waiveItem =
    requested &&
    items.find((it) => it.id === requested.id && it.runId === requested.runId && waivable(it))
  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>()
    for (const it of items) {
      const cat = labelOf(D.precheck.category, it.category, 'delivery.precheckCategory')
      const g = map.get(cat) ?? { key: it.category, name: cat, items: [] }
      const st =
        it.status === 'passed' || it.status === 'waived'
          ? 'ok'
          : it.status === 'warning'
            ? 'warn'
            : it.status === 'failed'
              ? 'err'
              : 'idle'
      g.items.push({
        id: it.id,
        state: st,
        name: it.targetHost || it.serviceName || it.checkName,
        why: it.message,
      })
      map.set(cat, g)
    }
    return [...map.values()]
  }, [items])

  const checkLabels = {
    ok: D.precheck.status.passed,
    warn: D.precheck.status.warning,
    err: D.precheck.status.failed,
    idle: D.precheck.status.pending,
  }

  return (
    <div className="flex flex-col gap-3" role="region" aria-label={label} aria-busy={busy}>
      {inspect &&
        !precheck.isFetching &&
        (exact ? (
          <div ref={marker} tabIndex={-1}>
            <Notice type="info">
              {D.precheck.lastRun} · {versionId} · {run.id}
            </Notice>
          </div>
        ) : (
          <Notice type="warning">{D.precheck.wrongRun}</Notice>
        ))}
      <SectionTitle
        extra={
          canExec &&
          !precheck.isPending &&
          (!precheck.error || expired) && (
            <Button
              variant="outline"
              size="sm"
              loading={pending}
              disabled={busy}
              onClick={() => submit({ action: 'run' })}
            >
              {run || expired ? D.precheck.rerun : D.precheck.run}
            </Button>
          )
        }
      >
        {label}
      </SectionTitle>
      {error && !waiveItem && <Notice type="error">{error}</Notice>}
      {run && !precheck.error && (
        <>
          <SegmentBar
            parts={[
              { label: D.precheck.status.failed, count: run.failedCount, tone: 'error' as const },
              {
                label: D.precheck.status.warning,
                count: run.warningCount,
                tone: 'warning' as const,
              },
              { label: D.precheck.status.passed, count: run.passedCount, tone: 'success' as const },
              { label: D.precheck.waived, count: run.waivedCount, tone: 'neutral' as const },
            ].filter((part) => part.count > 0)}
          />
          {/* 看哪些、怎么看放在同一行：左边是哪一次的结果，右边先选范围再选表格或蜂窝 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-13 text-muted-foreground">
              <span>
                {D.precheck.lastRun} <Time value={run.createdAt} />
              </span>
              {blocked && run.gateSatisfied && (
                <StatusDot tone="warning">{D.precheck.historyOnly}</StatusDot>
              )}
            </div>
            <div className="flex items-center gap-2">
              {partial && view === 'table' && (
                <Segmented
                  size="sm"
                  value={everything ? 'all' : 'issues'}
                  onChange={(v) => setEverything(v === 'all')}
                  options={[
                    { value: 'issues', label: D.precheck.onlyIssues(issues.length) },
                    { value: 'all', label: D.precheck.allChecks(items.length) },
                  ]}
                />
              )}
              <ViewSwitch hex={view === 'hex'} onChange={(on) => setView(on ? 'hex' : 'table')} />
            </div>
          </div>
        </>
      )}
      {!precheck.error && <MaintenanceNotice names={maintenance} />}
      {precheck.isPending ? (
        <Loading rows={2} />
      ) : precheck.error ? (
        <ErrorState
          error={rejectedCommand(precheck.error) ? commandError(precheck.error) : precheck.error}
          onRetry={busy || expired ? undefined : () => void precheck.refetch()}
        />
      ) : !run ? (
        <EmptyState
          title={D.precheck.noRun}
          description={canExec ? D.precheck.noRunDesc : undefined}
        />
      ) : view === 'hex' ? (
        <div className="flex flex-col gap-3">
          <HexLegend
            mode="check"
            counts={countHexStates(hexGroups)}
            hidden={hidden}
            labels={checkLabels}
            onToggle={(st) =>
              setHidden((prev) =>
                prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st],
              )
            }
          />
          <HexGrid
            mode="check"
            groups={hexGroups}
            hidden={hidden}
            labels={checkLabels}
            ariaLabel={label}
            size={hexSizeFor(items.length)}
          />
        </div>
      ) : (
        <DataTable<PrecheckItem>
          columns={[
            // 步骤里的结果表没有列设置：主机和服务合成一列，“说明”是要照着处理的原因，放不下就换行，不截断；
            // 检查时间写在上方的“上次检查”里
            {
              key: 'svc',
              title: D.run.cols.serviceTarget,
              width: 176,
              render: (_, r) => <ServiceTarget service={r.serviceName} target={r.targetHost} />,
            },
            {
              key: 'cat',
              title: D.precheck.cols.category,
              width: 104,
              render: (_, r) =>
                labelOf(D.precheck.category, r.category, 'delivery.precheckCategory'),
            },
            {
              key: 'st',
              title: D.precheck.cols.status,
              width: 88,
              render: (_, r) => <Status domain="precheck" value={r.status} />,
            },
            {
              key: 'msg',
              optional: true,
              title: D.precheck.cols.message,
              render: (_, r) =>
                r.message || locked(r) ? (
                  <span className="block whitespace-normal py-1.5 [overflow-wrap:anywhere]">
                    {r.message}
                    {locked(r) && (
                      <span className="block text-13 text-muted-foreground">
                        {D.precheck.nonWaivable}
                      </span>
                    )}
                  </span>
                ) : (
                  msg.common.empty
                ),
            },
            {
              key: 'ops',
              title: D.precheck.cols.actions,
              width: 72,
              render: (_, r) => (
                <RowActions
                  actions={[
                    waivable(r) && {
                      key: 'waive',
                      label: D.precheck.waive,
                      disabled: busy,
                      disabledReason: msg.common.loading,
                      onClick: () => {
                        operation.reset()
                        setRequested(r)
                      },
                    },
                  ]}
                />
              ),
            },
          ]}
          data={shown}
          rowKey={(r) => r.id}
          query={precheck}
          ariaLabel={label}
          variant="inset"
          noFoot
          empty={{ title: D.precheck.noItems }}
        />
      )}

      <ReasonModal
        open={!!waiveItem}
        title={waiveItem ? D.precheck.waiveTitle(waiveItem.checkName) : ''}
        optional
        submitText={D.precheck.waive}
        submitting={busy}
        onClose={() => {
          if (!busy) setRequested(null)
        }}
        onSubmit={(reason) => {
          if (waiveItem)
            submit({ action: 'waive', runId: waiveItem.runId, itemId: waiveItem.id, reason })
        }}
      >
        <p>{label}</p>
        <p>{D.precheck.waiveBody}</p>
        {error && <Notice type="error">{error}</Notice>}
      </ReasonModal>
    </div>
  )
}
