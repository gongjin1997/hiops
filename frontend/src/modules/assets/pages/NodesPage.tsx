// 执行节点（页面设计「执行节点」，列表模式）：本环境的 hiops-agent 节点，表格和蜂窝两种视图。
// 巡检从工具栏进入，是单独的页面，不分页签（D54）。
import { useMemo, useState } from 'react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Digits,
  EmptyState,
  NameLink,
  Panel,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { useNavigate } from '@/lib/router'
import { statusOptions } from '@/lib/status'
import { type AgentNode, agentStatus, useAgentNodes } from '../api'
import { NodeHexView } from '../nodes/NodeHexView'
import { useAgentActions } from '../nodes/useAgentActions'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { useAssetView } from '../sections/useAssetView'

const N = msg.assets.nodes
const A = N.agents
/** 节点少的时候一张表就看完了，不给蜂窝视图 */
const HEX_FROM = 20

export function NodesPage() {
  const env = useRequiredEnvId()
  return <NodeList key={env} env={env} />
}

function NodeList({ env }: { env: string }) {
  const navigate = useNavigate()
  const can = usePermissions(env)
  const list = useListState({ filterKeys: ['status'] })
  const nodes = useAgentNodes(env)
  const actions = useAgentActions(env)
  const [enroll, setEnroll] = useState(false)

  const { hex, tools } = useAssetView(!nodes.isError && (nodes.data?.length ?? 0) >= HEX_FROM)
  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    const { status } = list.filters
    return nodes.data?.filter(
      (n) =>
        (!status || agentStatus(n) === status) &&
        (!q || n.name.toLowerCase().includes(q) || n.address.includes(q)),
    )
  }, [nodes.data, list.q, list.filters])
  const href = (id: string) => envHref(env, `assets/nodes/agents/${enc(id)}`)

  const columns: Column<AgentNode>[] = [
    {
      key: 'name',
      sort: 'name',
      title: A.cols.name,
      ellipsis: true,
      render: (_, r) => <NameLink to={href(r.id)}>{r.name}</NameLink>,
    },
    {
      key: 'addr',
      sort: 'address',
      title: A.cols.address,
      width: 136,
      render: (_, r) => <Digits>{r.address}</Digits>,
    },
    {
      key: 'st',
      title: A.cols.status,
      width: 104,
      render: (_, r) => <Status domain="agent" value={agentStatus(r)} />,
    },
    {
      key: 'version',
      title: A.cols.version,
      width: 112,
      showFrom: 980,
      ellipsis: true,
      render: (_, r) => (r.agentVersion ? <Digits>{r.agentVersion}</Digits> : msg.common.empty),
    },
    {
      key: 'seen',
      sort: '-lastSeen',
      title: A.cols.seen,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastSeen} />,
    },
  ]
  if (actions.canWrite)
    columns.push({
      key: 'ops',
      title: A.cols.actions,
      width: 176,
      render: (_, r) => (
        <RowActions
          actions={[
            !r.disabledAt && {
              key: 'maintain',
              label: N.detail.sections.maintenance,
              to: `${href(r.id)}/maintenance`,
            },
            ...actions.of(r),
          ]}
        />
      ),
    })

  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: A.search },
    filters: [
      {
        key: 'status',
        label: A.status,
        value: list.filters.status,
        onChange: (v) => list.setFilter('status', v),
        options: statusOptions('agent', ['online', 'offline', 'registered', 'disabled']),
      },
    ],
    filtered: list.filtered,
    onReset: list.reset,
    updatedAt: nodes.dataUpdatedAt || undefined,
    onRefresh: () => void nodes.refetch(),
    refreshing: nodes.isFetching,
    tools,
    actions: can.has('node.inspect:execute') && (
      <Button variant="outline" onClick={() => navigate(envHref(env, 'assets/nodes/inspection'))}>
        {N.inspection.title}
      </Button>
    ),
    create: actions.canWrite && {
      label: msg.assets.hosts.enroll,
      onClick: () => setEnroll(true),
    },
  }

  return (
    <>
      {hex ? (
        <Panel padding="none">
          <Toolbar {...toolbar} />
          {rows?.length ? (
            <NodeHexView nodes={rows} onOpen={(id) => navigate(href(id))} />
          ) : (
            <EmptyState title={A.noMatch} />
          )}
        </Panel>
      ) : (
        <DataTable<AgentNode>
          id="assets.agents"
          toolbar={toolbar}
          rowKey={(r) => r.id}
          columns={columns}
          {...localPage(list, rows, {
            name: (r) => r.name,
            address: (r) => r.address,
            lastSeen: (r) => r.lastSeen,
          })}
          query={nodes}
          empty={{ title: A.empty, description: A.emptyDesc }}
          noMatch={list.filtered && { title: A.noMatch, onClear: list.reset }}
        />
      )}
      <EnrollDrawer env={env} open={enroll} onClose={() => setEnroll(false)} />
      {actions.dialog}
    </>
  )
}
