// 服务端报的字段错误，改了哪项就去掉哪项，没改的留着。步骤和运维配置共用。
import type { FieldError } from '@/lib/request/errors'

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object'

/** 两份内容里不一样的字段路径，如 config.url、successTexts[1]。行数变了算整个列表都变了。 */
export function differing(before: unknown, after: unknown, path = ''): string[] {
  if (before === after) return []
  if (!isObject(before) || !isObject(after) || Array.isArray(before) !== Array.isArray(after))
    return [path]
  if (Array.isArray(before) && Array.isArray(after))
    return before.length === after.length
      ? before.flatMap((row, i) => differing(row, after[i], `${path}[${i}]`))
      : [path]
  return [...new Set([...Object.keys(before), ...Object.keys(after)])].flatMap((key) =>
    differing(before[key], after[key], path ? path + '.' + key : key),
  )
}

const within = (path: string, parent: string) =>
  path === parent || path.startsWith(parent + '.') || path.startsWith(parent + '[')

/** 去掉已经改过的字段的错误。改了上一级或下一级都算改过。 */
export const untouched = (errors: FieldError[], paths: string[]) =>
  errors.filter((e) => !paths.some((p) => within(e.field, p) || within(p, e.field)))
