import L from './messages.json'

export type Ownership = { application?: string }

// 没写应用的配置文件，环境里的应用都能用。绑定值不合规时报错，不能当成没写。
export function applicationOf(row: { application?: string }): string | undefined {
  const value = row.application
  if (value === undefined) return undefined
  if (typeof value !== 'string' || !value || value !== value.trim() || /\p{Cc}/u.test(value))
    throw new Error(L.invalid)
  return value
}
export function sameOwner(a: Ownership, b: Ownership) {
  return applicationOf(a) === applicationOf(b)
}
export function eligible(row: Ownership, application: string) {
  const owner = applicationOf(row)
  return !!application && (owner === undefined || owner === application)
}
export function ownerLabel(file: Ownership) {
  return applicationOf(file) ?? L.unassigned
}
