import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import type { RuleForm, submission } from './rules'
import L from './messages.json'
import { internalError } from '@/kit'

const before = ['name', 'priority', 'enabled', 'cidrsText', 'patternsText'] as const
const after = ['targetRegion', 'targetSecurityZone', 'targetTopologyNode', 'description'] as const
type Field = Exclude<keyof RuleForm, 'labels'>
type Path = Field | ['labels', number, 'key' | 'value']
export type Issue = { fields: { name: Path; errors: string[] }[]; top?: string; failure?: string }

export function fieldPaths(count: number) {
  const paths: Path[] = [...before]
  for (let i = 0; i < count; i++) paths.push(['labels', i, 'key'], ['labels', i, 'value'])
  return paths.concat(after)
}

function fieldText(name: Field, message: unknown) {
  switch (name) {
    case 'name':
      return message === L.required ? L.required : L.name
    case 'cidrsText':
      return message === L.missingCondition
        ? L.needCondition
        : message === L.cidrLimit
          ? L.limit
          : L.cidrs
    case 'patternsText':
      return message === L.patternLimit ? L.limit : L.patterns
    case 'targetRegion':
      return message === L.missingTarget ? msg.assets.topology.rules.needTarget : L.targetRegion
    default:
      return L[name]
  }
}

// Only the submitted positions and fixed form paths can address controls.
// A label key can include dots. Never use it as a form path or show raw server text.
export function feedback(error: unknown, sent: ReturnType<typeof submission>): Issue {
  const numbered = internalError(error)
  if (numbered) return { fields: [], failure: numbered.text }
  if (!isApiError(error) || error.status !== 422 || error.code !== 'VALIDATION_FAILED') {
    const failure = !isApiError(error)
      ? L.failed
      : error.status === 403 || error.status === 401
        ? L.denied
        : error.status === 404
          ? L.missing
          : error.kind === 'conflict'
            ? L.conflict
            : L.failed
    return { fields: [], failure }
  }

  const byPath = new Map<string, Set<string>>()
  const problems = new Set<string>()
  function add(name: Path, text: string) {
    const key = String(name)
    const errors = byPath.get(key) ?? new Set<string>()
    errors.add(text)
    byPath.set(key, errors)
  }

  const entries = error.details.fields
  for (const issue of Array.isArray(entries) ? entries : []) {
    const key = issue?.field
    if (typeof key !== 'string') {
      problems.add(L.other)
      continue
    }
    const list = /^(cidrs|hostnamePatterns)(?:\[(0|[1-9]\d*)\])?$/.exec(key)
    if (list) {
      const cidr = list[1] === 'cidrs'
      const name = cidr ? 'cidrsText' : 'patternsText'
      let prefix = ''
      if (list[2] !== undefined) {
        const row = (cidr ? sent.cidrs : sent.hostnamePatterns)[Number(list[2])]
        if (row === undefined) {
          problems.add(L.other)
          continue
        }
        prefix = L.line.replace('{n}', String(row)) + ' · '
      }
      add(name, prefix + fieldText(name, issue.message))
    } else if (key === 'labels' || key.startsWith('labels.')) {
      const i = key === 'labels' ? -1 : sent.keys.indexOf(key.slice(7))
      if (i < 0) problems.add(L.labelError)
      else if (issue.message === L.duplicateKey) add(['labels', i, 'key'], L.labelKeyError)
      else add(['labels', i, 'value'], L.labelValueError)
    } else if (key === 'id' || key === 'ruleId') problems.add(L.id)
    else {
      const name = [...before, ...after].find(
        (n) => n === key && n !== 'cidrsText' && n !== 'patternsText',
      )
      if (name) add(name, fieldText(name, issue.message))
      else problems.add(L.other)
    }
  }
  const fields = fieldPaths(sent.keys.length).flatMap((name) => {
    const errors = byPath.get(String(name))
    return errors ? [{ name, errors: [...errors] }] : []
  })
  if (!fields.length && !problems.size) problems.add(L.other)
  return { fields, top: [...problems].join(' ') || undefined }
}
