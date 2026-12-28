import { afterEach, expect, it, vi } from 'vitest'
import { QueryClient } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import type { AuditEntry } from '@/domain/Audit/Audit'
import { current } from '../api'
import { validatePage } from '@/domain/Audit/page'
import { collect, csvLine } from '../export'

const actor = { user: { id: 'reader', subjectType: 'user' } }
const nav = { environmentId: 'main', permissions: ['audit.log:read'] }
const scope = { env: 'main', actor: JSON.stringify(['main', 'reader', 'user']) }
const query = {
  action: 'read',
  from: '2026-01-01T01:00:00Z',
  to: '2026-12-16T01:00:00Z',
  q: '样例%_+',
}
const row = (id: number): AuditEntry => ({
  projectId: 'main',
  id,
  action: 'read',
  actorName: 'reader',
  actorType: 'user',
  actorId: 'a',
  occurredAt: '2026-10-01T12:11:11.000001Z',
  outcome: 'success',
  resourceId: 'r' + id,
  resourceType: 'test',
  sourceIp: '192.0.2.3',
  requestId: 'hidden-request',
  detail: { nested: [{ token: 'hidden-value' }] },
  signature: 'hidden-signature',
  signKeyId: 'hidden-key',
  signAlgorithm: 'hidden-algorithm',
  verified: false,
  verificationStatus: 'unsigned',
})
const start = '+first/=A'
const first = { first: start, items: [row(2), row(1)], hasMore: true, next: '+cursor/=A', total: 3 }
const last = {
  first: start,
  items: [{ ...row(52), occurredAt: '2026-10-01T12:11:11Z' }],
  total: 0,
  hasMore: false,
}
function prepare() {
  const client = new QueryClient()
  client.setQueryData(authKeys.me, actor)
  client.setQueryData(authKeys.navigation(scope.env), nav)
  const work = new AbortController()
  const replies: unknown[] = [first, last, actor, nav]
  const calls: URL[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, opts: RequestInit) => {
      expect(opts.method).toBe('GET')
      calls.push(new URL(url, 'https://fixture.invalid'))
      return Response.json(replies.shift())
    }),
  )
  const run = (progress = (_n: number) => {}) =>
    collect(client, scope, query, work.signal, progress, start)
  return { client, work, replies, calls, run }
}
afterEach(() => vi.unstubAllGlobals())

it('时间降序与编号乱序，续页只用原游标并固定全部条件', async () => {
  const { calls, run } = prepare()
  const progress: number[] = []
  const { csv, count } = await run((n) => {
    progress.push(n)
  })
  expect(count).toBe(3)
  expect(progress).toEqual([2, 3])
  expect(csv).toContain('r52')
  expect(csv).not.toContain('hidden')
  expect(calls.map((u) => u.pathname.split('/').at(-1))).toEqual([
    'audit-logs',
    'audit-logs',
    'me',
    'navigation',
  ])
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({
    ...query,
    limit: '300',
    before: start,
  })
  expect(Object.fromEntries(calls[1].searchParams)).toEqual({
    ...query,
    limit: '300',
    before: first.next,
  })
})
it.each([0, 1])('第 %i 批偏离列表范围时丢弃整份文件', async (index) => {
  const { replies, run, calls } = prepare()
  replies[index] = { ...(index ? last : first), first: 'different' }
  await expect(run()).rejects.toThrow()
  expect(calls).toHaveLength(index + 1)
})
it('截断总数不能当末页', async () => {
  const { replies, run } = prepare()
  replies[0] = { ...first, totalCapped: true, total: 2 }
  expect((await run()).count).toBe(3)
})
it.each([
  { ...first, next: '' },
  { ...first, next: undefined },
  { ...first, next: '  ' },
  { ...first, total: 2 },
  { ...first, items: [row(1), row(1)] },
  { ...first, items: [] },
  { ...first, items: [{ ...row(1), projectId: 'b' }] },
  { ...first, total: -1 },
  { ...first, items: [{ ...row(2), id: Number.MAX_SAFE_INTEGER + 1 }] },
])('首批异常不能产出半份文件 %#', async (broken) => {
  const { replies, run, calls } = prepare()
  replies[0] = broken
  await expect(run()).rejects.toThrow()
  expect(calls).toHaveLength(1)
})
it.each([
  first,
  { ...last, items: [row(1)] },
  { ...last, items: [] },
  { ...last, next: 'unexpected' },
  { ...last, items: [row(4), row(5)] },
])('续页重复、矛盾或缺失必须失败 %#', async (broken) => {
  const { replies, run } = prepare()
  replies[1] = broken
  await expect(run()).rejects.toThrow()
})
it.each(['身份', '环境', '权限', '取消'])('分页时变更%s，后续停止', async (why) => {
  const { client, work, run, calls } = prepare()
  await expect(
    run(() => {
      if (why === '取消') work.abort()
      else if (why === '身份') client.setQueryData(authKeys.me, { user: { id: 'b' } })
      else
        client.setQueryData(
          authKeys.navigation(scope.env),
          why === '环境' ? { ...nav, environmentId: 'b' } : { ...nav, permissions: [] },
        )
    }),
  ).rejects.toThrow()
  expect(calls).toHaveLength(1)
  if (why !== '取消') expect(current(client, scope)).toBe(false)
})
it.each([2, 3])('生成前服务器主体或权限改变，不返回文件 %#', async (index) => {
  const { replies, run } = prepare()
  replies[index] = index === 2 ? { user: { id: 'other' } } : { ...nav, permissions: [] }
  await expect(run()).rejects.toThrow()
})
it.each(['=1+1', ' @example', '-1', '\t+value', '＋text', '＝text'])(
  '表格危险前缀按文本处理 %#',
  (prefix) => {
    const line = csvLine({ ...row(1), actorName: prefix, resourceId: 'quote,"\r\n' })
    expect(line).toContain('"\'')
    expect(line).toContain('quote,""')
    expect(line).not.toMatch(/[\r\n\t]|hidden/)
  },
)
it('校验合法空列表、续页和环境归属', () => {
  expect(validatePage({ ...last, items: [] }, 'main', 50).items).toEqual([])
  expect(validatePage(last, 'main', 50, first.next, start).items).toHaveLength(1)
  expect(() => validatePage(first, undefined, 50)).toThrow()
  expect(() => validatePage({ ...first, next: undefined }, 'main', 50)).toThrow()
})
