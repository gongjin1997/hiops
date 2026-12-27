import { bytes, control, protectedUrl, sensitiveKey } from '../../apiStep/rules'
import { credential } from '../http/model'
import L from './messages.json'

type Config = Record<string, unknown>
export type Script = {
  id: string
  name: string
  digest: string
  kind: string
  user: string
  keys: string[]
}
export type Argument = { key: string; value?: string }
const object = (v: unknown): v is Config => !!v && typeof v === 'object' && !Array.isArray(v)
const reserved = new Set([
  'PATH',
  'IFS',
  'ENV',
  'BASH_ENV',
  'SHELLOPTS',
  'BASHOPTS',
  'CDPATH',
  'GCONV_PATH',
  'LC_ALL',
  'LANG',
  'LOCPATH',
  'NLSPATH',
  'TMPDIR',
])
const keyAllowed = (key: string) =>
  /^[a-zA-Z_][a-zA-Z0-9_]{0,63}$/.test(key) &&
  !reserved.has(key) &&
  !/^(LD_|PYTHON)/.test(key) &&
  !sensitiveKey(key) &&
  !/(^|_)(auth|signature|session(id)?|jwt|bearer)($|_)/i.test(key)
export const sensitive = (v: string) => credential(v) || protectedUrl(v)
const text = (v: unknown): v is string => typeof v === 'string' && !/[\0\p{Cs}]/u.test(v)
const identifier = (v: unknown): v is string =>
  text(v) && !!v.trim() && !control(v) && !sensitive(v)
const kind = (type: unknown) =>
  type === 'shell' || type === 'sh'
    ? 'shell'
    : type === 'python' || type === 'python3'
      ? 'python'
      : undefined
const account = (user: unknown) => typeof user === 'string' && /^[a-zA-Z0-9._-]{0,32}$/.test(user)
const digest = (v: unknown): v is string => typeof v === 'string' && /^[a-f0-9]{64}$/i.test(v)
const validExit = (code: unknown) =>
  typeof code === 'number' && Number.isInteger(code) && code >= 0 && code <= 255

function declaration(value: unknown) {
  if (!object(value)) return
  const keys = Object.keys(value).sort()
  if (
    keys.length > 64 ||
    keys.some((k) => {
      const expr = value[k]
      return !keyAllowed(k) || !text(expr) || !expr.length || bytes(expr) > 256
    })
  )
    return
  return keys
}

// 节点用类型、摘要和账号匹配签名登记。未绑定的账号可匹配任意账号。
// 同账号同摘要的多份登记由服务端去重，规则不一致时无法仅凭编号推断生效规则。
export function catalog(items: unknown[], env: string, app: string): Script[] {
  const seen = new Set<unknown>()
  const repeated = new Set<unknown>()
  const groups = new Map<string, Map<string, string>>()
  const ambiguous = new Set<string>()
  const results: Script[] = []
  for (const r of items) {
    if (!object(r)) continue
    if (seen.has(r.id)) repeated.add(r.id)
    seen.add(r.id)
    if (
      !env ||
      !app ||
      r.appId !== app ||
      [r.envId, r.environmentId].some((e) => e !== undefined && e !== env) ||
      r.status !== 'approved' ||
      (r.scriptStatus !== undefined && r.scriptStatus !== r.status) ||
      (r.digestMismatch !== undefined && r.digestMismatch !== false) ||
      !digest(r.sha256)
    )
      continue
    const hash = r.sha256.toLowerCase()
    if (
      r.approvedSha256 !== undefined &&
      (!digest(r.approvedSha256) || r.approvedSha256.toLowerCase() !== hash)
    )
      continue
    const type = kind(r.type)
    const user = r.executeUser === undefined ? '' : r.executeUser
    if (!type || !account(user) || typeof user !== 'string') continue
    const keys = declaration(r.paramRules)
    const group = type + hash
    const users = groups.get(group) ?? new Map<string, string>()
    groups.set(group, users)
    const rules = r.paramRules as Config
    const signature = keys ? JSON.stringify(keys.map((k) => [k, rules[k]])) : ''
    if (users.has(user) && users.get(user) !== signature) ambiguous.add(group + user)
    users.set(user, signature)
    if (
      !keys ||
      !identifier(r.id) ||
      r.id.trim() !== r.id ||
      bytes(r.id) > 128 ||
      !identifier(r.scriptName)
    )
      continue
    results.push({ id: r.id, name: r.scriptName, digest: hash, kind: type, user, keys })
  }
  return results.filter((s) => {
    const group = s.kind + s.digest
    const users = groups.get(group)
    return (
      !repeated.has(s.id) && !ambiguous.has(group + s.user) && !(users?.has('') && users.size > 1)
    )
  })
}

export function valueError(value: unknown) {
  if (value === undefined) return L.missing
  if (!text(value) || bytes(value) > 2048) return L.tooLong
  if (sensitive(value)) return L.sensitive
}

export function protectedScript(c: Config) {
  const args = c.scriptArgs
  return (
    [c.scriptId, c.scriptName].some((v) => v !== undefined && v !== '' && !identifier(v)) ||
    !!(c.scriptType && !kind(c.scriptType)) ||
    !!(c.scriptDigest && !digest(c.scriptDigest)) ||
    (c.executeUser !== undefined && !account(c.executeUser)) ||
    (args !== undefined &&
      (!object(args) ||
        Object.keys(args).length > 64 ||
        Object.entries(args).some(([key, value]) => !keyAllowed(key) || !!valueError(value))))
  )
}

export function problem(c: Config) {
  if (!c.scriptId && !c.scriptName && !c.scriptDigest) return L.need
  if (c.expectExitCode !== undefined && !validExit(c.expectExitCode)) return L.exitError
}

export function compatible(c: Config, s: Script) {
  return (
    c.scriptId === s.id &&
    (!c.scriptDigest || String(c.scriptDigest).toLowerCase() === s.digest) &&
    (!c.scriptType || kind(c.scriptType) === s.kind) &&
    (!c.executeUser || c.executeUser === s.user) &&
    (!c.scriptName || c.scriptName === s.name) &&
    Object.keys(c.scriptArgs ?? {}).every((key) => s.keys.includes(key))
  )
}

export function argumentsFor(c: Config, script: Script): Argument[] {
  const args = compatible(c, script) && object(c.scriptArgs) ? c.scriptArgs : {}
  return script.keys.map((key) => ({
    key,
    value: Object.hasOwn(args, key) ? (args[key] as string) : undefined,
  }))
}

export function encode(c: Config, script: Script, rows: Argument[], code: unknown) {
  if (
    protectedScript(c) ||
    !validExit(code) ||
    rows.length !== script.keys.length ||
    rows.length > 64 ||
    new Set(rows.map((a) => a.key)).size !== rows.length ||
    rows.some((a) => !script.keys.includes(a.key) || !keyAllowed(a.key) || valueError(a.value))
  )
    return
  const next = { ...c }
  if (!compatible(c, script)) {
    for (const k of ['scriptName', 'scriptType', 'scriptDigest', 'executeUser']) delete next[k]
  }
  if (script.user) next.executeUser = script.user
  return {
    ...next,
    scriptId: script.id,
    scriptArgs: Object.fromEntries(rows.map((a) => [a.key, a.value])),
    expectExitCode: code,
  }
}
