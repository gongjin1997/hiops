import type { ParamDefinition, ParamValueView } from './api'

// 旧版本接口可能只给出密文类型，或仍返回默认值。受保护的参数只保留设置状态。
export function parameterDisplay(
  definition: ParamDefinition,
  current?: ParamValueView,
  suggestion?: string,
) {
  const sensitive =
    !!current?.sensitive ||
    !!definition.sensitive ||
    definition.type?.trim().toLowerCase() === 'secret'
  const hasDefault = definition.hasDefault ?? !!definition.defaultValue
  if (sensitive) {
    return { sensitive, hasValue: current?.hasValue ?? hasDefault, value: '', suggested: false }
  }
  return {
    sensitive,
    hasValue: current?.hasValue ?? hasDefault,
    value: current?.value ?? suggestion ?? definition.defaultValue ?? '',
    suggested: !current && suggestion !== undefined,
  }
}
