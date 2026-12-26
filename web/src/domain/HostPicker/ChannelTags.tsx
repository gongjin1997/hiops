import { msg } from '@/i18n'
import { KindTag } from '@/kit'
import { statusOf } from '@/lib/status'
import { hasAgent, type PickerHost } from './hosts'

const T = msg.assets.hostPicker

/** 主机接没接入 hiops-agent：接入了写在线或离线，没接入写“未接入”。 */
export function ChannelTags({
  host,
}: {
  host: Pick<PickerHost, 'channelType' | 'goNodeOnline' | 'goNodeId'>
}) {
  if (!hasAgent(host)) return <span className="text-muted-foreground">{T.channelNone}</span>
  const { tone, label } = statusOf('agent', host.goNodeOnline ? 'online' : 'offline')
  return (
    <KindTag kind="agent" tone={tone} title={host.goNodeOnline ? T.agentOnline : T.agentOffline}>
      {label}
    </KindTag>
  )
}
