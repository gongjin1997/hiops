// 环境管理列表（页面设计「环境管理」，列表模式）：环境名称、类型、我的角色、参数来源、运行情况（P6-15）、说明、操作（编辑、成员、详情，更多：设为默认环境、删除）。
// 删除（P6-15）要输入环境名称确认；后端只标记删除，安装时创建的环境不能删，还有执行没结束时返回 409，错误留在确认框里。
import { useEffect, useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate, useSearchParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { ENV_CLASS_TONE, envKeys, normalizeEnvClass, selectSessionEnvironment } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { formatDuration } from '@/lib/format'
import { labelOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  usePlatformBusinessMetrics,
  useSystemEnvironments,
  type EnvQueueBreakdown,
  type SystemEnvironment,
} from '../api'
import { EnvEditDrawer } from '../sections/EnvEditDrawer'
import { normalizeEnvRole } from '../util'
import {
  Button,
  type Column,
  DataTable,
  Hint,
  NameLink,
  RowActions,
  StatusTag,
  Tag,
  useConfirm,
} from '@/kit'

const E = msg.admin.env
const C = msg.admin.common

/** 一个环境的运行情况：没有排队和要处理的就写“空闲”；有待推进的写出最长已等多久；要人处理的用警告色和错误色标签单列。 */
function EnvLoad({ load }: { load?: EnvQueueBreakdown }) {
  const n = (v?: number) => v ?? 0
  const pending = n(load?.pendingExecutions)
  const running = n(load?.runningExecutions)
  const wait = n(load?.maxPendingWaitSeconds)
  const flags = [
    n(load?.unconfirmedCount) > 0 && (
      <StatusTag key="u" tone="warning">
        {E.load.unconfirmed(n(load?.unconfirmedCount))}
      </StatusTag>
    ),
    n(load?.manualInterventionCount) > 0 && (
      <StatusTag key="m" tone="error">
        {E.load.manual(n(load?.manualInterventionCount))}
      </StatusTag>
    ),
    n(load?.failedPrecheckCount) > 0 && (
      <StatusTag key="p" tone="error">
        {E.load.precheck(n(load?.failedPrecheckCount))}
      </StatusTag>
    ),
  ].filter(Boolean)
  if (!pending && !running && !flags.length) return <Hint>{E.load.idle}</Hint>
  return (
    <div className="flex flex-wrap items-center gap-1">
      {pending || running ? <span>{E.load.queue(pending, running)}</span> : null}
      {pending > 0 && wait > 0 ? <Hint>{E.load.maxWait(formatDuration(wait))}</Hint> : null}
      {flags}
    </div>
  )
}

export function EnvironmentsPage() {
  const navigate = useNavigate()
  const perms = usePermissions(undefined)
  const canWrite = perms.has('system.environment:write')
  const canReadLoad = perms.has('system.environment:read')
  const metrics = usePlatformBusinessMetrics(canReadLoad)
  const loads = useMemo(
    () => new Map((metrics.data?.environmentQueueBreakdown ?? []).map((b) => [b.envId ?? '', b])),
    [metrics.data],
  )
  const list = useListState({ filterKeys: ['class'] })
  const envs = useSystemEnvironments()
  const [drawer, setDrawer] = useState<{ open: boolean; editing: SystemEnvironment | null }>({
    open: false,
    editing: null,
  })
  // 从环境切换面板的“新建环境”进来（?create=1）：直接打开新建抽屉
  const [sp, setSp] = useSearchParams()
  const wantCreate = sp.get('create') === '1'
  useEffect(() => {
    if (!wantCreate) return
    if (canWrite) setDrawer({ open: true, editing: null })
    setSp(
      (p) => {
        p.delete('create')
        return p
      },
      { replace: true },
    )
  }, [wantCreate, canWrite, setSp])

  const setDefault = useAction((env: SystemEnvironment) => selectSessionEnvironment(env.id), {
    invalidate: [adminKeys.envs, envKeys.list],
    success: (_, env) => E.defaultSwitched(env.name),
  })
  const confirm = useConfirm()
  const remove = useAction((env: SystemEnvironment) => adminApi.deleteEnvironment(env), {
    invalidate: [adminKeys.envs, envKeys.list],
    success: (_, env) => E.deleted(env.name),
    errorToast: false,
  })
  const askDelete = (r: SystemEnvironment) =>
    void confirm({
      title: E.deleteTitle(r.name),
      content: E.deleteBody,
      okText: E.deleteOk,
      danger: true,
      typeToConfirm: r.name,
      typeKind: 'environment',
      productionLabel:
        normalizeEnvClass(r.class) === 'production'
          ? msg.common.productionTarget(r.name)
          : undefined,
      onOk: () => remove.mutateAsync(r),
    })

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase()
    const cls = list.filters.class
    return (envs.data ?? []).filter((it) => {
      if (cls && it.class !== cls) return false
      if (!kw) return true
      return it.name.toLowerCase().includes(kw) || it.description.toLowerCase().includes(kw)
    })
  }, [envs.data, list.q, list.filters.class])

  const columns: Column<SystemEnvironment>[] = [
    {
      key: 'name',
      title: E.cols.name,
      render: (_, r) => (
        <div className="flex flex-wrap items-center gap-2">
          <NameLink to={`/console/admin/environments/${enc(r.id)}/basic`}>{r.name}</NameLink>
          {r.selected && <Tag>{E.currentDefault}</Tag>}
          {r.maintenanceReadOnly && <StatusTag tone="warning">{E.maintenance.on}</StatusTag>}
        </div>
      ),
    },
    {
      key: 'class',
      title: E.cols.class,
      width: 112,
      render: (_, r) => {
        const cls = normalizeEnvClass(r.class)
        return (
          <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
            {labelOf(E.classes, cls, 'admin.envClass')}
          </StatusTag>
        )
      },
    },
    {
      key: 'role',
      title: E.cols.myRole,
      width: 108,
      render: (_, r) =>
        r.role ? (
          <Tag hue={hueOf('level', normalizeEnvRole(r.role))}>
            {labelOf(C.levels, normalizeEnvRole(r.role), 'admin.envLevel')}
          </Tag>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'params',
      title: E.cols.paramMode,
      width: 148,
      // 加了“运行情况”后 1280 宽放不下（按列宽合计 1152 > 1028），参数来源在详情的基本信息里也有，默认隐藏、列设置里可打开
      showFrom: 1240,
      render: (_, r) => (r.localDeploymentParameters ? E.paramLocal : E.paramTemplate),
    },
    ...(canReadLoad
      ? [
          {
            key: 'load',
            title: E.cols.load,
            width: 200,
            render: (_: unknown, r: SystemEnvironment) =>
              metrics.isSuccess ? <EnvLoad load={loads.get(r.id)} /> : msg.common.empty,
          },
        ]
      : []),
    {
      key: 'desc',
      title: E.cols.description,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'ops',
      title: E.cols.actions,
      width: 224,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && {
              key: 'edit',
              label: C.edit,
              onClick: () => setDrawer({ open: true, editing: r }),
            },
            {
              key: 'members',
              label: E.membersAction,
              onClick: () => navigate(`/console/admin/environments/${enc(r.id)}/members`),
            },
            !r.selected && r.role
              ? { key: 'default', label: E.setDefault, onClick: () => setDefault.mutate(r) }
              : false,
            canWrite && {
              key: 'delete',
              label: E.deleteAction,
              danger: true,
              onClick: () => askDelete(r),
              disabled: !!r.builtin,
              disabledReason: E.builtinNoDelete,
            },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<SystemEnvironment>
        id="admin.environments"
        rowKey={(r) => r.id}
        columns={columns}
        {...localPage(list, rows)}
        query={envs}
        empty={
          list.filtered
            ? {
                title: E.noMatch,
                action: (
                  <Button variant="outline" size="sm" onClick={list.reset}>
                    {msg.common.reset}
                  </Button>
                ),
              }
            : { title: E.emptyTitle, description: E.emptyDesc }
        }
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: E.search },
          filters: [
            {
              key: 'class',
              label: E.classFilter,
              value: list.filters.class,
              onChange: (v) => list.setFilter('class', v),
              options: Object.entries(E.classes).map(([value, label]) => ({ value, label })),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: envs.dataUpdatedAt || undefined,
          onRefresh: () => {
            void envs.refetch()
            if (canReadLoad) void metrics.refetch()
          },
          refreshing: envs.isFetching || metrics.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {E.create}
            </Button>
          ),
        }}
      />
      <EnvEditDrawer
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </>
  )
}
