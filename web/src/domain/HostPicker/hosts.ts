// 选择主机时用到的字段和判断
/** 选择器需要的主机字段（与主机资产接口一致的子集）。 */
export interface PickerHost {
  id: string
  hostName: string
  address: string
  channelType: string
  goNodeOnline: boolean
  goNodeId?: string
  lifecycleStatus: string
  topologyNodeName?: string
}

/** 值用主机编号还是主机名（执行通道按节点名称寻址的作业用主机名） */
export type ValueKey = 'id' | 'hostName'

export const keyOf = (h: PickerHost, key: ValueKey) => (key === 'id' ? h.id : h.hostName)

export const hasAgent = (h: Pick<PickerHost, 'goNodeId' | 'channelType'>) =>
  !!h.goNodeId || h.channelType === 'agent'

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
