// 组合模板（页面设计「组合模板」，列表模式，D125）：把几个部署模板的指定版本编在一起，作为一次组合执行启动。
// 组合模板有版本：详情看各个版本，编辑覆盖当前版本或另存为新版本，启动时可以选历史版本。
import { useSectionPanel } from '@/lib/env/useSectionPanel'
import type { RunGroupSummary } from '@/api/schema'
import { useState } from 'react'

import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useLastPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { appsKeys, usePagedRunGroups } from '../api'
import { GroupDetail } from '../runGroups/GroupDetail'
import { GroupEditor } from '../runGroups/GroupEditor'
import { useNavigate } from '@/lib/router'
import { deployHref } from '../versions/requests'
import { deleteRunGroup, useGroupRecord } from '../runGroups/requests'
import {
  type Column,
  DataTable,
  Digits,
  ErrorState,
  FormDrawer,
  Loading,
  NameLink,
  RowActions,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const T = msg.apps.templates

type Selected = { kind: 'detail' | 'edit'; group: RunGroupSummary }

export function RunGroupsPage() {
  const env = useRequiredEnvId()
  return <RunGroups key={env} env={env} />
}

function RunGroups({ env }: { env: string }) {
  const panelHeader = useSectionPanel(env, 'apps.templates', 'groups')
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const canWrite = perms.has('deploy.template:write')
  const canExec = perms.has('deploy.stack:execute')
  const list = useListState()
  const { q, page, pageSize } = list
  const query = usePagedRunGroups(env, {
    page,
    pageSize,
    q: q || undefined,
    sort: list.sort || undefined,
  })
  useLastPage(list, query.data?.total)
  const [open, setOpen] = useState<Selected | { kind: 'new' }>()
  const close = () => setOpen(undefined)

  const remove = useAction((g: RunGroupSummary) => deleteRunGroup(env, g.id, g.revision), {
    errorToast: false,
    invalidate: [appsKeys.runGroups(env)],
    success: T.groupDeleted,
  })

  const columns: Column<RunGroupSummary>[] = [
    {
      key: 'name',
      sort: 'name',
      title: T.groupCols.name,
      render: (_, group) => (
        <NameLink onClick={() => setOpen({ kind: 'detail', group })}>{group.name}</NameLink>
      ),
    },
    {
      key: 'ver',
      title: T.groupCols.version,
      width: 96,
      render: (_, r) => <Digits>{r.version}</Digits>,
    },
    {
      key: 'cnt',
      title: T.groupCols.members,
      width: 84,
      align: 'right',
      render: (_, r) => r.memberCount,
    },
    {
      key: 'desc',
      optional: true,
      title: T.groupCols.description,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'upd',
      sort: '-updatedAt',
      title: T.groupCols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canExec || canWrite)
    columns.push({
      key: 'ops',
      title: T.groupCols.actions,
      width: canExec && canWrite ? 192 : canWrite ? 136 : 104,
      render: (_, group) => (
        <RowActions
          actions={[
            canExec && {
              key: 'exec',
              label: T.deploy,
              onClick: () => navigate(deployHref(env, { ...group, kind: 'group' })),
            },
            canWrite && {
              key: 'edit',
              label: T.edit,
              onClick: () => setOpen({ kind: 'edit', group }),
            },
            canWrite && {
              key: 'delete',
              label: T.deleteGroup,
              danger: true,
              onClick: () =>
                void confirm({
                  title: T.deleteGroupTitle(group.name),
                  content: T.deleteGroupBody,
                  okText: T.deleteGroup,
                  danger: true,
                  typeToConfirm: prod.isProd ? group.name : undefined,
                  onOk: () => remove.mutateAsync(group),
                }),
            },
          ]}
        />
      ),
    })

  return (
    <>
      <DataTable<RunGroupSummary>
        id="apps.runGroups"
        panel={panelHeader}
        toolbar={{
          search: { value: q, onChange: list.setQ, placeholder: T.searchGroup },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          create: canWrite && { label: T.addGroup, onClick: () => setOpen({ kind: 'new' }) },
        }}
        columns={columns}
        data={query.data?.items}
        rowKey={(r) => r.id}
        query={query}
        page={page}
        pageSize={pageSize}
        total={query.data?.total}
        onPageChange={list.setPage}
        sort={list.sorting}
        noMatch={list.filtered && { title: T.groupNoMatch, onClear: list.reset }}
        empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
      />
      {open?.kind === 'new' ? (
        <GroupEditor env={env} onClose={close} />
      ) : (
        open && <GroupPanel env={env} selected={open} onClose={close} />
      )}
    </>
  )
}

function GroupPanel({
  env,
  selected,
  onClose,
}: {
  env: string
  selected: Selected
  onClose: () => void
}) {
  const detail = useGroupRecord(env, selected.group.id)
  const group = detail.data
  if (group && !detail.error) {
    if (selected.kind === 'edit') return <GroupEditor env={env} group={group} onClose={onClose} />
  }
  return (
    <FormDrawer
      open
      title={group?.name ?? selected.group.name}
      readOnly
      size={720}
      onClose={onClose}
      onSubmit={onClose}
    >
      {detail.error ? (
        <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
      ) : group ? (
        <GroupDetail env={env} group={group} />
      ) : (
        <Loading />
      )}
    </FormDrawer>
  )
}
