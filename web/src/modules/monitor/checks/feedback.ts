import { isApiError } from '@/lib/request/errors'
import { configFields, type CheckFormValues, type CheckKind } from './definition'
import L from './messages.json'
import { internalError } from '@/kit'

type Field = keyof CheckFormValues
const before = ['name', 'status', 'checkType', 'executor'] as const
const after = [
  'periodSeconds',
  'timeoutSeconds',
  'alertAfterFailures',
  'attempts',
  'intervalSeconds',
  'passThresholdPercent',
] as const
const labels = {
  ...L.fields,
  targetHosts: L.invalidTargets,
  expectStatusMin: L.httpRange,
  expectStatusMax: L.httpRange,
}

export function checkIssues(kind: CheckKind, error: unknown, targetsVisible = false) {
  const fields = new Map<Field, string[]>()
  const hidden = new Set<string>()
  let failure: string | undefined
  const config = Object.hasOwn(configFields, kind) ? configFields[kind] : []
  const order: Field[] = [...before, ...config, ...after]
  if (targetsVisible) order.splice(before.length, 0, 'targetHosts')
  const internal = internalError(error)
  if (internal) failure = internal.text
  else if (isApiError(error) && error.status === 422 && error.code === 'VALIDATION_FAILED') {
    // Flatten only known config keys currently on screen. Neither server text
    // nor arbitrary field paths (which may contain argument names) are rendered.
    const entries = error.details.fields
    for (const entry of Array.isArray(entries) ? entries : []) {
      const path = entry?.field
      const field = order.find((key) =>
        key === 'targetHosts'
          ? typeof path === 'string' && /^config\.targetHosts(?:\[\d+\])?$/.test(path)
          : (config.some((c) => c === key) ? 'config.' + key : key) === path,
      )
      if (field) {
        const message = entry.message === L.noNul ? L.noNul : labels[field]
        const errors = fields.get(field) ?? []
        if (!errors.includes(message)) errors.push(message)
        fields.set(field, errors)
        continue
      }
      const index =
        typeof path === 'string' && /^config\.targetHosts\[(0|[1-9]\d{0,6})\]$/.exec(path)
      const label = index
        ? L.targetIndex.replace('{n}', String(Number(index[1]) + 1))
        : typeof path === 'string' && Object.hasOwn(L.hidden, path)
          ? L.hidden[path as keyof typeof L.hidden]
          : ''
      hidden.add(label ? L.hiddenIssue.replace('{field}', label) : L.unmatched)
    }
    if (!fields.size && !hidden.size) hidden.add(L.unmatched)
  } else if (isApiError(error) && [401, 403].includes(error.status)) failure = L.denied
  else if (isApiError(error) && error.status === 404) failure = L.missing
  else if (isApiError(error) && error.status === 400) failure = L.badRequest
  else if (isApiError(error) && error.kind === 'conflict') failure = L.conflict
  else failure = L.failed
  const first = order.find((key) => fields.has(key))
  const focus =
    first === 'executor' && (kind === 'process' || kind === 'script') ? 'checkType' : first
  return { fields, focus, summary: Array.from(hidden).join(' '), failure }
}
