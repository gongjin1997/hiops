// 动态分组（页面设计「动态分组」，列表模式）：按条件圈定主机，成员每次现算。
import { useMemo, useState } from 'react'
import type { HostTarget } from '@/api/schema'
import { useGroupMembers } from '@/lib/query/hosts'
import { AgentState } from '@/domain/HostPicker/AgentState'
import {
  DefinitionPage,
  type DefinitionScope,
  useDefinitionEditor,
  useDefinitionPlaces,
} from '../definitions/DefinitionPage'
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  Drawer,
  KindIcon,
  KindTag,
  Mono,
  NameLink,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { envHref } from '@/lib/env'
import { localPage, useListState } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { assetKeys, deleteDynamicGroup, type DynamicGroup, useDynamicGroups } from '../api'
import { conditionChoices, conditionKind, conditionText } from '../definitions/conditions'
import { GroupEditor } from '../definitions/GroupEditor'

const G = msg.assets.groups

export function GroupsPage() {
  return <DefinitionPage permission="cmdb.group:write" page={Groups} />
}

function Groups(scope: DefinitionScope) {
  const { env } = scope
  const list = useListState()
  const [viewing, setViewing] = useState<DynamicGroup>()
  const query = useDynamicGroups(env)
  const { master, topology } = useDefinitionPlaces(scope)
  const choices = useMemo(() => conditionChoices(master, topology), [master, topology])

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    return query.data?.filter(
      (r) =>
        !k ||
        r.name.toLowerCase().includes(k) ||
        r.conditions.some((c) => conditionText(c, choices).toLowerCase().includes(k)),
    )
  }, [query.data, list.q, choices])

  const { actions, create, editor } = useDefinitionEditor<DynamicGroup>(scope, {
    labels: G,
    remove: deleteDynamicGroup,
    invalidate: assetKeys.groups(env),
  })

  const columns: Column<DynamicGroup>[] = [
    {
      key: 'name',
      sort: 'name',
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
      sort: '-hostCount',
      title: G.cols.matched,
      width: 104,
      align: 'right',
      render: (_, r) => G.matched(r.hostCount),
    },
    {
      key: 'description',
      optional: true,
      title: G.cols.description,
      showFrom: 1180,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'updated',
      sort: '-updatedAt',
      title: msg.assets.processes.cols.updated,
      width: TIME_WIDTH,
      showFrom: 1000,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (actions) columns.push(actions)

  return (
    <>
      <DataTable<DynamicGroup>
        id="assets.groups"
        columns={columns}
        {...localPage(
          list,
          rows,
          {
            name: (r) => r.name,
            hostCount: (r) => r.hostCount,
            updatedAt: (r) => r.updatedAt,
          },
          'name',
        )}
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
          create,
        }}
      />
      {editor && <GroupEditor {...editor} choices={choices} />}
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
  const C = msg.assets.hosts.cols
  return (
    <Drawer open size={720} title={G.hostsTitle(group.name)} onClose={onClose}>
      <DataTable<HostTarget>
        variant="inset"
        noFoot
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
          {
            key: 'access',
            phone: 'corner',
            title: C.access,
            width: 128,
            render: (_, r) => <AgentState host={r} />,
          },
        ]}
        data={hosts.data}
        query={hosts}
        empty={{ title: G.previewEmpty }}
      />
    </Drawer>
  )
}
