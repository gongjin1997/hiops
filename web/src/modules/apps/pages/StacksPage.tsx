// 部署堆栈列表（页面设计「部署堆栈」，列表模式）：应用堆栈与运行组堆栈在一张表里，按“类型”筛选（D51）；支持终止、重试失败步骤与再次部署。
import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useListState } from '@/lib/list'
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
const ST = msg.apps.status

export function StacksPage() {
  const env = useRequiredEnvId()
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const canExec = perms.has('deploy.stack:execute')
  const list = useListState({ filterKeys: ['kind', 'status'] })

  // P-16：搜索和类型交给服务端，覆盖全部堆栈；游标翻到更早的一页
  const [cursors, setCursors] = useState<string[]>([])
  const before = cursors[cursors.length - 1]
  const search = list.q.trim()
  const stacks = useStacks(env, { q: search, kind: list.filters.kind, before })
  useEffect(() => setCursors([]), [search, list.filters.kind, env])
  const canRead = !perms.error && perms.has('deploy.template:read')
  const allStacks = useMemo(() => stacks.data?.items ?? [], [stacks.data])
  const nextCursor = stacks.data?.nextCursor
  const runGroups = useRunGroups(env, canRead && allStacks.some((x) => !!x.runGroupId))
  const rgNameMap = useMemo(
    () => new Map((runGroups.data ?? []).map((g) => [g.id, g.name])),
    [runGroups.data],
  )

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

  // 状态由内核运行算出，只能在本页过滤
  const rows = useMemo(
    () => allStacks.filter((r) => !list.filters.status || r.status === list.filters.status),
    [allStacks, list.filters.status],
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
                label: S.deployAgain,
                onClick: () =>
                  navigate(deployHref(env, r.templateId ?? '', r.templateVersion ?? '')),
              }
            : false,
          canExec && canRead && r.templateId && !r.templateVersion
            ? {
                key: 'choose',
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
                label: r.status === 'succeeded_with_warnings' ? S.retryWarned : S.retry,
                onClick: () => {
                  if (prod.isProd) {
                    void confirm({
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
                label: S.cancel,
                danger: true,
                onClick: () =>
                  void confirm({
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
      render: (_, r) => <NameLink to={envHref(env, `apps/stacks/${enc(r.id)}`)}>{r.name}</NameLink>,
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
        cursors.length > 0 || nextCursor
          ? {
              hasPrev: cursors.length > 0 && !stacks.isFetching,
              hasNext: !!nextCursor && !stacks.isFetching,
              onPrev: () => setCursors((c) => c.slice(0, -1)),
              onNext: () => nextCursor && setCursors((c) => [...c, nextCursor]),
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
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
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
