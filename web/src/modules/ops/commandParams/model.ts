import type { OpsScript } from '../api'
import { readRows, size, type Row } from '../scriptParams/declarations'
import L from './messages.json'

export type Declaration = { fields: Row[]; error?: string }
export type Problem = { message?: string; fields?: string[]; reload?: boolean; denied?: boolean }
const builtins = new Set([
  'HIOPS_ACTION',
  'HIOPS_SERVICE',
  'HIOPS_VERSION',
  'HIOPS_FROM_VERSION',
  'HIOPS_HOST',
  'HIOPS_ARTIFACT_DIR',
])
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
const sensitive =
  /password|passwd|passphrase|secret|privatekey|accesskey|apikey|authorization|credential|token|kubeconfig|^pwd$/i
const credentialText =
  /-----BEGIN [A-Z ]*PRIVATE KEY-----|^\s*Bearer\s+\S+|:\/\/[^\s/:]+:[^\s/@]+@/i
type Registered = OpsScript & {
  envId?: string
  environmentId?: string
  approvedSha256?: string
  revision?: number
}

export function declaration(script: Registered, env: string, app: string): Declaration {
  const rows = readRows(script, app)
  const invalid = { fields: [], error: L.invalid }
  if (
    !rows ||
    script.status !== 'approved' ||
    script.digestMismatch ||
    ![script.envId, script.environmentId].every((id) => id === undefined || id === env) ||
    typeof script.sha256 !== 'string' ||
    !script.sha256.trim() ||
    (script.approvedSha256 !== undefined && script.approvedSha256 !== script.sha256)
  )
    return invalid
  const fields = rows.filter((r) => !builtins.has(r.name))
  if (
    fields.length &&
    (!/^[a-f0-9]{64}$/i.test(script.sha256) ||
      (script.executeUser && script.executeUser.trim() !== script.executeUser))
  )
    return invalid
  if (fields.some(({ name }) => reserved.has(name) || /^(?:LD_|PYTHON)/.test(name)))
    return { fields: [], error: L.reserved }
  if (fields.some(({ name }) => sensitive.test(name.replaceAll('_', ''))))
    return { fields: [], error: L.protected }
  return { fields }
}

export function identity(s?: Registered) {
  return (
    s &&
    JSON.stringify([
      s.id,
      s.appId,
      s.envId,
      s.environmentId,
      s.revision,
      s.updatedAt,
      s.sha256,
      s.approvedSha256,
      s.status,
      s.digestMismatch,
      s.scriptName,
      s.type,
      s.executeUser,
      s.paramRules,
      s.grade,
      s.outputs,
    ])
  )
}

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
