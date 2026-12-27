// 部署堆栈列表（页面设计「部署堆栈」，列表模式）：应用堆栈与运行组堆栈在一张表里，按“类型”筛选（D51）；支持终止、重试失败步骤与再次部署。
import { useLayoutEffect, useMemo, useRef } from 'react'
import { useNavigate } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { statusOptions } from '@/lib/status'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useCursorPager, useDisplayedPage, useListState } from '@/lib/list'
import { canRetryRun, isRunning } from '@/lib/executions/state'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { appsKeys, executeStackAction, useRunGroups, useStacks, type DeployStack } from '../api'
import { BindingSummary } from '../versions/Bindings'
import { deployHref } from '../versions/requests'
import L from '../versions/messages.json'
import {
  Button,
  type Column,
  DataTable,
  NameLink,
  Person,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const S = msg.apps.stacks
const stackStatuses = statusOptions('execution', [
  'pending',
  'running',
  'succeeded',
  'succeeded_with_warnings',
  'failed',
  'unconfirmed',
  'manual_intervention',
  'skipped',
  'cancelled',
])

export function StacksPage() {
  const env = useRequiredEnvId()
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const canExec = !perms.error && perms.has('deploy.stack:execute')
  const list = useListState({ filterKeys: ['kind', 'status'] })

  const search = list.q.trim()
  const { kind, status } = list.filters
  const stacks = useStacks(env, {
    q: search,
    kind,
    status,
    before: list.before,
    pageSize: list.pageSize,
  })
  const canRead = !perms.error && perms.has('deploy.template:read')
  const scope = JSON.stringify([
    env,
    envObj?.appId,
    canExec,
    canRead,
    kind,
    status,
    search,
    list.pageSize,
  ])
  const current = stacks.isFetching || stacks.error ? undefined : stacks.data
  const page = useDisplayedPage(scope, current, stacks.isFetching && !stacks.error)
  const rows = page?.items ?? []
  const nextCursor = current?.nextCursor
  const pager = useCursorPager(list, nextCursor)
  const stale = !current
  const runGroups = useRunGroups(env, canRead && rows.some((x) => !!x.runGroupId))
  const rgNameMap = useMemo(
    () => new Map((runGroups.data ?? []).map((g) => [g.id, g.name])),
    [runGroups.data],
  )

  const pending = useRef<{ row: DeployStack; controller: AbortController } | null>(null)
  // 翻页、撤权或执行记录变化时，不允许旧对话框继续提交。
  useLayoutEffect(
    () => () => {
      pending.current?.controller.abort()
      pending.current = null
    },
    [scope, list.before, prod.confirmEnvironment, prod.isProd],
  )
  useLayoutEffect(() => {
    const active = pending.current
    if (!active) return
    const fresh = stacks.data?.items.find((row) => row.id === active.row.id)
    if (
      stacks.error ||
      !fresh ||
      fresh.executionRunId !== active.row.executionRunId ||
      fresh.name !== active.row.name ||
      fresh.status !== active.row.status ||
      canRetryRun(fresh.status, fresh.run?.steps) !==
        canRetryRun(active.row.status, active.row.run?.steps)
    ) {
      active.controller.abort()
      pending.current = null
    }
  }, [stacks.data, stacks.error])
  async function confirmAction(row: DeployStack, options: Parameters<typeof confirm>[0]) {
    pending.current?.controller.abort()
    const controller = new AbortController()
    pending.current = { row, controller }
    try {
      await confirm({ ...options, signal: controller.signal })
    } finally {
      if (pending.current?.controller === controller) pending.current = null
    }
  }

  const act = useAction(
    ({
      id,
      action,
      confirmEnvironment,
    }: {
      id: string
      action: 'cancel' | 'retry' | 'resume'
      confirmEnvironment?: string
    }) => executeStackAction(env, id, action, { confirmEnvironment }),
    {
      invalidate: (_, { id }) => [
        appsKeys.stacks(env),
        appsKeys.stack(env, id),
        appsKeys.stackLogs(env, id),
      ],
    },
  )

  // 历史失败/取消且无 templateVersion 的行直显“选择版本后部署”与“重试失败步骤”（约 219px）；按权限收窄或隐藏操作列，1280 默认列宽 884px 无横向溢出（DESIGN.md「表格」）
  const opsColumn: Column<DeployStack> = {
    key: 'ops',
    title: S.cols.actions,
    width: canRead ? 244 : 132,
    render: (_, r) => (
      <RowActions
        max={r.status === 'succeeded_with_warnings' && !r.templateVersion ? 1 : 2}
        actions={[
          canExec && canRead && r.templateId && r.templateVersion
            ? {
                key: 'again',
                disabled: stale,
                disabledReason: msg.common.loading,
                label: S.deployAgain,
                onClick: () =>
                  navigate(deployHref(env, r.templateId ?? '', r.templateVersion ?? '')),
              }
            : false,
          canExec && canRead && r.templateId && !r.templateVersion
            ? {
                key: 'choose',
                disabled: stale,
                disabledReason: msg.common.loading,
                label: L.chooseNew,
                onClick: () =>
                  navigate(
                    envHref(
                      env,
                      'apps/stacks/new?templateId=' + enc(r.templateId ?? '') + '&chooseVersion=1',
                    ),
                  ),
              }
            : false,
          canExec && canRetryRun(r.status, r.run?.steps)
            ? {
                key: 'retry',
                disabled: stale || act.isPending,
                disabledReason: act.isPending ? S.submitting : msg.common.loading,
                label: r.status === 'succeeded_with_warnings' ? S.retryWarned : S.retry,
                onClick: () => {
                  if (prod.isProd) {
                    void confirmAction(r, {
                      title: S.prodRetryTitle(r.name),
                      content: S.prodRetryBody,
                      okText: r.status === 'succeeded_with_warnings' ? S.retryWarned : S.retry,
                      ...prod.confirmProps,
                      onOk: () =>
                        act.mutateAsync({
                          id: r.id,
                          action: 'retry',
                          confirmEnvironment: prod.confirmEnvironment,
                        }),
                    })
                    return
                  }
                  act.mutate({ id: r.id, action: 'retry' })
                },
              }
            : false,
          canExec && isRunning(r.status)
            ? {
                key: 'cancel',
                disabled: stale || act.isPending,
                disabledReason: act.isPending ? S.submitting : msg.common.loading,
                label: S.cancel,
                danger: true,
                onClick: () =>
                  void confirmAction(r, {
                    title: S.cancelTitle(r.name),
                    content: S.cancelBody,
                    okText: S.cancel,
                    danger: true,
                    onOk: () => act.mutateAsync({ id: r.id, action: 'cancel' }),
                  }),
              }
            : false,
        ]}
      />
    ),
  }

  const cols: Column<DeployStack>[] = [
    {
      key: 'name',
      title: S.cols.name,
      render: (_, r) => (
        <NameLink disabled={stale} to={envHref(env, `apps/stacks/${enc(r.id)}`)}>
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'tpl',
      title: S.cols.template,
      render: (_, r) => (
        <BindingSummary
          env={env}
          stack={r}
          groupName={r.runGroupId ? rgNameMap.get(r.runGroupId) : undefined}
        />
      ),
    },
    {
      key: 'svc',
      title: S.cols.service,
      width: 140,
      defaultHidden: true,
      render: (_, r) => r.serviceName || msg.common.empty,
    },
    {
      key: 'status',
      title: S.cols.status,
      width: 120,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    {
      key: 'by',
      title: S.cols.creator,
      width: 120,
      defaultHidden: true,
      render: (_, r) => <Person name={formatActorName(r.createdBy)} />,
    },
    {
      key: 'at',
      title: S.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    ...(canExec ? [opsColumn] : []),
  ]

  return (
    <DataTable<DeployStack>
      id="apps.stacks"
      columns={cols}
      data={rows}
      rowKey={(r) => r.id}
      query={stacks}
      cursor={
        list.before || page?.nextCursor
          ? {
              ...pager,
              hasPrev: !stale && pager.hasPrev,
              hasNext: !stale && pager.hasNext,
            }
          : undefined
      }
      empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
      toolbar={{
        // 类型代替原来的两个页签，要常驻工具栏：搜索框收窄到 220，1280 宽下两个筛选都不进“更多筛选”
        search: { value: list.q, onChange: list.setQ, placeholder: S.search, width: 220 },
        filters: [
          {
            key: 'kind',
            label: S.kind,
            value: list.filters.kind,
            onChange: (v) => list.setFilter('kind', v),
            options: Object.entries(S.kinds).map(([value, label]) => ({ value, label })),
          },
          {
            key: 'status',
            label: S.cols.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter('status', v),
            options: stackStatuses,
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: stacks.dataUpdatedAt,
        onRefresh: () => void stacks.refetch(),
        refreshing: stacks.isFetching,
        actions: canExec ? (
          <Button onClick={() => navigate(envHref(env, 'apps/stacks/new'))}>
            <Plus />
            {S.create}
          </Button>
        ) : undefined,
      }}
    />
  )
}
