import type { ScriptRecord } from '@/api/schema'
import { readRows, type Row } from './declarations'
import L from './messages.json'

export type Declaration = { fields: Row[]; error?: string }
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
export function scriptRules(rules: Record<string, string> = {}) {
  return Object.fromEntries(Object.entries(rules).filter(([name]) => !builtins.has(name)))
}

export function declaration(script: ScriptRecord, env: string): Declaration {
  const rows = readRows(script, env)
  const invalid = { fields: [], error: L.invalid }
  if (
    !rows ||
    script.status !== 'approved' ||
    script.digestMismatch ||
    typeof script.sha256 !== 'string' ||
    !/^[a-f0-9]{64}$/i.test(script.sha256) ||
    (script.executeUser && script.executeUser.trim() !== script.executeUser) ||
    (script.approvedSha256 !== undefined && script.approvedSha256 !== script.sha256)
  )
    return invalid
  const fields = rows.filter((r) => !builtins.has(r.name))
  if (fields.some(({ name }) => reserved.has(name) || /^(?:LD_|PYTHON)/.test(name)))
    return { fields: [], error: L.reserved }
  if (fields.some(({ name }) => sensitive.test(name.replaceAll('_', ''))))
    return { fields: [], error: L.protected }
  return { fields }
}

export function identity(s?: ScriptRecord) {
  return (
    s &&
    JSON.stringify([
      s.id,
      s.envId,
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
    ])
  )
}
