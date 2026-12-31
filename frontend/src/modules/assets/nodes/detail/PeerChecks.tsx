// 节点间连通（页面设计「执行节点」）：这台节点的探测许可和最近结果；授予、撤销许可，按许可发起检查。
// 检查由源节点领取后在本机连接目标端口并回执；页面按探测编号每秒读一次，结束后刷新许可表。
import { useCallback, useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Digits,
  Form,
  FormEditor,
  Notice,
  NumberInput,
  PaneSection,
  RowActions,
  SectionTitle,
  Select,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import {
  type AgentNode,
  assetKeys,
  grantPeerPermit,
  nodeWorkPending,
  type PeerProbePermitItem,
  revokePeerPermit,
  startPeerProbe,
  usePeerPermits,
  usePeerProbe,
} from '../../api'

const PR = msg.assets.nodes.peer
interface Grant {
  targetNode: string
  port: number
}
const permitOf = (r: Grant): Grant => ({ targetNode: r.targetNode, port: r.port })
const permitKey = (r: Grant) => `${r.targetNode}:${r.port}`

/** 正在进行的检查：按探测编号读结果，结束时通知外面刷新许可表。 */
function LiveResult({ env, id, onDone }: { env: string; id: string; onDone: () => void }) {
  const probe = usePeerProbe(env, id)
  const status = probe.data?.status
  const finished = !!status && !nodeWorkPending(status)
  useEffect(() => {
    if (finished) onDone()
  }, [finished, onDone])
  return <Status domain="peerProbe" value={status ?? 'queued'} />
}

function GrantModal({
  env,
  node,
  nodes,
  onClose,
}: {
  env: string
  node: AgentNode
  nodes: AgentNode[]
  onClose: () => void
}) {
  const [form] = Form.useForm<Grant>()
  const targets = nodes
    .filter((n) => n.id !== node.id && !n.disabledAt && !!n.address)
    .map((n) => ({ value: n.id, label: `${n.name} · ${n.address}` }))
  return (
    <FormEditor<Grant>
      as="modal"
      title={PR.grantTitle(node.name)}
      form={form}
      initial={{}}
      save={(v) => grantPeerPermit(env, node.id, permitOf(v))}
      submitText={PR.grant}
      saved={PR.granted}
      invalidate={[assetKeys.peerPermits(env, node.id)]}
      onClose={onClose}
    >
      <Form.Item
        name="targetNode"
        label={PR.target}
        rules={[{ required: true, message: PR.targetRequired }]}
      >
        <Select searchable placeholder={PR.targetPlaceholder} options={targets} />
      </Form.Item>
      <Form.Item
        name="port"
        label={PR.port}
        rules={[{ required: true, type: 'integer', min: 1, max: 65535, message: PR.portRequired }]}
      >
        <NumberInput min={1} max={65535} precision={0} />
      </Form.Item>
    </FormEditor>
  )
}

export function PeerChecks({
  env,
  node,
  nodes,
}: {
  env: string
  node: AgentNode
  /** 本环境的全部节点，授予许可时从里面选目标 */
  nodes: AgentNode[]
}) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const list = usePeerPermits(env, node.id)
  const canWrite = usePermissions(env).has('node.agent:write') && !!list.data && !list.error
  const [granting, setGranting] = useState(false)
  // 本次打开后发起的检查：许可键 → 探测编号
  const [running, setRunning] = useState<Record<string, string>>({})
  const refresh = useCallback(
    () => void client.invalidateQueries({ queryKey: assetKeys.peerPermits(env, node.id) }),
    [client, env, node.id],
  )
  const revoke = useAction(
    (r: PeerProbePermitItem) => revokePeerPermit(env, node.id, permitOf(r)),
    {
      success: PR.revoked,
      errorToast: false,
      invalidate: [assetKeys.peerPermits(env, node.id)],
    },
  )
  const check = useAction((r: PeerProbePermitItem) => startPeerProbe(env, node.id, permitOf(r)), {
    success: PR.checking,
    onSuccess: (probe, r) => setRunning((prev) => ({ ...prev, [permitKey(r)]: probe.id })),
  })

  const columns: Column<PeerProbePermitItem>[] = [
    {
      key: 'target',
      title: PR.cols.target,
      ellipsis: true,
      render: (_, r) => (
        <span title={`${r.targetName || r.targetNode} ${r.targetAddress}:${r.port}`}>
          <span className="font-medium">{r.targetName || r.targetNode}</span>{' '}
          <Digits>
            {r.targetAddress}:{r.port}
          </Digits>
        </span>
      ),
    },
    {
      key: 'result',
      phone: 'corner',
      title: PR.cols.result,
      width: 144,
      render: (_, r) => {
        const live = running[permitKey(r)]
        // 许可表已经读到这次检查的结果后，就用表里的
        if (live && !(r.lastProbeId === live && !nodeWorkPending(r.lastStatus)))
          return <LiveResult env={env} id={live} onDone={refresh} />
        return r.lastStatus ? (
          <Status domain="peerProbe" value={r.lastStatus} />
        ) : (
          <span className="text-muted-foreground">{PR.never}</span>
        )
      },
    },
    {
      key: 'checked',
      title: PR.cols.checked,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastCheckedAt} />,
    },
    {
      key: 'granted',
      title: PR.cols.granted,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.createdAt} />,
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: PR.cols.actions,
      width: 148,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'check', label: PR.check, onClick: () => check.mutate(r) },
            {
              key: 'revoke',
              label: PR.revoke,
              danger: true,
              onClick: () =>
                void confirm({
                  title: PR.revokeTitle(r.targetName || r.targetNode, r.port),
                  content: PR.revokeBody,
                  okText: PR.revoke,
                  danger: true,
                  onOk: () => revoke.mutateAsync(r),
                }),
            },
          ]}
        />
      ),
    })

  return (
    <PaneSection>
      <Notice>{PR.intro}</Notice>
      {list.data && !list.data.sourceOnline && <Notice type="warning">{PR.offline}</Notice>}
      <SectionTitle
        extra={
          canWrite && (
            <Button variant="outline" onClick={() => setGranting(true)}>
              <Plus aria-hidden />
              {PR.grant}
            </Button>
          )
        }
      >
        {PR.permits}
      </SectionTitle>
      <DataTable<PeerProbePermitItem>
        variant="inset"
        noFoot
        rowKey={permitKey}
        columns={columns}
        data={list.data?.items}
        query={list}
        empty={{ title: PR.empty, description: PR.emptyDesc }}
      />
      {canWrite && granting && (
        <GrantModal env={env} node={node} nodes={nodes} onClose={() => setGranting(false)} />
      )}
    </PaneSection>
  )
}
