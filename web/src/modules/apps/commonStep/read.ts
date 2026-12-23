import { yamlLanguage } from '@codemirror/lang-yaml'
import L from './messages.json'

// ReadCommonSteps 接收单文档 YAML（含 JSON）。只处理能与服务端一致解释的节点，
// 不能用 JSON.parse 覆盖重复键，不能在浏览器解析锚点、合并键和自定义标签。
type Node = ReturnType<typeof yamlLanguage.parser.parse>['topNode']
export type Fields = Record<string, unknown>
export const object = (v: unknown): v is Fields => !!v && typeof v === 'object' && !Array.isArray(v)
export type Parsed = { value?: Fields; error?: string }
const fail = (reason: string): never => {
  throw new Error(reason)
}
const problem = (e: unknown) =>
  e instanceof Error && Object.values(L).includes(e.message) ? e.message : L.invalid

function children(node: Node) {
  const out: Node[] = []
  for (let child = node.firstChild; child; child = child.nextSibling) {
    if (child.type.isError) fail(L.invalid)
    if (
      !['Comment', 'DirectiveEnd', 'DocEnd', '[', ']', '{', '}', ',', '-', ':'].includes(child.name)
    )
      out.push(child)
  }
  return out
}

function single(node: Node) {
  const items = children(node)
  if (items.length !== 1) fail(L.syntax)
  return items[0]
}

function scalar(node: Node, raw: string): unknown {
  const value = raw.slice(node.from, node.to)
  if (node.name === 'BlockLiteral') {
    const [header, first, ...tail] = value.split('\n')
    if (!['|', '|-'].includes(header) || !first?.trim() || value.includes('\r')) fail(L.syntax)
    const indent = first.match(/^ +/)?.[0]
    if (!indent || tail.some((x) => x && !x.startsWith(indent))) return fail(L.syntax)
    const lines = [first, ...tail]
      .map((x) => x.slice(indent.length))
      .join('\n')
      .replace(/\n+$/, '')
    return lines + (header === '|' && raw[node.to] === '\n' ? '\n' : '')
  }
  if (/[\r\n]/.test(value)) fail(L.syntax)
  if (node.name === 'QuotedLiteral') {
    if (value[0] === "'" && value.endsWith("'")) return value.slice(1, -1).replaceAll("''", "'")
    return JSON.parse(value)
  }
  if (node.name !== 'Literal') fail(L.syntax)
  if (/^(true|True|TRUE|false|False|FALSE)$/.test(value)) return value.toLowerCase() === 'true'
  if (/^(null|Null|NULL|~)$/.test(value)) return null
  if (/^(0|-?[1-9]\d*)$/.test(value) && Number.isSafeInteger(Number(value))) return Number(value)
  // 包括八进制、时间戳、浮点数及超大整数。保留带引号的文本，不猜类型。
  if (/^[+-]?(?:\d[\d_:.+eE-]*$|0[xob]|\.\d|\.(?:nan|inf)$|\d{4}-\d{1,2}-\d{1,2})/i.test(value))
    fail(L.syntax)
  return value
}

function entries(node: Node, raw: string) {
  if (node.name !== 'BlockMapping' && node.name !== 'FlowMapping') fail(L.invalid)
  const keys = new Set<string>()
  return children(node).map((pair) => {
    const parts = children(pair)
    if (pair.name !== 'Pair' || parts.length !== 2 || parts[0].name !== 'Key') fail(L.invalid)
    const key = scalar(single(parts[0]), raw)
    if (
      typeof key !== 'string' ||
      !key ||
      ['__proto__', 'prototype', 'constructor', '<<'].includes(key)
    )
      return fail(L.syntax)
    if (keys.has(key)) fail(L.duplicate)
    keys.add(key)
    return { key, value: parts[1] }
  })
}

function read(node: Node, raw: string, depth = 0): unknown {
  if (depth > 20) fail(L.syntax)
  switch (node.name) {
    case 'BlockMapping':
    case 'FlowMapping':
      return Object.fromEntries(
        entries(node, raw).map(({ key, value }) => [key, read(value, raw, depth + 1)]),
      )
    case 'BlockSequence':
    case 'FlowSequence':
      return children(node).map((item) => read(single(item), raw, depth + 1))
    default:
      return scalar(node, raw)
  }
}

export function readCommon(raw: unknown): { items: Parsed[]; problem?: string } {
  try {
    if (typeof raw !== 'string' || !raw.trim()) return { items: [], problem: L.invalid }
    if (raw.length > 20000) fail(L.limits)
    const tree = yamlLanguage.parser.parse(raw)
    let invalid = false
    tree.iterate({
      enter(node) {
        if (node.type.isError) invalid = true
      },
    })
    const docs = children(tree.topNode)
    if (docs.length !== 1 || docs[0].name !== 'Document') fail(L.limits)
    const fields = entries(single(docs[0]), raw)
    const list = fields.find((f) => f.key === 'steps')?.value
    if (!list || !['BlockSequence', 'FlowSequence'].includes(list.name))
      return { items: [], problem: L.invalid }
    const rows = children(list)
    if (!rows.length || rows.length > 50) fail(L.limits)
    const items = rows.map((item) => {
      try {
        const value = read(single(item), raw)
        return object(value) ? { value } : { error: L.invalid }
      } catch (err) {
        return { error: problem(err) }
      }
    })
    return { items, problem: invalid ? L.invalid : fields.length !== 1 ? L.extensions : undefined }
  } catch (err) {
    return { items: [], problem: problem(err) }
  }
}
