// 执行节点（页面设计「执行节点」，列表模式）：本环境的 Go Agent 节点，表格和蜂窝两种视图。
// Salt 通道和巡检从工具栏进入，是单独的页面，不分页签（D54）。
import { useMemo, useState } from 'react'
import { Hexagon, List, Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  Mono,
  NameLink,
  Panel,
  RowActions,
  Segmented,
  Status,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
} from '@/kit'
import { useNavigation } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { useNavigate, useSearchParams } from '@/lib/router'
import { statusOptions } from '@/lib/status'
import { canInspect } from '../access'
import { type AgentNode, agentStatus, useAgentNodes } from '../api'
import { NodeHexView } from '../nodes/NodeHexView'
import { useAgentActions } from '../nodes/useAgentActions'
import { EnrollDrawer } from '../sections/EnrollDrawer'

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
  const nav = useNavigation(env)
  const list = useListState({ filterKeys: ['status'] })
  const [params, setParams] = useSearchParams()
  const nodes = useAgentNodes(env)
  const actions = useAgentActions(env)
  const [enroll, setEnroll] = useState(false)

  const all = useMemo(
    () => (nodes.data ?? []).filter((n) => n.projectId === env),
    [env, nodes.data],
  )
  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    const { status } = list.filters
    return all.filter(
      (n) =>
        (!status || agentStatus(n) === status) &&
        (!q || n.name.toLowerCase().includes(q) || n.address.includes(q)),
    )
  }, [all, list.q, list.filters])
  const hex = all.length >= HEX_FROM && params.get('view') === 'hex' && !nodes.error
  const href = (id: string) => envHref(env, `assets/nodes/agents/${enc(id)}`)

  const columns: Column<AgentNode>[] = [
    {
      key: 'name',
      title: A.cols.name,
      ellipsis: true,
      render: (_, r) => <NameLink to={href(r.id)}>{r.name}</NameLink>,
    },
    { key: 'addr', title: A.cols.address, width: 136, render: (_, r) => <Mono>{r.address}</Mono> },
    {
      key: 'target',
      title: A.cols.target,
      width: 112,
      render: (_, r) => r.environment || msg.common.empty,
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
      render: (_, r) => (r.agentVersion ? <Mono>{r.agentVersion}</Mono> : msg.common.empty),
    },
    {
      key: 'seen',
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
    tools: all.length >= HEX_FROM && (
      <Segmented
        size="sm"
        aria-label={msg.assets.hosts.view}
        value={hex ? 'hex' : 'table'}
        onChange={(v) => {
          const next = new URLSearchParams(params)
          if (v === 'hex') next.set('view', v)
          else next.delete('view')
          setParams(next, { replace: true })
        }}
        options={[
          {
            value: 'table',
            icon: <List aria-hidden />,
            label: <span className="sr-only">{msg.assets.hosts.viewTable}</span>,
          },
          {
            value: 'hex',
            icon: <Hexagon aria-hidden />,
            label: <span className="sr-only">{msg.assets.hosts.viewHex}</span>,
          },
        ]}
      />
    ),
    actions: (
      <>
        <Button
          variant="outline"
          onClick={() => navigate(envHref(env, 'assets/nodes/salt/masters'))}
        >
          {N.pages.salt}
        </Button>
        {canInspect(nav.data, env) && (
          <Button
            variant="outline"
            onClick={() => navigate(envHref(env, 'assets/nodes/inspection'))}
          >
            {N.pages.inspection}
          </Button>
        )}
        {actions.canWrite && (
          <Button onClick={() => setEnroll(true)}>
            <Plus aria-hidden />
            {msg.assets.hosts.enroll}
          </Button>
        )}
      </>
    ),
  }
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)))

  return (
    <>
      {hex ? (
        <Panel padding="none">
          <Toolbar {...toolbar} />
          {rows.length ? (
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
          data={rows.slice((page - 1) * list.pageSize, page * list.pageSize)}
          total={rows.length}
          page={page}
          pageSize={list.pageSize}
          onPageChange={list.setPage}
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
