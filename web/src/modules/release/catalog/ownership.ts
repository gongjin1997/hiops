import L from './messages.json'

export type Ownership = { application?: string; environment: string }

// Only absence means a legacy unassigned file. A malformed binding must never broaden eligibility.
export function applicationOf(row: { application?: string }): string | undefined {
  const value = row.application
  if (value === undefined) return undefined
  if (typeof value !== 'string' || !value || value !== value.trim() || /\p{Cc}/u.test(value))
    throw new Error(L.invalid)
  return value
}
export function sameOwner(a: Ownership, b: Ownership) {
  return a.environment === b.environment && applicationOf(a) === applicationOf(b)
}
export function eligible(row: Ownership, application: string, target: string) {
  const owner = applicationOf(row)
  return (
    !!target &&
    !!application &&
    row.environment === target &&
    (owner === undefined || owner === application)
  )
}
export function ownerLabel(file: Ownership) {
  return applicationOf(file) ?? L.unassigned
}
