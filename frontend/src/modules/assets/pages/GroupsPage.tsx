// 动态分组（页面设计「动态分组」，列表模式）：按条件圈定主机，成员每次现算。
import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import type { HostTarget } from '@/api/schema'
import { useDynamicGroups, useGroupMembers } from '@/lib/query/hosts'
import { ChannelTags } from '@/domain/HostPicker/ChannelTags'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Drawer,
  KindIcon,
  KindTag,
  Mono,
  NameLink,
  RowActions,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  assetKeys,
  deleteDynamicGroup,
  type DynamicGroup,
  useMasterData,
  useTopology,
} from '../api'
import { conditionChoices, conditionKind, conditionText } from '../definitions/conditions'
import { GroupEditor } from '../definitions/GroupEditor'

const G = msg.assets.groups

export function GroupsPage() {
  const env = useRequiredEnvId()
  const canWrite = usePermissions(env).has('cmdb.model:write')
  // 换环境或失去权限时重新开始，不留下已经打开的表单
  return (
    <ConfirmProvider key={JSON.stringify([env, canWrite])}>
      <Groups env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function Groups({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm()
  const list = useListState()
  const [editing, setEditing] = useState<DynamicGroup | 'new'>()
  const [viewing, setViewing] = useState<DynamicGroup>()
  const query = useDynamicGroups(env)
  const master = useMasterData(env)
  const topology = useTopology(env)
  const choices = useMemo(
    () => conditionChoices(master.data, topology.data),
    [master.data, topology.data],
  )
  const remove = useAction((id: string) => deleteDynamicGroup(env, id), {
    invalidate: [assetKeys.groups(env)],
    success: G.removed,
    errorToast: false,
  })

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    return (query.data ?? []).filter(
      (r) =>
        !k ||
        r.name.toLowerCase().includes(k) ||
        r.conditions.some((c) => conditionText(c, choices).toLowerCase().includes(k)),
    )
  }, [query.data, list.q, choices])

  const columns: Column<DynamicGroup>[] = [
    {
      key: 'name',
      title: G.cols.name,
      width: 200,
      ellipsis: true,
      render: (_, r) => (
        <NameLink icon={<KindIcon kind="group" />} onClick={() => setViewing(r)}>
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'conditions',
      title: G.cols.condition,
      render: (_, r) =>
        r.conditions.length ? (
          <span className="flex flex-wrap gap-1 whitespace-normal py-1">
            {r.conditions.map((c, i) => (
              <KindTag key={i} kind={conditionKind(c.field)} title={conditionText(c, choices)}>
                {conditionText(c, choices)}
              </KindTag>
            ))}
          </span>
        ) : (
          <Tag>{G.conditionAll}</Tag>
        ),
    },
    {
      key: 'matched',
      title: G.cols.matched,
      width: 104,
      align: 'right',
      render: (_, r) => G.matched(r.matchedCount),
    },
    {
      key: 'description',
      title: G.cols.description,
      showFrom: 1180,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'updated',
      title: msg.assets.processes.cols.updated,
      width: TIME_WIDTH,
      showFrom: 1000,
      render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty),
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: G.cols.actions,
      width: 112,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: G.edit, onClick: () => setEditing(r) },
            {
              key: 'remove',
              label: G.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: G.removeTitle(r.name),
                  content: G.removeBody,
                  okText: G.remove,
                  danger: true,
                  onOk: () => remove.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    })

  return (
    <>
      <DataTable<DynamicGroup>
        id="assets.groups"
        columns={columns}
        data={rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        rowKey={(r) => r.id}
        query={query}
        empty={{ title: G.empty, description: G.emptyDesc }}
        noMatch={!!list.q.trim() && { title: G.noMatch, onClear: list.reset }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: G.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite && (
            <Button onClick={() => setEditing('new')}>
              <Plus aria-hidden />
              {G.add}
            </Button>
          ),
        }}
      />
      {canWrite && editing && (
        <GroupEditor
          env={env}
          record={editing === 'new' ? undefined : editing}
          choices={choices}
          onClose={() => setEditing(undefined)}
        />
      )}
      {viewing && <MatchedHosts env={env} group={viewing} onClose={() => setViewing(undefined)} />}
    </>
  )
}

function MatchedHosts({
  env,
  group,
  onClose,
}: {
  env: string
  group: DynamicGroup
  onClose: () => void
}) {
  const hosts = useGroupMembers(env, group.id)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const total = hosts.data?.length ?? 0
  const current = Math.min(page, Math.max(1, Math.ceil(total / pageSize)))
  const C = msg.assets.hosts.cols
  return (
    <Drawer open size={720} title={G.hostsTitle(group.name)} onClose={onClose}>
      <DataTable<HostTarget>
        variant="inset"
        total={total}
        page={current}
        pageSize={pageSize}
        noFoot={total <= 20 && pageSize === 20}
        onPageChange={(p, size) => {
          setPage(p)
          setPageSize(size)
        }}
        rowKey={(r) => r.id}
        columns={[
          {
            key: 'name',
            title: C.name,
            render: (_, r) => (
              <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>
            ),
          },
          { key: 'ip', title: C.ip, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
          {
            key: 'lifecycle',
            title: C.lifecycle,
            width: 104,
            render: (_, r) => <Status domain="hostLifecycle" value={r.lifecycleStatus} />,
          },
          { key: 'ch', title: C.channel, width: 176, render: (_, r) => <ChannelTags host={r} /> },
        ]}
        data={hosts.data?.slice((current - 1) * pageSize, current * pageSize)}
        query={hosts}
        empty={{ title: G.previewEmpty }}
      />
    </Drawer>
  )
}
