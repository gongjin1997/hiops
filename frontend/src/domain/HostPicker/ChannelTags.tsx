import { msg } from '@/i18n'
import { Status } from '@/kit'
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
  const title =
    state === 'disabled' ? T.agentDisabled : state === 'online' ? T.agentOnline : T.agentOffline
  return (
    <span className="inline-flex min-w-0" title={title}>
      <Status domain="agent" value={state} />
    </span>
  )
}
