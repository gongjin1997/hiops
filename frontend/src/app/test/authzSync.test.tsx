import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { api, PERM_VERSION_HEADER, resetLastPermVersion } from '@/lib/request/client'
import { useAuthzSync } from '../shell/authzSync'

afterEach(() => {
  cleanup()
  resetLastPermVersion()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

it('连续变化只合并中间版本，最后一次权限变化必须刷新，卸载后取消等待中的刷新', async () => {
  vi.useFakeTimers()
  vi.stubGlobal('BroadcastChannel', undefined)
  const client = new QueryClient()
  const keys = [authKeys.me, authKeys.navigation('main'), envKeys.list]
  const fresh = () => keys.forEach((key) => client.setQueryData(key, {}))
  const invalid = () => keys.map((key) => client.getQueryState(key)?.isInvalidated)
  const { unmount } = renderHook(() => useAuthzSync(true), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  })
  let version = 'v1'
  vi.stubGlobal('fetch', async () =>
    Response.json({}, { headers: { [PERM_VERSION_HEADER]: version } }),
  )
  const receive = async (v: string) => {
    version = v
    await act(async () => {
      await api.get('/me')
    })
  }
  fresh()
  await receive('v1')
  expect(invalid()).toEqual([false, false, false])
  await receive('v2')
  expect(invalid()).toEqual([true, true, true])
  fresh()
  await receive('v3')
  await receive('v4')
  expect(invalid()).toEqual([false, false, false])
  await act(() => vi.advanceTimersByTimeAsync(250))
  expect(invalid()).toEqual([true, true, true])
  fresh()
  await receive('v4')
  expect(invalid()).toEqual([false, false, false])
  await receive('v5')
  unmount()
  await act(() => vi.advanceTimersByTimeAsync(300))
  expect(invalid()).toEqual([false, false, false])
  client.clear()
})
