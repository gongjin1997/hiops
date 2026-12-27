import { afterEach, expect, it, vi } from 'vitest'
import { boundCaller, callerAccess, callerOptions } from '../caller'
import { applications } from '../batch/session'

const rule = { appId: 'orders', authAppIds: [{ appid: 'orders' }] }
const env = 'main',
  callerAppId = 'installed-app'
const binding = { envId: env, callerAppId }
const actor = { env, apps: true, write: true, key: 'member' }

afterEach(() => vi.unstubAllGlobals())

it('D14 环境、登记应用、调用应用分开。只有精确的所属或显式授权才能匹配', () => {
  const id = boundCaller(env, binding)
  expect(id).toBe(callerAppId)
  expect(callerAccess(rule, id)).toBe('denied')
  expect(callerAccess(rule, id, [env, 'orders', 'Installed-app'])).toBe('denied')
  expect(callerAccess(rule, id, [callerAppId])).toBe('listed')
  expect(callerAccess({ ...rule, appId: callerAppId }, id, [])).toBe('owner')
  expect(callerOptions(id, ['orders', callerAppId, 'orders']).map((o) => o.value)).toEqual([
    callerAppId,
    'orders',
  ])
})

it.each([
  undefined,
  {},
  { callerAppId },
  { ...binding, envId: 'other' },
  { ...binding, callerAppId: '' },
  { ...binding, callerAppId: ' orders ' },
])('缺失、跨环境或畸形绑定不能从规则反推 %#', (data) => {
  expect(boundCaller(env, data)).toBeUndefined()
  expect(callerAccess(rule, undefined)).toBe('unknown')
  expect(callerOptions(undefined)).toEqual([])
})

it('批量授权不借用登记应用，按本环境服务端绑定取值，失权及错环境不提交候选', async () => {
  const read = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ ...binding, items: [], total: 0 }))
    .mockResolvedValueOnce(Response.json({ ...binding, envId: 'other', items: [], total: 0 }))
  vi.stubGlobal('fetch', read)
  const signal = new AbortController().signal
  expect(await applications(actor, signal)).toEqual(callerOptions(callerAppId))
  expect(read.mock.calls[0][0]).toMatch(/\/environments\/main\/gateway\/rules$/)
  await expect(applications(actor, signal)).rejects.toThrow()
  await expect(applications({ ...actor, write: false }, signal)).rejects.toThrow()
  expect(read).toHaveBeenCalledTimes(2)
})
