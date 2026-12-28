import { msg } from '@/i18n'
import { Status } from '@/kit'
import type { Host } from '@/lib/query/hosts'

/** 主机接没接入 hiops-agent：接入了写在线或离线，没接入写“未接入”。 */
export function AgentState({ host }: { host: Pick<Host, 'nodeId' | 'nodeOnline'> }) {
  if (!host.nodeId) return <span className="text-muted-foreground">{msg.assets.access.none}</span>
  return <Status domain="agent" value={host.nodeOnline ? 'online' : 'offline'} />
}
