import type { DeliveryFilePage } from '@/api/schema'

export type Position = Pick<DeliveryFilePage, 'prefix' | 'page'>
export const parentOf = (key: string) => key.slice(0, key.lastIndexOf('/') + 1)

/** 和服务端（internal/environment/library ValidKey）同样的规则。 */
export const validKey = (key: string) =>
  !/[\\\p{Cc}\p{Cf}\p{Cs}]/u.test(key) &&
  new TextEncoder().encode(key).length <= 4096 &&
  key.split('/').every((part) => part && part !== '.' && part !== '..' && part.trim() === part)

export function ancestors(prefix: string) {
  const segments = prefix.split('/').filter(Boolean)
  return segments.map((name, i) => ({ name, prefix: segments.slice(0, i + 1).join('/') + '/' }))
}
