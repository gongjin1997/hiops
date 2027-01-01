import { size, type Row } from '@/domain/Scripts/declarations'
import L from './messages.json'

export type Problem = { message?: string; fields?: string[]; reload?: boolean; denied?: boolean }
const credentialText =
  /-----BEGIN [A-Z ]*PRIVATE KEY-----|^\s*Bearer\s+\S+|:\/\/[^\s/:]+:[^\s/@]+@/i

export function textIssue(value: string) {
  if (typeof value !== 'string' || /[\0\p{Cs}]/u.test(value)) return L.text
  if (size(value) > 2048) return L.limit
  if (credentialText.test(value)) return L.privateText
}

// 仅从声明生成请求。以 Map 保存输入，避免原型属性被当作参数值。
export function parameters(fields: Row[], values: ReadonlyMap<string, string>) {
  const names = new Set(fields.map((r) => r.name))
  if (names.size !== fields.length || [...values.keys()].some((key) => !names.has(key))) return
  const pairs = fields.map(({ name }) => [name, values.has(name) ? values.get(name)! : ''])
  if (pairs.some(([, value]) => textIssue(value))) return
  return Object.fromEntries(pairs) as Record<string, string>
}
