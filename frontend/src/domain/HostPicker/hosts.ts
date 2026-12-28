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

/** 名称里包含或者地址里包含其中一个词。没有词时都算。 */
export const matchesHost = (h: Host, terms: string[]) =>
  !terms.length ||
  terms.some((t) => h.hostName.toLowerCase().includes(t.toLowerCase()) || h.address.includes(t))
