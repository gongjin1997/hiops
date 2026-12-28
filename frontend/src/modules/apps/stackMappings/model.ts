import type { RegisteredScriptOption, StackOpsCommand, StackOpsConfig, TemplateParam } from '../api'
import { isApproved } from '../stepInputs'
import L from './messages.json'

export type Script = {
  id: string
  name: string
  digest: string
  keys: string[]
  executeUser?: string
}
export type Mapping = { key: string; source: 'fixed' | 'field'; value: string }
type Registration = RegisteredScriptOption & {
  appId?: string
  envId?: string
  environmentId?: string
  approvedSha256?: string
}
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && !Array.isArray(v) && typeof v === 'object'
const bytes = (v: string) => new TextEncoder().encode(v).length
const name = /^[a-zA-Z_][a-zA-Z0-9_]{0,63}$/
export function stackFields(parameters: TemplateParam[]) {
  return [
    'stackId',
    ...parameters
      .filter(
        (p) =>
          (p.type === 'string' || p.type === 'bool') &&
          !p.sensitive &&
          !!p.key &&
          !['hostName', 'hostIp', 'stackId'].includes(p.key) &&
          !/[{}]/.test(p.key),
      )
      .map((p) => p.key),
  ]
}
const reference = (key: string) => '${' + key + '}'

export function catalog(items: Registration[], env: string, app: string) {
  const result: Script[] = []
  const seen = new Set<string>()
  const repeated = new Set<string>()
  for (const item of items) {
    if (!item || typeof item.id !== 'string') continue
    if (seen.has(item.id)) repeated.add(item.id)
    seen.add(item.id)
    if (
      !app ||
      item.appId !== app ||
      [item.envId, item.environmentId].some((e) => e !== undefined && e !== env) ||
      !isApproved(item) ||
      item.id !== item.id.trim() ||
      bytes(item.id) > 128 ||
      typeof item.scriptName !== 'string' ||
      !item.scriptName.trim() ||
      typeof item.sha256 !== 'string' ||
      (item.digestMismatch !== undefined && item.digestMismatch !== false) ||
      (item.approvedSha256 !== undefined &&
        (typeof item.approvedSha256 !== 'string' ||
          item.approvedSha256.toLowerCase() !== item.sha256.toLowerCase()))
    )
      continue
    const rules = item.paramRules
    if (
      !object(rules) ||
      Object.keys(rules).length > 64 ||
      Object.entries(rules).some(
        ([k, v]) => !name.test(k) || typeof v !== 'string' || !v || bytes(v) > 256,
      )
    )
      continue
    // Use the registered account only when it is valid for template stack commands.
    const executeUser =
      typeof item.executeUser === 'string' && /^[A-Za-z_][A-Za-z0-9_]{0,31}$/.test(item.executeUser)
        ? item.executeUser
        : undefined
    result.push({
      id: item.id,
      name: item.scriptName,
      digest: item.sha256,
      keys: Object.keys(rules).sort(),
      executeUser,
    })
  }
  return result.filter((item) => !repeated.has(item.id))
}

export function read(command: StackOpsCommand): Mapping[] | undefined {
  if (command.paramMappings === undefined) return []
  if (!object(command.paramMappings)) return
  const rows: Mapping[] = []
  for (const [key, value] of Object.entries(command.paramMappings)) {
    if (typeof value !== 'string') return
    const field = /^\$\{([^{}]+)\}$/u.exec(value)?.[1]
    rows.push({ key, value: field ?? value, source: field ? 'field' : 'fixed' })
  }
  return rows
}

export function issue(
  row: Mapping,
  index: number,
  list: Mapping[],
  script: Script,
  fields: string[],
) {
  if (!row.key || !script.keys.includes(row.key)) return L.missing
  if (list.findIndex((v) => v.key === row.key) !== index) return L.duplicate
  if (row.source === 'field') return fields.includes(row.value) ? undefined : L.chooseField
  if (typeof row.value !== 'string' || /\0|\p{Cs}/u.test(row.value) || bytes(row.value) > 2048)
    return L.bytes
  if (row.source === 'fixed') return row.value.includes('${') ? L.expression : undefined
  return L.invalid
}

export function encode(list: Mapping[], script: Script, fields: string[]) {
  if (list.length > 64 || list.some((row, i) => issue(row, i, list, script, fields))) return
  return Object.fromEntries(
    list.map((r) => [r.key, r.source === 'field' ? reference(r.value) : r.value]),
  )
}

export function problem(cmd: StackOpsCommand, scripts: Script[], fields: string[]) {
  const script = scripts.find((s) => s.id === cmd.scriptId)
  if (!script) return L.unavailable
  const rows = read(cmd)
  if (!rows) return L.unknown
  if (rows.length > 64) return L.limit
  for (const [i, row] of rows.entries()) {
    const error = issue(row, i, rows, script, fields)
    if (error) return error
  }
}

export function sameVersion(
  data: StackOpsConfig | undefined,
  id: string | undefined,
  version: string,
) {
  const matches = (row: unknown) =>
    object(row) &&
    (row.templateId === undefined || row.templateId === id) &&
    (row.templateVersion === undefined || row.templateVersion === version)
  return (
    !!id &&
    !!version &&
    data?.templateId === id &&
    data.templateVersion === version &&
    Array.isArray(data.commands) &&
    data.commands.every(matches) &&
    Array.isArray(data.statusChecks) &&
    data.statusChecks.every(matches)
  )
}
