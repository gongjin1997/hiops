import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from '@/lib/router'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'

import { useResultPage } from './ResultView'
import { ViewSwitch } from '@/domain/Hex/ViewSwitch'
import { msg } from '@/i18n'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { CheckGrid } from './CheckGrid'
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
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import { ServiceTarget } from './ServiceTarget'
import {
  Button,
  DataTable,
  EmptyState,
  ErrorState,
  Hint,
  Loading,
  Notice,
  ReasonModal,
  RowActions,
  SectionTitle,
  Segmented,
  SegmentBar,
  Status,
  StatusDot,
  Time,
} from '@/kit'

const D = msg.delivery

const resultOrder = (item: PrecheckItem) =>
  item.status === 'failed' ? 0 : item.status === 'warning' ? 1 : 2

interface VersionPrecheckProps {
  env: string
  projectId: string
  versionId: string
  label: string
  blocked: boolean
  canExec: boolean
  /** 刚生成的第几份计划：换了就自动检查一次，0 表示不自动 */
  auto?: number
  /** 本工程的规划步骤；不能改规划时不传 */
  planning?: string
}

/** 没过的检查去哪里改：规划里的事在本工程改，节点和证书到各自的列表。没有能去的地方时不给。 */
function useFix(env: string, planning?: string) {
  const perms = usePermissions(env)
  const F = D.precheck.fix
  return (item: PrecheckItem) => {
    if (!['failed', 'warning'].includes(item.status)) return undefined
    switch (item.category) {
      case 'params_valid':
      case 'port_check':
      case 'deploy_mode':
      case 'planning_hosts':
        return planning ? { label: F.plan, to: planning } : undefined
      case 'node_online':
      case 'node_maintenance':
      case 'artifact_stage':
        return perms.has('node.agent:read')
          ? {
              label: F.node,
              to:
                envHref(env, 'assets/nodes') +
                (item.targetHost ? `?q=${enc(item.targetHost)}` : ''),
            }
          : undefined
      case 'certificate_expiry':
        return perms.has('config.item:read')
          ? { label: F.cert, to: envHref(env, 'config/certificates') }
          : undefined
      default:
        return undefined
    }
  }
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
  auto = 0,
  planning,
}: VersionPrecheckProps) {
  const fix = useFix(env, planning)
  const client = useQueryClient()
  const precheck = useLatestPrecheck(env, projectId, versionId)
  const [params] = useSearchParams()
  const inspect = params.has('precheckId') && params.get('versionId') === versionId
  const requestedId =
    inspect && params.getAll('precheckId').length === 1 && params.getAll('versionId').length === 1
      ? params.get('precheckId')
      : null
  // 同版本的预检允许跨工程复用。已不适用的其他工程记录只按明确指向它的链接显示。
  const result = precheck.data
  const otherProject = !!result?.projectId && result.projectId !== projectId
  const run = otherProject && blocked && result.id !== requestedId ? null : result
  const exact = !!run && run.id === requestedId && !precheck.isFetching && !precheck.error
  const marker = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (exact) {
      marker.current?.focus({ preventScroll: true })
      marker.current?.scrollIntoView?.({ block: 'center' })
    }
  }, [exact, run?.id])
  const [hex, setHex] = useState(false)
  const [focused, focus] = useState<string>()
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
  const ran = useRef(0)
  const { mutate: start } = operation
  useEffect(() => {
    if (!auto || ran.current === auto || !canExec || busy) return
    ran.current = auto
    start({ action: 'run' })
  }, [auto, canExec, busy, start])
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
  const table = useResultPage(
    shown,
    JSON.stringify([run?.id, shown === items]),
    !hex ? focused : undefined,
  )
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
  const locked = (item: PrecheckItem) => item.status === 'failed' && !item.waivable
  const waivable = (item: PrecheckItem) =>
    canExec &&
    !!run &&
    !otherProject &&
    item.runId === run.id &&
    !!item.id &&
    !precheck.error &&
    item.status === 'failed' &&
    item.waivable
  // 原记录被其他人重查或豁免时，旧弹窗不能沿用到新记录。
  const waiveItem =
    requested &&
    items.find((it) => it.id === requested.id && it.runId === requested.runId && waivable(it))
  return (
    <div className="flex flex-col gap-4" role="region" aria-label={label} aria-busy={busy}>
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
        hint={
          run &&
          !precheck.error && (
            <>
              {D.precheck.lastRun} <Time value={run.createdAt} />
              {otherProject && msg.common.titleSep + D.precheck.otherProject}
            </>
          )
        }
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
              { label: msg.status.precheck.failed, count: run.failedCount, tone: 'error' as const },
              {
                label: msg.status.precheck.warning,
                count: run.warningCount,
                tone: 'warning' as const,
              },
              {
                label: msg.status.precheck.passed,
                count: run.passedCount,
                tone: 'success' as const,
              },
              { label: D.precheck.waived, count: run.waivedCount, tone: 'neutral' as const },
            ].filter((part) => part.count > 0)}
            extra={
              // 先选看哪些，再选表格或蜂窝
              <>
                {partial && !hex && (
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
                <ViewSwitch hex={hex} onChange={setHex} />
              </>
            }
          />
          {blocked && run.gateSatisfied && (
            <StatusDot tone="warning">{D.precheck.historyOnly}</StatusDot>
          )}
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
      ) : !run && pending ? (
        <div className="flex flex-col gap-3">
          <Hint>{D.precheck.running}</Hint>
          <Loading rows={2} />
        </div>
      ) : !run ? (
        <EmptyState
          title={D.precheck.noRun}
          description={canExec ? D.precheck.noRunDesc : undefined}
        />
      ) : hex ? (
        <CheckGrid
          items={items}
          hidden={hidden}
          onHidden={setHidden}
          ariaLabel={label}
          onOpen={({ id }) => {
            if (!shown.some((it) => it.id === id)) setEverything(true)
            focus(id)
            setHex(false)
          }}
        />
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
              width: items.some((r) => fix(r)) ? 124 : 72,
              render: (_, r) => {
                const where = fix(r)
                return (
                  <RowActions
                    actions={[
                      where && { key: 'fix', ...where },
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
                )
              },
            },
          ]}
          {...table}
          query={precheck}
          ariaLabel={label}
          variant="inset"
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
