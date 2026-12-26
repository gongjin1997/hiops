import { msg } from '@/i18n'
import { KindTag } from '@/kit'
import { hasAgent, type PickerHost } from './hosts'

const T = msg.assets.hostPicker

/** 主机接没接入 hiops-agent：接入了显示标签，前面的点是在线或离线；没接入写“未接入”。 */
export function ChannelTags({
  host,
}: {
  host: Pick<PickerHost, 'channelType' | 'goNodeOnline' | 'goNodeId'>
}) {
  if (!hasAgent(host)) return <span className="text-muted-foreground">{T.channelNone}</span>
  return (
    <KindTag
      kind="agent"
      tone={host.goNodeOnline ? 'success' : 'error'}
      title={host.goNodeOnline ? T.agentOnline : T.agentOffline}
    />
  )
}
