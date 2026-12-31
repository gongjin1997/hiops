import type { ParamSuggestion, ParamValueInput } from '@/api/schema'
import type { ParamDefinition, ParamValueView, SitePlanView } from './api'
import { msg } from '@/i18n'

const P = msg.delivery.params

export function parameterDisplay(
  d: ParamDefinition,
  current?: ParamValueView,
  suggestion?: ParamSuggestion,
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
  if (!current && suggestion?.value?.trim())
    return {
      sensitive,
      hasValue: false,
      value: suggestion.value,
      source: P.suggested,
      configSource: suggestion.configSource,
    }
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
  configSource?: ParamSuggestion['configSource']
  updatedAt?: string
}

const identity = (p: { scope: string; service?: string; key: string }) =>
  `${p.scope}:${p.service ?? ''}:${p.key}`

export function parameterRows(plan: SitePlanView, scope?: ParameterRow['scope']): ParameterRow[] {
  const saved = new Map(plan.parameters?.map((p) => [identity(p), p]))
  const suggested = new Map(plan.suggestions?.map((p) => [identity(p), p]))
  const rows: ParameterRow[] = []
  for (const d of plan.definitions ?? []) {
    if (scope && d.scope !== scope) continue
    const id = identity(d)
    const val = saved.get(id)
    rows.push({
      id,
      scope: d.scope,
      service: d.service ?? '',
      key: d.key,
      updatedAt: val?.updatedAt,
      ...parameterDisplay(d, val, suggested.get(id)),
    })
  }
  return rows
}

// 主动改写按手填保存，采用建议时只提交来源，值由服务端校验后读取。
export function parameterInput(row: ParameterRow, value: string): ParamValueInput {
  const { key, scope, service, sensitive, configSource } = row
  if (configSource && !sensitive && value === row.value)
    return { key, scope, service, configSource }
  return { key, scope, service, sensitive, value }
}
