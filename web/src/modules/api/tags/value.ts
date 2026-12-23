import L from './messages.json'

// 与服务端 strings.TrimSpace 的 Unicode White_Space 范围一致。
export const trimTag = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')

export function validTag(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    !!trimTag(value) &&
    !/[\p{Cc}\p{Cs}]/u.test(trimTag(value)) &&
    new TextEncoder().encode(trimTag(value)).length <= 150
  )
}

export function labels(values: unknown): string[] {
  if (values === undefined) return []
  if (!Array.isArray(values) || !values.every(validTag)) throw new Error(L.malformed)
  return [...new Set(values.map(trimTag))]
}

export function tagInput(original: string[] | undefined, values: string[] | undefined) {
  const tags = labels(values)
  return JSON.stringify(tags) === JSON.stringify(labels(original)) ? {} : { tags }
}

export function hasTag(values: string[] | undefined, tag: string) {
  return labels(values).includes(tag)
}

export class TagReadError extends Error {
  constructor() {
    super(L.unverified)
  }
}
