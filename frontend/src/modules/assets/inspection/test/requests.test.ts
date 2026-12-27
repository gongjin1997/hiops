import { afterEach, expect, it, vi } from 'vitest'
import { candidates, check, InvalidReport } from '../requests'
import { parseDigest, validPath } from '../Setup'
import { matchesReport } from '../useRegistry'
import L from '../messages.json'

const ctx = { env: 'a', current: () => true, signal: new AbortController().signal }
const one = {
  assetId: '1',
  hostName: '同名',
  hostIp: '192.0.2.1',
  nodeId: 'node-1',
  binding: 'a'.repeat(64),
}
const two = { ...one, assetId: '2', nodeId: undefined, binding: 'b'.repeat(64) }
const data = { envId: 'a', inspectedAt: '2026-12-16T07:00:00Z' }
const page = (items: object[], total = items.length, nextCursor?: string) => ({
  ...data,
  items,
  total,
  nextCursor,
})
const file = { path: '/etc/app/example.cfg', sha256: 'sha256:' + '1'.repeat(64) }
const pass = { status: 'ok', fileStatus: 'unchecked' }

function mock(...bodies: object[]) {
  const fn = vi.fn(async (_path: string, _init: RequestInit) => Response.json(bodies.shift()))
  vi.stubGlobal('fetch', fn)
  return fn
}

const read = () => candidates(ctx, vi.fn())
afterEach(() => {
  vi.unstubAllGlobals()
})

it('只按原号和绑定续读，末页同名也不合并', async () => {
  const fn = mock(
    page([one], 2, 'a+/?'),
    page([two], 2),
    page([
      { ...one, ...pass, fileStatus: 'missing' },
      { ...two, status: 'unregistered', fileStatus: 'unchecked' },
    ]),
  )
  const rows = await read()
  expect(rows.map((r) => r.id)).toEqual(['1', '2'])
  await expect(check(ctx, rows, file)).resolves.toMatchObject([
    { id: '1', outcome: 'ok', file: 'missing' },
    { id: '2', outcome: 'unregistered', file: 'unchecked' },
  ])
  expect(
    fn.mock.calls.map(([path, init]) => {
      expect(path).toBe('/api/v1/environments/a/nodes/inspect')
      expect(init.signal).toBe(ctx.signal)
      return JSON.parse(String(init.body))
    }),
  ).toEqual([
    { mode: 'candidates', limit: 200 },
    { mode: 'candidates', limit: 200, cursor: 'a+/?' },
    {
      mode: 'check',
      targets: [
        { assetId: '1', binding: one.binding },
        { assetId: '2', binding: two.binding },
      ],
      file,
    },
  ])
})

it.each([
  [page([one], 2)],
  [page([one], 2, 'x'), page([one], 2)],
  [page([one], 2, 'x'), page([two], 3)],
  [page([], 2, 'x')],
  [page([one], 3, 'x'), page([two], 3, 'x')],
  [{ ...page([one]), envId: 'other' }],
  [{ ...data, nodeFindings: [] }],
  [page([{ ...two, binding: '' }])],
  [page([{ ...one, blockedReason: '冲突' }])],
])('不使用不完整、错属或冲突的候选 %#', async (...responses) => {
  mock(...responses)
  await expect(read()).rejects.toBeInstanceOf(InvalidReport)
})

it('归属未确认的主机只列出原因，不能送检', async () => {
  const fn = mock(page([{ ...two, binding: undefined, blockedReason: '未确认' }]))
  const rows = await read()
  expect(rows[0].blocked).toBe('未确认')
  await expect(check(ctx, rows)).rejects.toThrow(L.invalid)
  expect(fn).toHaveBeenCalledTimes(1)
})

it.each([
  { assetId: '2' },
  { binding: two.binding },
  { nodeId: 'node-2' },
  { status: 'other' },
  { status: 'timeout', fileStatus: 'match' },
  { fileStatus: 'unknown' },
])('拒绝主机、绑定、状态或文件结论不符的回执 %#', async (patch) => {
  mock(page([one]), page([{ ...one, ...pass, ...patch }]))
  await expect(check(ctx, await read(), file)).rejects.toBeInstanceOf(InvalidReport)
})

it('整批顺序要对上，没问文件就不收文件结论，没核对成不判不一致', async () => {
  mock(
    page([one, two]),
    page([
      { ...two, ...pass },
      { ...one, ...pass },
    ]),
    page([{ ...one, ...pass, fileStatus: 'match' }]),
    page([{ ...one, ...pass, reason: '缺少依据' }]),
  )
  const rows = await read()
  await expect(check(ctx, rows)).rejects.toThrow(L.unexpected)
  await expect(check(ctx, [rows[0]])).rejects.toThrow(L.unexpected)
  await expect(check(ctx, [rows[0]], file)).resolves.toMatchObject([
    { outcome: 'ok', file: 'unchecked', reason: '缺少依据' },
  ])
})

it('路径要规整的绝对路径，摘要带不带前缀都收', () => {
  for (const path of ['/etc/app/app.conf', '/opt/hiops/files/a b.cfg', '/.hidden'])
    expect(validPath(path)).toBe(true)
  for (const path of [
    '',
    '/',
    'etc/a',
    '/etc/',
    '/etc//a',
    '/etc/../a',
    '/etc/./a',
    '/a\\b',
    '/a\nb',
  ])
    expect(validPath(path)).toBe(false)
  expect(validPath('/' + 'a'.repeat(1024))).toBe(false)
  expect(parseDigest(' ' + 'A'.repeat(64))).toBe('sha256:' + 'a'.repeat(64))
  expect(parseDigest(file.sha256)).toBe(file.sha256)
  expect(parseDigest('sha256:1234')).toBeUndefined()
})

it('概况区分本页与总量，缺失或矛盾的计数不能用于翻页', () => {
  const report = {
    ...data,
    onlineNodes: 0,
    totalNodes: 0,
    nodeFindings: [],
    nodeTotal: 201,
    onlineTotal: 201,
  }
  expect(matchesReport(report, 'a')).toBe(true)
  for (const patch of [{ onlineTotal: 202 }, { nodeTotal: -1 }, { nextCursor: '' }])
    expect(matchesReport({ ...report, ...patch }, 'a')).toBe(false)
  expect(matchesReport({ ...report, nodeTotal: undefined } as never, 'a')).toBe(false)
})
