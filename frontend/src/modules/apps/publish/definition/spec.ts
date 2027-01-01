import { isAlias, isNode, isPair, isScalar, parseDocument, stringify, visit } from 'yaml'
import type { FlowStepSpec, FlowTemplateSpec } from '@/api/schema'
import { utf8Bytes } from '@/lib/utf8'
import { graphOK, issue } from '../deploySteps/model'
import { validKind } from '../software/model'
import L from './messages.json'

function fields(v: unknown, allowed: string[]): v is Record<string, unknown> {
  return (
    !!v &&
    typeof v === 'object' &&
    !Array.isArray(v) &&
    Object.keys(v).every((k) => allowed.includes(k))
  )
}

function step(value: unknown, index: number): FlowStepSpec {
  const at = (text: string) => new Error(text.replace('{n}', String(index + 1)))
  if (
    !fields(value, ['key', 'kind', 'after', 'foundation', 'release']) ||
    typeof value.key !== 'string' ||
    value.key !== value.key.trim() ||
    typeof value.kind !== 'string' ||
    (value.after !== undefined &&
      (!Array.isArray(value.after) || value.after.some((k) => typeof k !== 'string'))) ||
    ('release' in value && value.kind !== 'deploy') ||
    ('foundation' in value && value.kind !== 'foundation')
  )
    throw at(L.structure)
  const s = { ...value, after: value.after ?? [] } as FlowStepSpec
  if (!validKind(s))
    throw at(s.kind === 'foundation' ? L.software : s.kind === 'deploy' ? L.release : L.structure)
  if (
    s.release &&
    (typeof s.release.application !== 'string' ||
      typeof s.release.artifactId !== 'string' ||
      (s.release.configVersionId !== undefined && typeof s.release.configVersionId !== 'string') ||
      issue(s.release))
  )
    throw at(L.release)
  return s
}

// Use the API definition itself. A portable document never contains the
// chosen environment, run bindings, preview digest or generated stack IDs.
export function parseDefinition(text: string, fixed?: string): FlowTemplateSpec {
  const doc = parseDocument(text, {
    strict: true,
    uniqueKeys: true,
    prettyErrors: false,
    merge: false,
    schema: 'core',
  })
  const error = doc.errors[0] ?? doc.warnings[0]
  if (error)
    throw new Error(
      error.pos[0] < 0
        ? L.invalid
        : L.syntax.replace('{n}', String(text.slice(0, error.pos[0]).split('\n').length)),
    )
  visit(doc, (_, node, path) => {
    if (
      path.length > 24 ||
      isAlias(node) ||
      (isNode(node) && (node.tag || node.anchor)) ||
      (isPair(node) &&
        (!isScalar(node.key) || typeof node.key.value !== 'string' || node.key.value === '<<'))
    )
      throw new Error(L.plain)
  })
  const raw: unknown = doc.toJS({ maxAliasCount: 0 })
  if (
    !fields(raw, ['name', 'steps']) ||
    typeof raw.name !== 'string' ||
    !raw.name.trim() ||
    utf8Bytes(raw.name.trim()) > 150 ||
    !Array.isArray(raw.steps)
  )
    throw new Error(L.schema)
  const name = raw.name.trim()
  if (fixed !== undefined && name !== fixed) throw new Error(L.fixed)
  const steps = raw.steps.map(step)
  if (!graphOK(steps)) throw new Error(L.graph)
  return { name, steps }
}

export function definitionText(spec: FlowTemplateSpec, format: 'yaml' | 'json' = 'yaml') {
  const body = {
    name: spec.name,
    steps: spec.steps.map(({ key, kind, after, foundation, release }) => ({
      key,
      kind,
      after: after?.length ? after : undefined,
      foundation,
      release,
    })),
  }
  return format === 'json'
    ? JSON.stringify(body, null, 2) + '\n'
    : stringify(body, { lineWidth: 0, aliasDuplicateObjects: false })
}
