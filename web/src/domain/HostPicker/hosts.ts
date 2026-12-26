// 选择主机时用到的字段和判断
/** 选择器需要的主机字段（与主机资产接口一致的子集）。 */
export interface PickerHost {
  id: string
  hostName: string
  address: string
  channelType: string
  goNodeOnline: boolean
  goNodeDisabled?: boolean
  goNodeId?: string
  lifecycleStatus: string
  topologyNodeName?: string
}

/** 值用主机编号还是主机名（作业按节点名称找主机，用主机名） */
export type ValueKey = 'id' | 'hostName'

export const keyOf = (h: PickerHost, key: ValueKey) => (key === 'id' ? h.id : h.hostName)

export const hasAgent = (h: Pick<PickerHost, 'goNodeId' | 'channelType'>) =>
  !!h.goNodeId || h.channelType === 'agent'

export const hostAgentState = (host: Pick<PickerHost, 'goNodeOnline' | 'goNodeDisabled'>) =>
  host.goNodeDisabled ? 'disabled' : host.goNodeOnline ? 'online' : 'offline'

/** 把粘贴的文本拆成主机名或 IP 列表（空白、逗号、分号分隔）。 */
export function splitHostList(text: string): string[] {
  return [
    ...new Set(
      text
        .split(/[\s,;，；]+/)
        .map((t) => t.trim())
        .filter(Boolean),
    ),
  ]
}

// 同一个值可能既是名称又是另一台主机的地址。null 表示不唯一，
// 已退役的记录不参与匹配，也不能盖过后来接替的主机。
export type HostIndex = Map<string, PickerHost | null>

export function indexHosts(hosts: PickerHost[], key: ValueKey | 'paste'): HostIndex {
  const lookup: HostIndex = new Map()
  const put = (ref: string, host: PickerHost) => {
    if (!ref) return
    const previous = lookup.get(ref)
    lookup.set(ref, previous === undefined || previous?.id === host.id ? host : null)
  }
  for (const host of hosts) {
    if (host.lifecycleStatus === 'retired') continue
    if (key === 'paste') {
      put(host.hostName, host)
      put(host.address, host)
    } else put(keyOf(host, key), host)
  }
  return lookup
}

export function maintainingHosts(byKey: HostIndex, selected: string[]) {
  const names: string[] = []
  for (const key of new Set(selected)) {
    const host = byKey.get(key)
    if (host?.lifecycleStatus === 'maintenance') names.push(host.hostName)
  }
  return names
}
