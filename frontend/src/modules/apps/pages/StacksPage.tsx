// 部署堆栈列表（页面设计「部署堆栈」，列表模式）：应用堆栈与运行组堆栈在一张表里，按“类型”筛选（D51）；支持终止、重试失败步骤与再次部署。
import type { StackRecord } from '@/api/schema'
import { useNavigate } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useCursorPager, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { appsKeys, executeStackAction, useStacks } from '../api'
import { BindingSummary } from '../versions/Bindings'
import { deployHref } from '../versions/requests'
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

  const stacks = useStacks(env, {
    q: list.q || undefined,
    ...list.filters,
    before: list.before || undefined,
  })
  const pager = useCursorPager(list, stacks.data?.nextCursor)
  const canRead = perms.has('deploy.template:read')

  const act = useAction(
    ({
      id,
      action,
      confirmEnvironment,
    }: {
      id: string
      action: 'cancel' | 'retry'
      confirmEnvironment?: string
    }) => executeStackAction(env, id, action, { confirmEnvironment }),
    {
      invalidate: [appsKeys.stacks(env)],
    },
  )

  const opsColumn: Column<StackRecord> = {
    key: 'ops',
    title: S.cols.actions,
    width: canRead ? 244 : 132,
    render: (_, r) => (
      <RowActions
        max={2}
        actions={[
          canExec && canRead && r.templateId && r.templateVersion
            ? {
                key: 'again',
                label: S.deployAgain,
                onClick: () =>
                  navigate(deployHref(env, r.templateId ?? '', r.templateVersion ?? '')),
              }
            : false,
          canExec &&
          (r.status === 'failed' ||
            r.status === 'cancelled' ||
            r.status === 'succeeded_with_warnings')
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
                  void act.mutateAsync({ id: r.id, action: 'retry' })
                },
              }
            : false,
          canExec && (r.status === 'running' || r.status === 'pending')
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

  const cols: Column<StackRecord>[] = [
    {
      key: 'name',
      title: S.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `apps/stacks/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    {
      key: 'tpl',
      title: S.cols.template,
      render: (_, r) => <BindingSummary env={env} stack={r} />,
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
    <DataTable<StackRecord>
      id="apps.stacks"
      columns={cols}
      data={stacks.data?.items}
      rowKey={(r) => r.id}
      query={stacks}
      cursor={pager}
      noMatch={list.filtered && { title: S.noMatch, onClear: list.reset }}
      empty={{ title: S.empty, description: S.emptyDesc }}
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
