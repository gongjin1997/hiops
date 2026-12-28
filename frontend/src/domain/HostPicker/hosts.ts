// 选择主机时用到的判断
import type { Host } from '@/lib/query/hosts'

/** 值用主机编号还是主机名（作业按节点名称找主机，用主机名） */
export type ValueKey = 'id' | 'hostName'

export const keyOf = (h: Host, key: ValueKey) => (key === 'id' ? h.id : h.hostName)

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
export type HostIndex = Map<string, Host | null>

export function indexHosts(hosts: Host[], key: ValueKey | 'paste'): HostIndex {
  const lookup: HostIndex = new Map()
  const put = (ref: string, host: Host) => {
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

/** 名称里包含或者地址里包含其中一个词。没有词时都算。 */
export const matchesHost = (h: Host, terms: string[]) =>
  !terms.length ||
  terms.some(
    (t) =>
      h.hostName.toLowerCase().includes(t.toLowerCase()) ||
      h.address.toLowerCase().includes(t.toLowerCase()),
  )
