import { msg } from '@/i18n'
import { KindTag } from '@/kit'
import type { PickerHost } from './hosts'

const T = msg.assets.hostPicker

/** 执行通道：一条通道一个标签，后面的点是在线、离线或未知；都没有时写“未接入”。 */
export function ChannelTags({
  host,
}: {
  host: Pick<PickerHost, 'channelType' | 'goNodeOnline' | 'goNodeId' | 'saltMinionId'>
}) {
  const agent = !!host.goNodeId || host.channelType === 'agent'
  const salt = !!host.saltMinionId || host.channelType === 'salt'
  if (!agent && !salt) return <span className="text-muted-foreground">{T.channelNone}</span>
  return (
    <span className="inline-flex max-w-full flex-wrap gap-1">
      {agent && (
        <KindTag
          kind="agent"
          tone={host.goNodeOnline ? 'success' : 'error'}
          title={host.goNodeOnline ? T.agentOnline : T.agentOffline}
        />
      )}
      {salt && <KindTag kind="salt" tone="neutral" title={T.saltUnknown} />}
    </span>
  )
}
