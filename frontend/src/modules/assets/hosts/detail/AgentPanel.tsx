// 这台主机上的 hiops-agent：有没有接入、在不在线，能轮换凭据。接入在页头的操作里。
import { useState } from 'react'
import { AgentState } from '@/domain/HostPicker/AgentState'
import { msg } from '@/i18n'
import {
  Button,
  DescriptionList,
  Digits,
  Modal,
  NameLink,
  OneTimeSecret,
  SectionTitle,
  Status,
  Time,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { agentStatus, assetKeys, rotateNode, useAgentNodes, type Host } from '../../api'

const P = msg.assets.hostDetail.agent
const N = msg.assets.nodes.agents

export function AgentPanel({ env, host }: { env: string; host: Host }) {
  const can = usePermissions(env)
  const confirm = useConfirm()
  const canRead = can.has('node.agent:read')
  const canWrite = canRead && can.has('node.agent:write')
  const nodes = useAgentNodes(env, host.nodeId, canRead && !!host.nodeId)
  const [rotated, setRotated] = useState<{ name: string; token: string }>()

  const node = canRead ? nodes.data?.find((n) => n.id === host.nodeId) : undefined

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env), assetKeys.hosts(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  })
  const askRotate = (id: string, name: string) =>
    void confirm({
      title: N.rotateTitle(name),
      content: N.rotateBody,
      okText: N.rotateOk,
      warning: true,
      onOk: () => rotate.mutateAsync(id),
    })

  return (
    <>
      <SectionTitle
        extra={
          canWrite &&
          node && (
            <Button variant="outline" size="sm" onClick={() => askRotate(node.id, node.name)}>
              {P.rotate}
            </Button>
          )
        }
      >
        {P.title}
      </SectionTitle>
      <DescriptionList
        items={[
          {
            label: P.status,
            value: node ? (
              <Status domain="agent" value={agentStatus(node)} />
            ) : (
              <AgentState host={host} />
            ),
          },
          {
            label: P.node,
            value: node && (
              <NameLink to={envHref(env, `assets/nodes/agents/${enc(node.id)}`)}>
                {node.name}
              </NameLink>
            ),
          },
          { label: P.seen, value: node?.lastSeen && <Time value={node.lastSeen} /> },
          { label: P.version, value: node?.agentVersion && <Digits>{node.agentVersion}</Digits> },
        ]}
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
