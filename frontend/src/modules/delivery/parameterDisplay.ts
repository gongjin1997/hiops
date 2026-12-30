import type { ParamDefinition, ParamValueView, SitePlanView } from './api'
import { msg } from '@/i18n'

const P = msg.delivery.params

export function parameterDisplay(
  d: ParamDefinition,
  current?: ParamValueView,
  suggestion?: string,
) {
  const sensitive = !!(
    current?.sensitive ||
    d.sensitive ||
    d.type?.trim().toLowerCase() === 'secret'
  )
  if (sensitive)
    return {
      sensitive,
      hasValue: !!(current?.hasValue || d.hasDefault),
      value: '',
      source: undefined,
    }
  if (current?.value?.trim())
    return { sensitive, hasValue: true, value: current.value, source: undefined }
  if (!current && suggestion?.trim())
    return { sensitive, hasValue: false, value: suggestion, source: P.suggested }
  const value = d.defaultValue?.trim() ? d.defaultValue : ''
  return { sensitive, hasValue: !!value, value, source: value ? P.versionDefault : undefined }
}

export interface ParameterRow {
  id: string
  scope: ParamDefinition['scope']
  service: string
  key: string
  value: string
  sensitive: boolean
  hasValue: boolean
  source?: string
  updatedAt?: string
}

const identity = (p: { scope: string; service?: string; key: string }) =>
  `${p.scope}:${p.service ?? ''}:${p.key}`

export function parameterRows(scope: ParameterRow['scope'], plan: SitePlanView): ParameterRow[] {
  const saved = new Map(plan.parameters?.map((p) => [identity(p), p]))
  const suggested = new Map(plan.suggestions?.map((p) => [identity(p), p.value]))
  const rows: ParameterRow[] = []
  for (const d of plan.definitions ?? []) {
    if (d.scope !== scope) continue
    const id = identity(d)
    const val = saved.get(id)
    rows.push({
      id,
      scope,
      service: d.service ?? '',
      key: d.key,
      updatedAt: val?.updatedAt,
      ...parameterDisplay(d, val, suggested.get(id)),
    })
  }
  return rows
}
