import type { StackParameterItem, StackParameterPreview } from '@/api/schema'
import type { stackValues } from '../parameters'
import M from './messages.json'

export type Mode = 'template' | 'config' | 'labels'
export type Preview = { revision: string; items: Map<string, StackParameterItem> }

export function readPreview(raw: StackParameterPreview, templateRevision: string): Preview {
  if (
    !templateRevision ||
    raw.templateRevision !== templateRevision ||
    !raw.parameterSourceRevision?.trim()
  )
    throw new Error(M.failed)
  return {
    revision: raw.parameterSourceRevision,
    items: new Map(raw.items.map((item) => [item.key, item])),
  }
}

export function sourceName(item?: StackParameterItem) {
  if (!item || (item.issue && item.source !== 'conflict')) return M.unknown
  if (item.source === 'label') return M.label + ' · ' + item.labelName
  return M[item.source]
}

type Rows = ReturnType<typeof stackValues>['rows']
export function displayRows(rows: Rows, preview?: Preview): Rows {
  return rows.map((row) => {
    if (row.override === '') return { ...row, resolved: undefined, missing: true, invalid: true }
    if (row.override !== undefined) return row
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
