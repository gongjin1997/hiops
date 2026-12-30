import type { ParamDefinition, ParamValueView, ProductVersion, SitePlanView } from './api'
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
  /** 必填又还没有值 */
  missing?: boolean
  source?: string
  generated?: boolean
  updatedAt?: string
}

const identity = (p: { scope: string; service?: string; key: string }) =>
  `${p.scope}:${p.service ?? ''}:${p.key}`

export function parameterRows(
  scope: ParameterRow['scope'],
  version: ProductVersion,
  plan: SitePlanView,
): ParameterRow[] {
  const saved = new Map(plan.parameters?.map((p) => [identity(p), p]))
  const suggested = new Map(plan.suggestions?.map((p) => [identity(p), p.value]))
  const rows: ParameterRow[] = []
  for (const d of version.parameters ?? []) {
    if (d.scope !== scope) continue
    const id = identity(d)
    const val = saved.get(id)
    const shown = parameterDisplay(d, val, suggested.get(id))
    rows.push({
      id,
      scope,
      service: d.service ?? '',
      key: d.key,
      updatedAt: val?.updatedAt,
      ...shown,
      missing: d.required && !shown.hasValue,
    })
  }
  // 还要填的排最前，其余按版本里的顺序
  rows.sort((a, b) => Number(b.missing) - Number(a.missing))
  if (scope === 'service') {
    // 直接选的主机排在分组成员前。同名版本参数仍按定义编辑。
    const names = new Set(version.services?.map((s) => s.name))
    for (const b of plan.bindings ?? []) {
      if (!names.has(b.serviceName)) continue
      const hosts = [...new Set([...(b.hosts ?? []), ...(b.groupHosts ?? [])])]
      const add = (field: string, key: string, value: string) =>
        rows.push({
          id: `planning:${field}:${b.serviceName}`,
          scope,
          service: b.serviceName,
          key,
          value,
          generated: true,
          updatedAt: b.updatedAt,
          sensitive: false,
          hasValue: !!value,
          source: P.generated,
        })
      if (hosts.length || b.dynamicGroupId) add('hosts', P.hosts, hosts.join(msg.common.listSep))
      if (b.port) add('port', P.port, String(b.port))
    }
  }
  return rows
}
