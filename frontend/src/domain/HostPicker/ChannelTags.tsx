import { msg } from '@/i18n'
import { KindTag } from '@/kit'
import { statusOf } from '@/lib/status'
import { hasAgent, hostAgentState, type PickerHost } from './hosts'

const T = msg.assets.hostPicker

/** 主机接没接入 hiops-agent：接入了写在线、离线或已停用，没接入写“未接入”。 */
export function ChannelTags({
  host,
}: {
  host: Pick<PickerHost, 'channelType' | 'goNodeOnline' | 'goNodeId' | 'goNodeDisabled'>
}) {
  if (!hasAgent(host)) return <span className="text-muted-foreground">{T.channelNone}</span>
  const state = hostAgentState(host)
  const { tone, label } = statusOf('agent', state)
  const title =
    state === 'disabled' ? T.agentDisabled : state === 'online' ? T.agentOnline : T.agentOffline
  return (
    <KindTag kind="agent" tone={tone} title={title}>
      {label}
    </KindTag>
  )
}
