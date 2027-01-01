import type { ParamHistoryEntry } from './api'
import { msg } from '@/i18n'
import type { FieldError } from '@/lib/request/errors'
import { formatSpecQuantity, specParts } from './util'
import L from './planMessages.json'

const P = msg.delivery.params
export const quantities = [
  {
    name: 'cpuAmt',
    unit: 'cpuUnit',
    label: P.specCpuApply,
    brief: P.specCpu,
    initial: 'm',
    key: 'cpu',
  },
  {
    name: 'cpuLimitAmt',
    unit: 'cpuLimitUnit',
    label: P.specCpuLimit,
    brief: P.specCpuLimit,
    initial: 'core',
    key: 'cpuLimit',
  },
  {
    name: 'memAmt',
    unit: 'memUnit',
    label: P.specMemApply,
    brief: P.specMem,
    initial: 'Gi',
    key: 'memory',
  },
  {
    name: 'memLimitAmt',
    unit: 'memLimitUnit',
    label: P.specMemLimit,
    brief: P.specMemLimit,
    initial: 'Gi',
    key: 'memoryLimit',
  },
] as const
type Quantity = (typeof quantities)[number]
type Spec = Record<string, string>
export type SpecValues = Record<Quantity['name'], string | null> & Record<Quantity['unit'], string>
export type SpecErrors = Partial<Record<Quantity['name'], string[]>>

export function readSpec(spec: Spec) {
  const values = {} as SpecValues
  for (const f of quantities) {
    const { amount, unit } = specParts(spec[f.key], f.initial)
    values[f.name] = amount
    values[f.unit] = unit
  }
  return values
}

function validate(amount: string, unit: string, field: Quantity) {
  if (/^-|^0+(?:\.0*)?$/.test(amount)) return L.notPositive
  if (unit === 'm' && !/^[1-9]\d*$/.test(amount)) return L.integer
  const units = field.initial === 'Gi' ? ['Mi', 'Gi'] : ['m', 'core']
  if (
    !units.includes(unit) ||
    !/^(?:[1-9]\d*(?:\.\d+)?|0\.\d+)$/.test(amount) ||
    formatSpecQuantity(amount, unit).length > 64
  )
    return L.invalidQuantity
}

export function writeSpec(original: Spec, values: SpecValues) {
  const initial = readSpec(original)
  const spec = { ...original }
  const errors: SpecErrors = {}
  let changed = false
  for (const f of quantities) {
    const amount = values[f.name] ?? ''
    const unit = values[f.unit]
    if (amount) {
      const issue = validate(amount, unit, f)
      if (issue) {
        errors[f.name] = [issue]
        continue
      }
    }
    if (amount === (initial[f.name] ?? '') && (!amount || unit === initial[f.unit])) continue
    changed = true
    if (amount) spec[f.key] = formatSpecQuantity(amount, unit)
    else delete spec[f.key]
  }
  return { spec, errors, changed }
}

/** 单位在界面上的写法，编辑和摘要同一套 */
export const UNIT_NAMES: Record<string, string> = {
  m: P.unitMilli,
  core: P.unitCore,
  Mi: 'MiB',
  Gi: 'GiB',
}

// Count in the submitted unit. Multiplying decimal strings avoids rounding a
// fractional core or MiB amount before summing a service's replicas.
function total(value: string, replicas: number) {
  const m = /^(\d+)(?:\.(\d+))?(m|Mi|Gi)?$/.exec(value.trim())
  if (!m || value.length > 64) return msg.common.empty
  const fraction = m[2] ?? ''
  const n = String(BigInt(m[1] + fraction) * BigInt(replicas)).padStart(fraction.length + 1, '0')
  const amount = fraction
    ? (n.slice(0, -fraction.length) + '.' + n.slice(-fraction.length)).replace(/\.?0+$/, '')
    : n
  return amount + ' ' + UNIT_NAMES[m[3] ?? 'core']
}

export function resourceSummary(spec: Record<string, unknown> | undefined, replicas = 1) {
  if (!spec || !Number.isSafeInteger(replicas) || replicas < 1) return ''
  return quantities
    .flatMap((f) => {
      const v = spec[f.key]
      return typeof v === 'string' && v.trim() ? [f.brief + ' ' + total(v, replicas)] : []
    })
    .join(msg.common.titleSep)
}

export function revisionValue(raw?: string) {
  if (!raw) return
  try {
    const { replicas, spec } = JSON.parse(raw)
    if (
      !Number.isSafeInteger(replicas) ||
      replicas < 1 ||
      replicas > 256 ||
      !spec ||
      Array.isArray(spec) ||
      typeof spec !== 'object'
    )
      return
    for (const [key, value] of Object.entries(spec)) {
      const f = quantities.find((q) => q.key === key)
      if (!f || typeof value !== 'string') return
      const { amount, unit } = specParts(value, f.initial)
      if (!amount || validate(amount, unit, f)) return
    }
    return { replicas: replicas as number, spec: spec as Spec }
  } catch {
    return
  }
}

export function revisionLabel(raw?: string) {
  const value = revisionValue(raw)
  if (!value) return
  return (
    P.replicas +
    ' ' +
    value.replicas +
    msg.common.titleSep +
    (resourceSummary(value.spec) || L.versionDefaults)
  )
}

export function specRevisions(
  rows: ParamHistoryEntry[],
  env: string,
  product: string,
  service: string,
) {
  return rows.flatMap((row) => {
    if (
      row.envId !== env ||
      row.product !== product ||
      row.scope !== 'service' ||
      row.serviceName !== service ||
      row.category !== 'spec' ||
      row.paramKey !== L.resourceKey ||
      row.sensitive ||
      !row.id ||
      !row.createdAt
    )
      return []
    const value = revisionValue(row.newValue)
    return value ? [{ ...value, id: row.id, createdAt: row.createdAt }] : []
  })
}

export function specErrors(fields: FieldError[]) {
  const errors: SpecErrors = {}
  const other: string[] = []
  for (const { field, message } of fields) {
    const key = /^bindings\[0\]\.spec\.([a-zA-Z]+)$/.exec(field)?.[1]
    const f = quantities.find((q) => q.key === key)
    if (!f) {
      other.push(message)
      continue
    }
    ;(errors[f.name] ??= []).push(message)
  }
  return { errors, other }
}
