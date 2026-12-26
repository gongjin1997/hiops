// 这台主机上的 hiops-agent：有没有接入、在不在线，能接入或轮换凭据。
import { useState } from 'react'
import { msg } from '@/i18n'
import {
  Button,
  DescriptionList,
  Modal,
  Mono,
  NameLink,
  OneTimeSecret,
  SectionTitle,
  Status,
  StatusDot,
  Time,
  useConfirm,
} from '@/kit'
import { hostAgentState } from '@/domain/HostPicker/hosts'
import { useNavigation } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { agentStatus, assetKeys, rotateNode, useAgentNodes, type Host } from '../../api'
import { EnrollDrawer } from '../../sections/EnrollDrawer'
import { hasNodeAccess } from '../../access'

const P = msg.assets.hostDetail.agent
const N = msg.assets.nodes.agents

export function AgentPanel({ env, host }: { env: string; host: Host }) {
  const nav = useNavigation(env)
  const confirm = useConfirm()
  const canRead = !nav.error && hasNodeAccess(nav.data, env)
  const canWrite = canRead && hasNodeAccess(nav.data, env, 'node.agent:write')
  const nodes = useAgentNodes(env, canRead)
  const [enrolling, setEnrolling] = useState(false)
  const [rotated, setRotated] = useState<{ name: string; token: string }>()

  const node = canRead ? nodes.data?.find((n) => n.id === host.goNodeId) : undefined
  // 没有读节点的权限时，在不在线看主机资料里的结论
  const state = node ? agentStatus(node) : hostAgentState(host)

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
          (node ? (
            <Button variant="outline" size="sm" onClick={() => askRotate(node.id, node.name)}>
              {P.rotate}
            </Button>
          ) : (
            !host.goNodeId &&
            host.lifecycleStatus !== 'retired' && (
              <Button variant="outline" size="sm" onClick={() => setEnrolling(true)}>
                {P.enroll}
              </Button>
            )
          ))
        }
      >
        {P.title}
      </SectionTitle>
      <DescriptionList
        items={[
          {
            label: P.status,
            value: host.goNodeId ? (
              <Status domain="agent" value={state} />
            ) : (
              <StatusDot tone="neutral">{P.notEnrolled}</StatusDot>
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
          { label: P.version, value: node?.agentVersion && <Mono>{node.agentVersion}</Mono> },
        ]}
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
