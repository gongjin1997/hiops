// 执行节点 › 节点间连通（docs/design/页面设计.md 7.15）：一台源节点的探测许可和最近结果；授予、撤销许可，按许可发起检查。
// 检查由源节点领取后在本机连接目标端口并回执；页面按探测编号每秒读一次，结束后刷新许可表。
import { useEffect, useState } from 'react'

import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import {
  assetKeys,
  grantPeerPermit,
  nodeWorkPending,
  revokePeerPermit,
  startPeerProbe,
  usePeerPermits,
  usePeerProbe,
  type AgentNode,
  type PeerProbePermitItem,
} from '../api'
import {
  type Column,
  DataTable,
  DescriptionList,
  Form,
  FormDrawer,
  FormSection,
  Mono,
  Notice,
  NumberInput,
  RowActions,
  rowExpansion,
  Select,
  Status,
  Time,
  useConfirm,
} from '@/kit'

const PR = msg.assets.nodes.peer
type Grant = { targetNode: string; port: number }
const permitKey = (r: { targetNode: string; port: number }) => r.targetNode + ':' + r.port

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

export function PeerChecksDrawer({
  env,
  node,
  nodes,
  canWrite,
  onClose,
}: {
  env: string
  node: AgentNode
  nodes: AgentNode[]
  canWrite: boolean
  onClose: () => void
}) {
  const qc = useQueryClient()
  const confirm = useConfirm()
  const list = usePeerPermits(env, node.id)
  const [form] = Form.useForm<Grant>()
  // 本次打开后发起的检查：许可键 → 探测编号
  const [running, setRunning] = useState<Record<string, string>>({})
  const [refresh] = useState(
    () => () => void qc.invalidateQueries({ queryKey: assetKeys.peerPermits(env, node.id) }),
  )

  const grant = useAction((v: Grant) => grantPeerPermit(env, node.id, v), {
    form,
    errorToast: false,
    success: PR.granted,
    invalidate: [assetKeys.peerPermits(env, node.id)],
    onSuccess: () => form.resetFields(),
  })
  const revoke = useAction(
    (r: PeerProbePermitItem) =>
      revokePeerPermit(env, node.id, { targetNode: r.targetNode, port: r.port }),
    {
      success: PR.revoked,
      invalidate: [assetKeys.peerPermits(env, node.id)],
    },
  )
  const check = useAction(
    (r: PeerProbePermitItem) =>
      startPeerProbe(env, node.id, { targetNode: r.targetNode, port: r.port }),
    {
      success: PR.checking,
      onSuccess: (probe, r) => setRunning((prev) => ({ ...prev, [permitKey(r)]: probe.id })),
    },
  )

  const targets = nodes
    .filter((n) => n.id !== node.id && !n.disabledAt && !!n.address)
    .map((n) => ({ value: n.id, label: n.name + ' · ' + n.address }))
  const items = list.data?.items ?? []
  const targetOf = (r: PeerProbePermitItem) => (r.targetName || r.targetNode) + ':' + r.port
  // 抽屉 720 宽，表格全部列都要放得下（DESIGN.md 5.6）：检查时间和授予时间收进展开行
  const cols: Column<PeerProbePermitItem>[] = [
    {
      key: 'target',
      title: PR.cols.target,
      width: 200,
      ellipsis: true,
      render: (_, r) => (
        <>
          {r.targetName || r.targetNode} <Mono>{r.targetAddress}</Mono>
        </>
      ),
    },
    {
      key: 'port',
      title: PR.cols.port,
      width: 88,
      align: 'right',
      render: (_, r) => <Mono>{String(r.port)}</Mono>,
    },
    {
      key: 'result',
      title: PR.cols.result,
      width: 152,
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
      key: 'ops',
      title: PR.cols.actions,
      width: 160,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && { key: 'check', label: PR.check, onClick: () => check.mutate(r) },
            canWrite && {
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
    },
  ]
  const details = rowExpansion<PeerProbePermitItem>({
    show: PR.show,
    hide: PR.hide,
    name: targetOf,
    render: (r) => (
      <DescriptionList
        items={[
          { label: PR.cols.checked, value: r.lastCheckedAt && <Time value={r.lastCheckedAt} /> },
          { label: PR.cols.granted, value: <Time value={r.createdAt} /> },
        ]}
      />
    ),
  })

  return (
    <FormDrawer
      open
      size={720}
      title={PR.title(node.name)}
      readOnly={!canWrite}
      submitText={PR.grant}
      submitting={grant.isPending}
      error={grant.error ? errorText(grant.error) : undefined}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Notice>{PR.intro}</Notice>
      {list.data && !list.data.sourceOnline && <Notice type="warning">{PR.offline}</Notice>}
      <DataTable<PeerProbePermitItem>
        variant="inset"
        noFoot
        rowKey={permitKey}
        columns={cols}
        expansion={details}
        data={items}
        query={list}
        empty={{ title: PR.empty, description: PR.emptyDesc }}
      />
      {canWrite && (
        <>
          <FormSection>{PR.grantTitle}</FormSection>
          <Form
            form={form}
            onFinish={(v) => grant.mutate({ targetNode: v.targetNode, port: v.port })}
          >
            <div className="grid grid-cols-12 gap-x-6">
              <div className="col-span-8 min-w-0">
                <Form.Item
                  name="targetNode"
                  label={PR.target}
                  rules={[{ required: true, message: PR.targetRequired }]}
                >
                  <Select searchable placeholder={PR.targetPlaceholder} options={targets} />
                </Form.Item>
              </div>
              <div className="col-span-4 min-w-0">
                <Form.Item
                  name="port"
                  label={PR.port}
                  rules={[
                    {
                      required: true,
                      type: 'integer',
                      min: 1,
                      max: 65535,
                      message: PR.portRequired,
                    },
                  ]}
                >
                  <NumberInput min={1} max={65535} precision={0} />
                </Form.Item>
              </div>
            </div>
          </Form>
        </>
      )}
    </FormDrawer>
  )
}
