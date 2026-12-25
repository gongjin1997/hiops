// 执行通道：这台主机靠什么执行作业和发布，状态怎样，能做什么。
import { type ReactNode, useState } from 'react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Hint,
  KindName,
  Modal,
  Mono,
  NameLink,
  OneTimeSecret,
  RowActions,
  type RowActionDef,
  Status,
  StatusDot,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { useNavigation } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { useNavigate } from '@/lib/router'
import {
  agentStatus,
  assetKeys,
  rotateNode,
  useAgentNodes,
  useSaltBindings,
  type Host,
} from '../../api'
import { EnrollDrawer } from '../../sections/EnrollDrawer'
import { canInspect, hasNodeAccess } from '../../access'

const CH = msg.assets.hostDetail.channels
const N = msg.assets.nodes.agents

interface ChannelRow {
  key: 'agent' | 'salt'
  id: string
  /** 节点详情的地址，Agent 才有 */
  to?: string
  status: ReactNode
  seen?: string | null
  /** Salt 主控。右栏窄，跟在标识后面，不单占一列 */
  master?: string
  actions: (RowActionDef | false)[]
}

export function ChannelTable({ env, host }: { env: string; host: Host }) {
  const navigate = useNavigate()
  const nav = useNavigation(env)
  const confirm = useConfirm()
  const canRead = !nav.error && hasNodeAccess(nav.data, env)
  const canAgent = canRead && hasNodeAccess(nav.data, env, 'node.agent:write')
  const nodes = useAgentNodes(env, canRead)
  const bindings = useSaltBindings(env, canRead)
  const [enrolling, setEnrolling] = useState(false)
  const [rotated, setRotated] = useState<{ name: string; token: string }>()

  const agent = canRead ? nodes.data?.find((n) => n.id === host.goNodeId) : undefined
  const binding = canRead ? bindings.data?.find((b) => b.assetId === host.id) : undefined
  const active = host.lifecycleStatus !== 'retired'

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env), assetKeys.hosts(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  })

  const rows: ChannelRow[] = [
    {
      key: 'agent',
      id: agent?.name ?? '',
      to: agent && envHref(env, `assets/nodes/agents/${enc(agent.id)}`),
      status: agent ? (
        <Status domain="agent" value={agentStatus(agent)} />
      ) : (
        <StatusDot tone="neutral">{CH.notEnrolled}</StatusDot>
      ),
      seen: agent?.lastSeen,
      actions: [
        !agent &&
          canAgent &&
          active && {
            key: 'enroll',
            label: CH.enroll,
            onClick: () => setEnrolling(true),
          },
        !!agent &&
          canAgent && {
            key: 'rotate',
            label: CH.rotate,
            onClick: () =>
              void confirm({
                title: N.rotateTitle(agent.name),
                content: N.rotateBody,
                okText: N.rotateOk,
                warning: true,
                onOk: () => rotate.mutateAsync(agent.id),
              }),
          },
      ],
    },
    {
      key: 'salt',
      id: binding?.minionId ?? '',
      status: <StatusDot tone="neutral">{binding ? CH.saltStatus : CH.notEnrolled}</StatusDot>,
      master: binding && CH.saltMaster(binding.masterIp),
      actions: [
        canRead &&
          canInspect(nav.data, env) && {
            key: 'check',
            label: CH.checkSalt,
            onClick: () => navigate(envHref(env, 'assets/nodes/inspection')),
          },
      ],
    },
  ]

  const columns: Column<ChannelRow>[] = [
    {
      key: 'ch',
      title: CH.cols.channel,
      width: 128,
      render: (_, r) => (
        <KindName kind={r.key} strong>
          {CH[r.key]}
        </KindName>
      ),
    },
    {
      key: 'id',
      title: CH.cols.id,
      ellipsis: true,
      render: (_, r) =>
        r.to ? (
          <NameLink to={r.to}>{r.id}</NameLink>
        ) : r.id ? (
          <span title={r.master ? `${r.id} · ${r.master}` : r.id}>
            <Mono>{r.id}</Mono>
            {r.master && <Hint> {r.master}</Hint>}
          </span>
        ) : (
          msg.common.empty
        ),
    },
    { key: 'st', title: CH.cols.status, width: 124, render: (_, r) => r.status },
    {
      key: 'seen',
      title: CH.cols.seen,
      width: TIME_WIDTH,
      render: (_, r) => (r.seen ? <Time value={r.seen} /> : msg.common.empty),
    },
    {
      key: 'ops',
      title: CH.cols.actions,
      width: 112,
      render: (_, r) => <RowActions actions={r.actions} />,
    },
  ]

  return (
    <>
      <DataTable<ChannelRow>
        variant="inset"
        noFoot
        rowKey={(r) => r.key}
        columns={columns}
        data={rows}
        query={nodes}
        empty={{ title: CH.notEnrolled }}
      />
      <EnrollDrawer
        env={env}
        open={enrolling}
        prefill={{ name: host.hostName, address: host.address, nodeId: host.goNodeId }}
        onClose={() => setEnrolling(false)}
      />
      <Modal
        open={!!rotated}
        title={rotated ? N.rotatedTitle(rotated.name) : ''}
        onClose={() => setRotated(undefined)}
        footer={<Button onClick={() => setRotated(undefined)}>{msg.common.close}</Button>}
        width={520}
      >
        {rotated && (
          <OneTimeSecret
            secret={rotated.token}
            warning={N.rotatedWarning}
            filename="agent-token.txt"
          />
        )}
      </Modal>
    </>
  )
}
