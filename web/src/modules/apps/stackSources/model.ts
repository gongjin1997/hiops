import type { DeployTemplate, TemplateParam } from '../api'
import { booleanValue, paramKind, type stackValues } from '../parameters'
import { inScope } from '../stackTemplates/requests'
import M from './messages.json'

export type Mode = 'template' | 'global' | 'labels'
export type Label = { id: string; name: string }
export type PreviewRequest = {
  templateId: string
  templateVersion: string
  templateRevision: string
  configLabelIds: string[]
  manualKeys: string[]
}
type Source = 'manual' | 'label' | 'global' | 'default' | 'missing' | 'conflict'
export type Item = {
  source: Source
  missing: boolean
  value?: string
  labelName?: string
  issue?: string
}
export type Preview = { revision: string; items: Map<string, Item> }

export const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === 'object' && !Array.isArray(v)
export const protectedData = (v: Record<string, unknown>) =>
  ['sensitive', 'encrypted', 'protected'].some((k) => k in v && v[k] !== false) ||
  ['secretValue', 'secretEncB64', 'ciphertext', 'plainValue'].some((k) => k in v)
const sameKeys = (raw: unknown, keys: string[]) =>
  raw === undefined ||
  (Array.isArray(raw) &&
    raw.length === keys.length &&
    new Set(raw).size === raw.length &&
    keys.every((k) => raw.includes(k)))
const invalid = (): never => {
  throw new Error(M.invalid)
}
const nonEmpty = (v: unknown): v is string => typeof v === 'string' && !!v.trim()

// 只保留与本次声明、手填键集及授权来源一一对应的展示数据。候选名称来自已经选定的标签。
export function readPreview(
  raw: unknown,
  request: PreviewRequest,
  defs: TemplateParam[],
  labels: Label[],
  env: string,
  app: string | undefined,
): Preview {
  if (
    !record(raw) ||
    !inScope(raw, env, app) ||
    protectedData(raw) ||
    !sameKeys(raw.manualKeys, request.manualKeys) ||
    !sameKeys(raw.configLabelIds, request.configLabelIds) ||
    raw.templateRevision !== request.templateRevision ||
    !nonEmpty(raw.parameterSourceRevision) ||
    (raw.templateId !== undefined && raw.templateId !== request.templateId) ||
    (raw.templateVersion !== undefined && raw.templateVersion !== request.templateVersion) ||
    !Array.isArray(raw.items) ||
    raw.items.length !== defs.length
  )
    return invalid()
  const byKey = new Map(defs.map((d) => [d.key, d]))
  const items = new Map<string, Item>()
  for (const r of raw.items) {
    if (
      !record(r) ||
      !inScope(r, env, app) ||
      !nonEmpty(r.key) ||
      items.has(r.key) ||
      typeof r.missing !== 'boolean' ||
      typeof r.type !== 'string'
    )
      return invalid()
    const def = byKey.get(r.key)
    if (!def || !r.type || paramKind(def) !== paramKind({ key: r.key, type: r.type }))
      return invalid()
    const manual = request.manualKeys.includes(r.key)
    const source = r.source
    if (
      (r.issue !== undefined && typeof r.issue !== 'string') ||
      (source === 'manual' && !manual) ||
      (manual && source !== 'manual' && source !== 'conflict')
    )
      return invalid()
    const issue = nonEmpty(r.issue) ? r.issue : undefined
    if (source === 'manual') {
      if (r.missing || r.value !== undefined || issue || protectedData(r) || def.sensitive)
        return invalid()
      items.set(r.key, { source, missing: false })
      continue
    }
    if (source === 'conflict' || source === 'missing') {
      if (!r.missing || r.value !== undefined || (protectedData(r) && !issue)) return invalid()
      items.set(r.key, {
        source,
        missing: true,
        issue: issue || (source === 'conflict' ? M.field : undefined),
      })
      continue
    }
    if (source !== 'label' && source !== 'global' && source !== 'default') return invalid()
    const label = labels.find((l) => l.id === r.labelId)
    if (
      (source === 'global' && request.configLabelIds.length > 0) ||
      (source === 'label' &&
        (!label ||
          !request.configLabelIds.includes(label.id) ||
          (r.labelName !== undefined && r.labelName !== label.name)))
    )
      return invalid()
    if (issue && r.value === undefined) {
      items.set(r.key, { source, missing: true, issue })
      continue
    }
    if (
      r.missing ||
      issue ||
      protectedData(r) ||
      def.sensitive ||
      paramKind(def) === 'secret' ||
      typeof r.value !== 'string' ||
      !r.value ||
      (paramKind(def) === 'bool' && !booleanValue(r.value))
    )
      return invalid()
    items.set(r.key, {
      source,
      value: r.value,
      missing: false,
      labelName: source === 'label' ? label?.name : undefined,
    })
  }
  return { revision: raw.parameterSourceRevision, items }
}

export function sourceName(item?: Item) {
  if (!item) return M.unknown
  if (item.issue && item.source !== 'conflict') return M.unknown
  if (item.source === 'label') return M.label + ' · ' + item.labelName
  return M[item.source]
}

type Rows = ReturnType<typeof stackValues>['rows']
export function displayRows(rows: Rows, preview?: Preview): Rows {
  return rows.map((row) => {
    if (row.override) return row
    const item = preview?.items.get(row.param.key)
    return {
      ...row,
      value: item?.value,
      resolved: item?.value,
      missing: item?.missing ?? true,
      invalid: !!item?.issue,
    }
  })
}

export function manualInputs(template: DeployTemplate, inputs: Record<string, string>) {
  const types = new Map(template.parameters.map((p) => [p.key, paramKind(p)]))
  return Object.fromEntries(
    Object.entries(inputs).map(([key, value]) => [
      key,
      types.get(key) === 'bool' ? value === 'true' : value,
    ]),
  )
}
