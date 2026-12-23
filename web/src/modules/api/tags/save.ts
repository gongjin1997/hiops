import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { isApiError } from '@/lib/request/errors'
import { gatewayApi, gatewayKeys, readRule, type GatewayRule, type GatewayRuleInput } from '../api'
import M from '../batch/messages.json'
import { current, verify, type Session } from '../batch/session'
import { labels, TagReadError } from './value'

export function matchesReceipt(
  row: GatewayRule,
  receipt: { id: string; revision: number },
  expected: string[],
) {
  return (
    row?.id === receipt.id &&
    row.revision === receipt.revision &&
    Array.isArray(row.tags) &&
    JSON.stringify(row.tags) === JSON.stringify(expected)
  )
}

// 普通编辑走完整规则 PUT，不允许改标签时顺带清空原授权。
export function preserveGrants(original?: GatewayRule) {
  return {
    ...(original?.authAppIds?.length && { authAppIds: original.authAppIds }),
    ...(original?.authServiceAccounts?.length && {
      authServiceAccounts: original.authServiceAccounts,
    }),
  }
}

export function useRuleWrite(access: Session, revoke: () => void, original?: GatewayRule) {
  const client = useQueryClient()
  const pending = useRef<AbortController | null>(null)
  const [uncertain, block] = useState(false)
  useLayoutEffect(() => () => pending.current?.abort(), [])
  const write = async (body: GatewayRuleInput) => {
    if (uncertain || pending.current) throw new TagReadError()
    const controller = new AbortController()
    const { signal } = controller
    pending.current = controller
    const active = () => !signal.aborted && current(client, access)
    const check = body.tags !== undefined || !!original?.tags?.length
    const expected = body.tags ?? labels(original?.tags)
    let sent = false,
      received = false
    try {
      if (!access.write || !active()) throw new Error()
      if (check) await verify(access, signal)
      if (!active()) throw new Error()
      sent = true
      const receipt = original
        ? await gatewayApi.updateRule(access.env, original.id, body, signal)
        : await gatewayApi.createRule(access.env, body, signal)
      received = true
      if (!check) return receipt
      if (
        !active() ||
        !receipt?.id ||
        receipt.id === '.' ||
        receipt.id === '..' ||
        (original && receipt.id !== original.id) ||
        receipt.revision !== (original?.revision ?? 0) + 1
      )
        throw new TagReadError()
      const detail = await readRule(access.env, receipt.id, signal)
      if (!active() || !matchesReceipt(detail.rule, receipt, expected)) throw new TagReadError()
      return receipt
    } catch (error) {
      if (signal.aborted) throw error
      const status = isApiError(error) ? error.status : undefined
      if (
        check &&
        (status === 401 ||
          status === 403 ||
          !active() ||
          (error instanceof Error && error.message === M.revoked))
      ) {
        revoke()
        throw error
      }
      if (check && (received || (sent && (!status || status >= 500 || status < 400)))) {
        block(true)
        void client.invalidateQueries({ queryKey: gatewayKeys.rules(access.env) })
        throw new TagReadError()
      }
      throw error
    } finally {
      pending.current = null
    }
  }
  return { write, uncertain }
}
