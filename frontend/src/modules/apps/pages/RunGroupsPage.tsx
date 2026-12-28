// 运行分组（页面设计「运行分组」，列表模式，D51）：把几个部署模板的指定版本编在一起，作为一次组合执行启动。
// 运行组有版本：详情看各个版本，编辑覆盖当前版本或另存为新版本，启动时可以选历史版本。
import { useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useLastPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { appsKeys, usePagedRunGroups, type RunGroup } from '../api'
import { GroupDetail } from '../runGroups/GroupDetail'
import { GroupEditor } from '../runGroups/GroupEditor'
import { GroupStart } from '../runGroups/GroupStart'
import { deleteRunGroup } from '../runGroups/requests'
import {
  Button,
  type Column,
  DataTable,
  FormDrawer,
  Mono,
  NameLink,
  RowActions,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const T = msg.apps.templates

type Open = { kind: 'detail' | 'edit' | 'start'; group: RunGroup } | { kind: 'new' }

export function RunGroupsPage() {
  const env = useRequiredEnvId()
  return <RunGroups key={env} env={env} />
}

function RunGroups({ env }: { env: string }) {
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const canWrite = perms.has('deploy.template:write')
  const canExec = perms.has('deploy.stack:execute')
  const list = useListState()
  const { q, page, pageSize } = list
  const query = usePagedRunGroups(env, { page, pageSize, q: q || undefined })
  useLastPage(list, query.data?.total)
  const [open, setOpen] = useState<Open>()
  const close = () => setOpen(undefined)

  const remove = useAction((g: RunGroup) => deleteRunGroup(env, g.id, g.revision), {
    errorToast: false,
    invalidate: [appsKeys.runGroups(env)],
    success: T.groupDeleted,
  })

  const columns: Column<RunGroup>[] = [
    {
      key: 'name',
      title: T.groupCols.name,
      render: (_, group) => (
        <NameLink onClick={() => setOpen({ kind: 'detail', group })}>{group.name}</NameLink>
      ),
    },
    {
      key: 'ver',
      title: T.groupCols.version,
      width: 96,
      render: (_, r) => <Mono>{r.version}</Mono>,
    },
    {
      key: 'cnt',
      title: T.groupCols.members,
      width: 84,
      align: 'right',
      render: (_, r) => r.members.length,
    },
    {
      key: 'desc',
      title: T.groupCols.description,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'upd',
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
              label: T.execute,
              onClick: () => setOpen({ kind: 'start', group }),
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
      <DataTable<RunGroup>
        id="apps.runGroups"
        toolbar={{
          search: { value: q, onChange: list.setQ, placeholder: T.searchGroup },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite && (
            <Button onClick={() => setOpen({ kind: 'new' })}>
              <Plus />
              {T.addGroup}
            </Button>
          ),
        }}
        columns={columns}
        data={query.data?.items}
        rowKey={(r) => r.id}
        query={query}
        page={page}
        pageSize={pageSize}
        total={query.data?.total}
        onPageChange={list.setPage}
        noMatch={list.filtered && { title: T.groupNoMatch, onClear: list.reset }}
        empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
      />
      {open?.kind === 'detail' && (
        <FormDrawer
          open
          title={open.group.name}
          readOnly
          size={720}
          onClose={close}
          onSubmit={close}
        >
          <GroupDetail env={env} group={open.group} />
        </FormDrawer>
      )}
      {open?.kind === 'new' && <GroupEditor env={env} onClose={close} />}
      {open?.kind === 'edit' && <GroupEditor env={env} group={open.group} onClose={close} />}
      {open?.kind === 'start' && <GroupStart env={env} group={open.group} onClose={close} />}
    </>
  )
}
