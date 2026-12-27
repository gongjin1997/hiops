import { bytes, secret, sensitiveKey } from '../rules'
import L from '../messages.json'
import J from './messages.json'

export const limit = 65536

// JSON.parse 只校验语法。逐个检查解码后的字符串，在同一对象内查重。
// 不使用解析后的值生成正文，避免长整数精度、空白和换行发生变化。
export function jsonProblem(text: string): string | undefined {
  if (secret(text)) return L.protected
  let issue = bytes(text) > limit ? J.tooLong : text.includes('${') ? J.dynamic : undefined
  const stack: (Set<string> | undefined)[] = []
  const tokens = /"(?:[^"\\]|\\.)*"|[{}[\]]|[^\s,:"{}[\]]+/g
  for (const token of text.matchAll(tokens)) {
    const part = token[0]
    if (part === '}' || part === ']') {
      stack.pop()
      continue
    }
    if (stack.length > 32) issue ??= J.depth
    if (part === '{' || part === '[') {
      stack.push(part === '{' ? new Set() : undefined)
    } else if (part[0] === '"') {
      let value: string
      try {
        value = JSON.parse(part)
      } catch {
        issue ??= J.invalid
        continue
      }
      if (secret(value)) return L.protected
      if (value.includes('${')) issue ??= J.dynamic
      if (/\p{Cs}/u.test(value)) issue ??= J.invalid
      let i = token.index! + part.length
      while (i < text.length && /\s/.test(text[i])) i++
      if (text[i] === ':') {
        if (sensitiveKey(value)) return L.protected
        const keys = stack.at(-1)
        if (keys?.has(value)) issue ??= J.duplicate
        keys?.add(value)
      }
    } else if (/^[-0-9]/.test(part) && !Number.isFinite(Number(part))) issue ??= J.invalid
  }
  if (issue) return issue
  try {
    JSON.parse(text)
  } catch {
    return J.invalid
  }
}
