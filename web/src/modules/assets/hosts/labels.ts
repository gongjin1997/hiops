// 主机标签在表单里一行写一个：名称=值。
import { msg } from '@/i18n'

const T = msg.assets.hosts.form
const MAX = 64

export const labelLines = (labels: Record<string, unknown> | undefined) =>
  Object.entries(labels ?? {})
    .map(([k, v]) => `${k}=${String(v)}`)
    .sort()
    .join('\n')

/** 拆开文本；写错的行返回说明。 */
export function readLabels(text: string | undefined): {
  labels: Record<string, string>
  problem?: string
} {
  const labels: Record<string, string> = {}
  for (const raw of (text ?? '').split('\n')) {
    const line = raw.trim()
    if (!line) continue
    const at = line.indexOf('=')
    const key = line.slice(0, at).trim()
    if (at < 1 || !key) return { labels, problem: T.labelLine(line) }
    if (Object.hasOwn(labels, key)) return { labels, problem: T.labelTwice(key) }
    labels[key] = line.slice(at + 1).trim()
  }
  if (Object.keys(labels).length > MAX) return { labels, problem: T.labelMax(MAX) }
  return { labels }
}
