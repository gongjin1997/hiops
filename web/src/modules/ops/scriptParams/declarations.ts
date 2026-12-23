import type { OpsScript } from '../api'
import L from './messages.json'

export type Row = { id: number; name: string; expression: string }
export const maximum = 64
const namePattern = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/
export const size = (value: string) => new TextEncoder().encode(value).length

// 只核服务端的输入边界。表达式由 Go 校验，保留所有空格和换行。
export function issues(rows: Row[]) {
  const names = rows.map((row) => row.name.trim())
  return rows.map(({ expression }, i) => ({
    name: !namePattern.test(names[i])
      ? L.invalid
      : names.indexOf(names[i]) !== names.lastIndexOf(names[i])
        ? L.duplicate
        : undefined,
    expression: !expression
      ? L.empty
      : /\p{Cs}/u.test(expression)
        ? L.format
        : size(expression) > 256
          ? L.limit
          : undefined,
  }))
}

export function rulesForSave(rows: Row[]) {
  if (rows.length > maximum || issues(rows).some((item) => item.name || item.expression)) return
  // __proto__、constructor 等是合法的参数名。
  return Object.fromEntries(rows.map((row) => [row.name.trim(), row.expression]))
}

export function readRows(script: OpsScript, app: string): Row[] | undefined {
  const { id, appId, scriptName, scriptDesc, executeUser, content, grade, outputs, paramRules } =
    script
  if (
    !app ||
    appId !== app ||
    typeof id !== 'string' ||
    !id.trim() ||
    id !== id.trim() ||
    id === '.' ||
    id === '..' ||
    typeof scriptName !== 'string' ||
    !scriptName.trim() ||
    typeof scriptDesc !== 'string' ||
    typeof content !== 'string' ||
    !content.trim() ||
    (executeUser !== undefined && typeof executeUser !== 'string') ||
    !['shell', 'python', 'sh', 'python3'].includes(script.type) ||
    !['ordinary', 'danger', 'update'].includes(grade) ||
    !Array.isArray(outputs) ||
    outputs.length > 100 ||
    new Set(outputs).size !== outputs.length ||
    outputs.some((o) => typeof o !== 'string' || !/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(o)) ||
    !paramRules ||
    typeof paramRules !== 'object' ||
    Array.isArray(paramRules)
  )
    return
  const rules = Object.entries(paramRules)
  if (
    rules.length > maximum ||
    rules.some(([name, expr]) => !namePattern.test(name) || typeof expr !== 'string')
  )
    return
  const rows = rules.map(([name, expression], index) => ({ id: index, name, expression }))
  return issues(rows).some((item) => item.name || item.expression) ? undefined : rows
}
