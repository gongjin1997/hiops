import type { ScriptSummary } from '@/api/schema'
import { readRows, type Row } from './declarations'
import L from './messages.json'

export type Declaration = { fields: Row[]; error?: string }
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
export function scriptRules({ paramRules = {}, platformParams }: ScriptSummary) {
  const builtins = new Set(platformParams)
  return Object.fromEntries(Object.entries(paramRules).filter(([name]) => !builtins.has(name)))
}

export function declaration(script: ScriptSummary, env: string): Declaration {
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
  const rules = scriptRules(script)
  const fields = rows.filter((r) => Object.hasOwn(rules, r.name))
  if (fields.some(({ name }) => reserved.has(name) || /^(?:LD_|PYTHON)/.test(name)))
    return { fields: [], error: L.reserved }
  if (fields.some(({ name }) => sensitive.test(name.replaceAll('_', ''))))
    return { fields: [], error: L.protected }
  return { fields }
}

export function identity(s?: ScriptSummary) {
  return (
    s &&
    JSON.stringify([
      s.id,
      s.envId,
      s.revision,
      s.updatedAt,
      s.sha256,
      s.sizeBytes,
      s.approvedSha256,
      s.status,
      s.digestMismatch,
      s.scriptName,
      s.scriptDesc,
      s.type,
      s.executeUser,
      s.paramRules,
      s.platformParams,
      s.optionalParams,
      s.grade,
    ])
  )
}
