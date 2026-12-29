import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useMe, useNavigation } from '@/lib/auth'
import { newIdempotencyKey } from '@/lib/request/client'
import { ApiError, isApiError, errorRequestId } from '@/lib/request/errors'
import { adminKeys } from './api'
import {
  canTest,
  notifications,
  receipt,
  type Channel,
  type ChannelList,
  type TestResult,
} from './notifications'
import { notify as N } from './integrationMessages.json'

type Access = ChannelList | 'denied' | null
type Attempt = {
  channel: Channel
  key: string
  testId?: string
  result?: TestResult
  message?: string
  requestId?: string
  busy: boolean
}

export function useNotificationChannels(statusDenied = false) {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(undefined)
  const permissions = nav.data?.platformPermissions ?? []
  const read =
    !statusDenied &&
    !!me.data?.user.id &&
    permissions.includes('system.integration:read') &&
    !nav.error
  const write =
    read && permissions.includes('system.integration:write') && me.data?.user.isAdmin === true
  const queryKey = ['platform', 'notification-channels', me.data?.user.id] as const
  const query = useQuery<Access>({
    queryKey,
    enabled: read,
    retry: false,
    queryFn: async ({ signal }) => {
      try {
        const ready = await client.fetchQuery({
          queryKey: ['platform', 'notification-routes'],
          queryFn: notifications.routes,
          staleTime: 300_000,
          retry: false,
        })
        return ready ? await notifications.list(signal) : null
      } catch (error) {
        if (isApiError(error) && error.status === 403) return 'denied'
        if (isApiError(error) && error.status === 404) return null
        throw new ApiError(isApiError(error) ? error.status : 0, N.unavailable, '', {
          requestId: errorRequestId(error),
        })
      }
    },
  })

  const denied =
    statusDenied ||
    (!me.isLoading && !nav.isLoading && !nav.error && !read) ||
    query.data === 'denied' ||
    (isApiError(nav.error) && nav.error.status === 403)
  const list = read && !denied && query.data && query.data !== 'denied' ? query.data : undefined
  const [attempt, setAttempt] = useState<Attempt>()
  const running = useRef<AbortController | null>(null)
  const current =
    attempt &&
    list?.items.find((c) => c.id === attempt.channel.id && c.revision === attempt.channel.revision)
  const active =
    write &&
    current &&
    attempt &&
    (attempt.busy ||
      !current.lastTest ||
      current.lastTest.testId === attempt.channel.lastTest?.testId ||
      current.lastTest.testId === attempt.testId)
      ? attempt
      : undefined
  useEffect(
    () => () => {
      running.current?.abort()
    },
    [],
  )
  useEffect(() => {
    if (!read && query.data && query.data !== 'denied')
      client.removeQueries({ queryKey: ['platform', 'notification-channels'] })
  }, [client, query.data, read])
  useEffect(() => {
    if (!list || !write) {
      running.current?.abort()
      setAttempt(undefined)
    }
  }, [list, write])

  const revoke = async () => {
    await client.cancelQueries({ queryKey })
    client.setQueryData<Access>(queryKey, 'denied')
  }
  const refresh = async () => {
    const [updated] = await Promise.all([
      nav.error ? nav.refetch().then(() => undefined) : query.refetch(),
      client.invalidateQueries({ queryKey: adminKeys.integrationsStatus }),
    ])
    return updated && !updated.error && updated.data && updated.data !== 'denied'
      ? updated.data
      : undefined
  }

  // 受理后只查询同一测试。未决时有限等待，手动重新读取不会再发消息。
  const test = async (channel: Channel, existingId?: string) => {
    if (!write || running.current || !canTest(channel)) return
    const controller = new AbortController()
    running.current = controller
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)])
    const retry =
      active?.channel.id === channel.id &&
      active.key &&
      !active.testId &&
      active.message === N.unknown
    const key = retry ? active.key : newIdempotencyKey()
    const next: Attempt = { channel, key, busy: true, testId: existingId }
    setAttempt({ ...next })
    try {
      if (!next.testId) {
        next.testId = (await notifications.send(channel, key, signal))?.testId
        if (!next.testId) throw new Error(N.requestError)
        setAttempt({ ...next })
        void refresh()
      }
      for (let count = 0; count < 5; count++) {
        if (count) await new Promise((resolve) => window.setTimeout(resolve, 1500))
        signal.throwIfAborted()
        const result = receipt(
          await notifications.result(next.testId, signal),
          channel,
          next.testId,
        )
        if (!result) {
          next.message = N.mismatch
          break
        }
        next.result = result
        if (result.status !== 'pending') break
        setAttempt({ ...next })
      }
    } catch (error) {
      if (controller.signal.aborted) return
      if (isApiError(error) && error.status === 403) {
        controller.abort()
        await revoke()
        return
      }
      next.message = isApiError(error) && error.status === 409 ? N.testConflict : N.unknown
      next.requestId = errorRequestId(error)
    } finally {
      if (!controller.signal.aborted) {
        const updated = await refresh()
        const fresh = updated?.items.find((c) => c.id === channel.id)
        if (!fresh) {
          setAttempt({ ...next, busy: false, result: undefined, message: N.unknown })
        } else if (fresh.revision !== channel.revision) {
          setAttempt({ channel: fresh, key: '', busy: false, message: N.testConflict })
        } else if (
          fresh.lastTest &&
          fresh.lastTest.testId === next.testId &&
          !next.message &&
          !next.result
        ) {
          setAttempt({ ...next, result: fresh.lastTest, busy: false })
        } else {
          setAttempt({ ...next, busy: false })
        }
      }
      running.current = null
    }
  }

  return {
    list,
    denied,
    write,
    revoke,
    test,
    refresh,
    attempt: active,
    unavailable: query.data === null && read && !query.error,
    error: nav.error ?? query.error,
    refreshing: query.isFetching || nav.isFetching,
  }
}

export type NotificationModel = ReturnType<typeof useNotificationChannels>
