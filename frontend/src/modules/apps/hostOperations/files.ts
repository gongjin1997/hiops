import type { StepInputField, TemplateParam } from '@/api/schema'
import type { Issue } from '../stepInputs'
import { object, rowField } from './declarations'
import M from './messages.json'

export const validName = (name: string) =>
  /^[A-Za-z_][A-Za-z0-9._-]{0,31}$/.test(name) && name.toLowerCase() !== 'root'
const system = new Set([
  '/',
  '/bin',
  '/boot',
  '/dev',
  '/etc',
  '/lib',
  '/lib64',
  '/proc',
  '/root',
  '/run',
  '/sbin',
  '/sys',
  '/usr',
  '/var',
])
export const pathField = (key: string) => ['filePath', 'srcPath', 'destPath'].includes(key)
export const variable = (key: string) => '${' + key + '}'
export const variables = (params: TemplateParam[]) =>
  params.filter(
    (p) =>
      !p.sensitive &&
      !!p.key &&
      ['string', 'host'].includes(p.type) &&
      params.filter((other) => other.key === p.key).length === 1,
  )

export function pathIssue(path: string, params: TemplateParam[], writes: boolean) {
  const value = path.trim()
  if (
    !value ||
    value.includes('..') ||
    /\p{Cc}/u.test(path) ||
    new TextEncoder().encode(path).length > 512
  )
    return M.invalidPath
  const absolute = value.startsWith('/')
  if (!absolute && !value.startsWith('${')) return M.invalidPath
  if (value.includes('${')) {
    const allowed = variables(params)
    const rest = value.replace(/\$\{([^{}]+)\}/g, (ref, key) => {
      const p = allowed.find((item) => item.key === key)
      return p && (absolute || p.type === 'string') ? '_' : ref
    })
    if (rest.includes('${')) return M.invalidVar
  }
  const clean =
    '/' +
    value
      .split('/')
      .filter((x) => x && x !== '.')
      .join('/')
  if (writes && system.has(clean)) return M.protected
}

export function cellIssue(
  type: string,
  key: string,
  v: unknown,
  required: boolean,
  params: TemplateParam[],
) {
  if (v == null || v === '')
    return key === 'newStr' && v === '' ? undefined : required ? M.required : undefined
  if (typeof v !== 'string') return M.shape
  if (pathField(key))
    return pathIssue(v, params, key === 'destPath' || (key === 'filePath' && type !== 'uncompress'))
  if (key === 'mode' && !/^[0-7]{3,4}$/.test(v)) return M.badMode
  if (key === 'owner' && (v.split(':').length > 2 || !v.split(':').every(validName)))
    return M.badOwner
}

export function fileIssues(
  type: string,
  rows: unknown,
  fields: StepInputField[],
  params: TemplateParam[],
) {
  const issues: Issue[] = []
  if (!Array.isArray(rows) || !rows.length || rows.length > 100)
    return [{ path: 'fileParams', message: M.count }]
  rows.forEach((row, i) => {
    const path = 'fileParams[' + i + ']'
    if (!object(row) || Object.keys(row).some((key) => !rowField(type, key))) {
      issues.push({ path, message: M.shape })
      return
    }
    for (const { key, required } of fields) {
      const message = cellIssue(type, key, row[key], required, params)
      if (message) issues.push({ path: path + '.' + key, message })
    }
    if (type === 'updatePermissions' && !row.mode && !row.owner)
      issues.push({ path: path + '.mode', message: M.pair })
  })
  return issues
}
