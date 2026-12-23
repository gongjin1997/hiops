import { isApiError } from '@/lib/request/errors'
import L from './messages.json'
import { internalError } from '@/kit'

export const fields = ['name', 'parentId', 'level', 'hostIds', 'description'] as const
type Field = (typeof fields)[number]
export type Problem = {
  message?: string
  fields?: { name: Field; errors: string[] }[]
  locked?: boolean
  uncertain?: boolean
}

function fieldText(name: Field, index: string | undefined, message: unknown) {
  if (name === 'parentId') return L.parentError
  if (name === 'hostIds')
    return index === undefined ? L.hostError : L.hostIndex.replace('{n}', String(Number(index) + 1))
  if (name === 'name' && message === L.required) return L.required
  return L.invalid
}

export function problemFor(error: unknown): Problem {
  if (isApiError(error)) {
    if (error.status === 401 || error.status === 403) return { locked: true, message: L.denied }
    if (error.status === 404 || error.status === 409) return { locked: true, message: L.changed }
    if (error.status === 422 && error.code === 'VALIDATION_FAILED') {
      const entries = error.details.fields
      const errors = new Map<Field, Set<string>>()
      let other = false
      for (const item of Array.isArray(entries) ? entries : []) {
        const path = item?.field
        const match = typeof path === 'string' && /^hostIds\[(\d{1,6})\]$/.exec(path)
        const name = match ? 'hostIds' : fields.find((field) => field === path)
        if (!name) {
          other = true
          continue
        }
        const messages = errors.get(name) ?? new Set<string>()
        messages.add(fieldText(name, match ? match[1] : undefined, item.message))
        errors.set(name, messages)
      }
      const mapped = fields.flatMap((name) => {
        const messages = errors.get(name)
        return messages ? [{ name, errors: [...messages] }] : []
      })
      return {
        fields: mapped,
        locked: mapped.length === 1 && errors.has('parentId'),
        message: other || !mapped.length ? L.invalidForm : undefined,
      }
    }
    if (error.status >= 400 && error.status < 500 && error.status !== 408)
      return { message: L.invalidForm }
  }
  return { locked: true, uncertain: true, message: internalError(error)?.text ?? L.uncertain }
}
