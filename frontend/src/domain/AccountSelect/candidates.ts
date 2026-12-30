import type { AccountCandidateItem, AccountCandidateListResponse } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { ApiError, isApiError } from '@/lib/request/errors'

const T = msg.ops.accountChoice
// 候选 id 是执行用户名。账号管理列表的 id 是记录主键，不能混用。
export function readAccountCandidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  return api.get<AccountCandidateListResponse>(envApi(env, '/ops/accounts/candidates'), {
    query: { q, limit: 20, cursor },
    signal,
  })
}

export type Choice = Pick<AccountCandidateItem, 'id' | 'name'>

export function accountAccessError(e: unknown) {
  if (isApiError(e) && e.status === 403) return T.denied
  if (isApiError(e) && e.status === 404) return T.missing
}

export function accountLabel({ name, id }: Choice) {
  return name?.trim() && name !== id ? `${name} (${id})` : id
}

// 搜索也会命中说明和别名。同一用户名在不同搜索下可能有不同的展示名。
export async function verifyAccount(env: string, id: string, signal: AbortSignal) {
  const seen = new Set<string>()
  let cursor = ''
  do {
    seen.add(cursor)
    const page = await readAccountCandidates(env, id, cursor, signal)
    signal.throwIfAborted()
    const item = page.items.find((row) => row.id === id)
    if (item?.disabled === false) return
    if (item) break
    cursor = page.nextCursor || ''
  } while (cursor && !seen.has(cursor))
  throw new ApiError(422, T.invalid, 'VALIDATION_FAILED', { field: 'executeUser' })
}
