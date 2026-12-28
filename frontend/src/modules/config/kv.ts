// 配置管理分组纯函数：批量粘贴 键=值 解析、代码语言推导、条件数组过滤（零 UI 依赖，便于单测）。
import type { CodeLanguage } from '@/domain/Code/Code'

interface ParsedKV {
  key: string
  value: string
  /** 在原文的第几行 */
  line: number
}

/** 解析批量粘贴的每行 键=值（跳过空行与 # 注释行，重复键保留后者）。 */
export function parseKeyValueLines(raw: string): { entries: ParsedKV[]; badLines: number[] } {
  const entries: ParsedKV[] = []
  const badLines: number[] = []
  const seen = new Map<string, number>()
  const lines = raw.split(/\r?\n/)
  lines.forEach((line, idx) => {
    const trimmed = line.trim()
    if (!trimmed || trimmed.startsWith('#')) return
    const eq = trimmed.indexOf('=')
    if (eq <= 0) {
      badLines.push(idx + 1)
      return
    }
    const key = trimmed.slice(0, eq).trim()
    const value = trimmed.slice(eq + 1).trim()
    if (!key) {
      badLines.push(idx + 1)
      return
    }
    const prevIdx = seen.get(key)
    if (prevIdx !== undefined) {
      entries[prevIdx] = { key, value, line: idx + 1 }
    } else {
      seen.set(key, entries.length)
      entries.push({ key, value, line: idx + 1 })
    }
  })
  return { entries, badLines }
}

/** 按文件名（或数据 ID）的后缀选高亮语言。 */
export function languageOf(name: string): CodeLanguage {
  const n = name.toLowerCase()
  if (n.endsWith('.yaml') || n.endsWith('.yml')) return 'yaml'
  if (n.endsWith('.json')) return 'json'
  if (n.endsWith('.sh')) return 'shell'
  if (n.endsWith('.py')) return 'python'
  if (n.endsWith('.sql')) return 'sql'
  return 'text'
}

/** 去掉按条件不出现的项（列、操作）：compact<Column<Row>>([..., canWrite && {...}])。 */
export const compact = <T>(xs: (T | false | null | undefined)[]): T[] => xs.filter(Boolean) as T[]
