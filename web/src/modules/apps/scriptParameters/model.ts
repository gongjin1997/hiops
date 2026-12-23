import { isApproved, type Config } from '../stepInputs'
import type { RegisteredScriptOption } from '../api'
import L from './messages.json'

export type Row = { key: string; value: string }
type Registration = RegisteredScriptOption & {
  appId?: string
  appid?: string
  envId?: string
  environmentId?: string
  projectId?: string
  approvedSha256?: string
}
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === 'object' && !Array.isArray(v)
const bytes = (v: string) => new TextEncoder().encode(v).length

// 登记以列表中的编号、应用和摘要为准。规则只用于确定可选名称。
export function selection(env: string, app: string, config: Config, scripts?: Registration[]) {
  const id = config.scriptId
  if (
    typeof id !== 'string' ||
    !id.trim() ||
    id !== id.trim() ||
    typeof app !== 'string' ||
    !app.trim() ||
    'scriptContent' in config ||
    'script' in config ||
    !Array.isArray(scripts)
  )
    return
  const matches = scripts.filter((s) => s?.id === id)
  const script = matches[0]
  if (
    matches.length !== 1 ||
    script.appId !== app ||
    (script.appid !== undefined && script.appid !== app) ||
    [script.envId, script.environmentId, script.projectId].some(
      (v) => v !== undefined && v !== env,
    ) ||
    typeof script.scriptName !== 'string' ||
    !script.scriptName.trim() ||
    typeof script.sha256 !== 'string' ||
    !isApproved(script) ||
    (script.digestMismatch !== undefined && script.digestMismatch !== false)
  )
    return
  const digest = script.sha256.toLowerCase()
  if (
    script.approvedSha256 !== undefined &&
    (typeof script.approvedSha256 !== 'string' || script.approvedSha256.toLowerCase() !== digest)
  )
    return
  const pinned = config.scriptDigest
  if (
    pinned !== undefined &&
    pinned !== '' &&
    (typeof pinned !== 'string' || pinned.toLowerCase() !== digest)
  )
    return
  const rules = script.paramRules
  if (
    !object(rules) ||
    Object.keys(rules).length > 64 ||
    Object.entries(rules).some(
      ([k, v]) =>
        !/^[a-zA-Z_][a-zA-Z0-9_]{0,63}$/.test(k) || typeof v !== 'string' || !v || bytes(v) > 256,
    )
  )
    return
  return { digest, names: Object.keys(rules).sort() }
}

export function readParams(config: Config): Row[] | undefined {
  if ('scriptParams' in config) {
    const rows = config.scriptParams
    if (
      'params' in config ||
      !Array.isArray(rows) ||
      !rows.every(
        (row) => object(row) && typeof row.key === 'string' && typeof row.value === 'string',
      )
    )
      return
    return rows
  }
  if (!('params' in config)) return []
  const source = config.params
  if (!object(source) || Object.values(source).some((v) => typeof v !== 'string')) return
  return Object.entries(source).map(([key, value]) => ({ key, value: value as string }))
}

export function issues(rows: Row[], names: string[]) {
  const seen = new Set<string>()
  return rows.map(({ key, value }) => {
    const name = !key
      ? L.required
      : !names.includes(key)
        ? L.unknown
        : seen.has(key)
          ? L.duplicate
          : undefined
    seen.add(key)
    return {
      name,
      value: /[\r\n\0]|\p{Cs}/u.test(value) || bytes(value) > 2048 ? L.invalid : undefined,
    }
  })
}

export function options(names: string[], rows: Row[], index: number) {
  const taken = new Set(rows.filter((_, i) => i !== index).map((r) => r.key))
  return names.filter((k) => !taken.has(k))
}

export function applyParams(config: Config, rows: Row[], names: string[]): Config | undefined {
  if (!readParams(config) || rows.length > 64 || issues(rows, names).some((r) => r.name || r.value))
    return
  if ('scriptParams' in config) return { ...config, scriptParams: rows }
  return { ...config, params: Object.fromEntries(rows.map((r) => [r.key, r.value])) }
}
