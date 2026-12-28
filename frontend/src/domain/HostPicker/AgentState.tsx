import { msg } from '@/i18n'
import { Status } from '@/kit'
import type { HostTarget } from '@/api/schema'

const T = msg.assets.hostPicker

/** 主机接没接入 hiops-agent：接入了写在线、离线或已停用，没接入写“未接入”。 */
export function AgentState({
  host,
}: {
  host: Pick<HostTarget, 'nodeOnline' | 'nodeId' | 'nodeDisabled'>
}) {
  if (!host.nodeId) return <span className="text-muted-foreground">{msg.assets.access.none}</span>
  const state = host.nodeDisabled ? 'disabled' : host.nodeOnline ? 'online' : 'offline'
  const title =
    state === 'disabled' ? T.agentDisabled : state === 'online' ? T.agentOnline : T.agentOffline
  return (
    <span className="inline-flex min-w-0" title={title}>
      <Status domain="agent" value={state} />
    </span>
  )
}
