// 审计日志的筛选（DESIGN.md「工具栏与筛选」）：固定选项用下拉，名称、编号、动作这类文字条件收进工具栏的“更多筛选”。
import { SearchInput, type FilterDef, type MoreField } from '@/kit'
import { msg } from '@/i18n'
import { statusOptions } from '@/lib/status'
import L from './messages.json'

type Values = Record<string, string | undefined>
type Change = (next: Values) => void

export function dropdowns(values: Values, change: Change): FilterDef[] {
  return [
    {
      key: 'outcome',
      label: msg.audit.outcome,
      value: values.outcome,
      onChange: (outcome) => change({ outcome }),
      options: statusOptions('auditOutcome', ['success', 'failure', 'denied']),
    },
    {
      key: 'actorType',
      label: L.actorType,
      value: values.actorType,
      onChange: (actorType) => change({ actorType }),
      options: Object.entries(msg.audit.actorType).map(([value, label]) => ({ value, label })),
    },
  ]
}

export function textFields(values: Values, change: Change): MoreField[] {
  return (['actor', 'resourceType', 'object', 'action'] as const).map((key) => ({
    key,
    label: L[key],
    active: !!values[key],
    node: (
      <SearchInput
        width="100%"
        value={values[key] ?? ''}
        placeholder={L[key]}
        onChange={(v) => change({ [key]: v.trim() })}
      />
    ),
  }))
}
