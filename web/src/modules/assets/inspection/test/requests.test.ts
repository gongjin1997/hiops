import { afterEach, expect, it, vi } from 'vitest'
import { candidates, check, InvalidReport, rules } from '../requests'
import { validPath } from '../Setup'
import { matchesReport } from '../../sections/inspection'
import L from '../messages.json'

const ctx = { env: 'a', current: () => true, signal: new AbortController().signal }
const one = {
  assetId: '1',
  hostName: '同名',
  hostIp: '192.0.2.1',
  channel: 'agent',
  binding: 'a'.repeat(64),
}
const two = {
  ...one,
  assetId: '2',
  channel: 'salt',
  masterId: 101,
  masterIp: '192.0.2.2',
  minionId: 'minion',
  binding: 'b'.repeat(64),
}
const data = { envId: 'a', inspectedAt: '2026-12-16T07:00:00Z' }
const page = (items: object[], total = items.length, nextCursor?: string) => ({
  ...data,
  items,
  total,
  nextCursor,
})
const file = { path: '/opt/hiops/files/example.cfg', sha256: 'sha256:' + '1'.repeat(64) }
const pass = { status: 'ok', fileStatus: 'unchecked' }

function mock(...bodies: object[]) {
  const fn = vi.fn(async (_path: string, _init: RequestInit) => Response.json(bodies.shift()))
  vi.stubGlobal('fetch', fn)
  return fn
}

const read = (channel = '') => candidates(ctx, channel, vi.fn())
afterEach(() => {
  vi.unstubAllGlobals()
})

it('只按原号和绑定续读，末页同名，混合通道带文件或规则跨主机都拒绝', async () => {
  const fn = mock(
    page([one], 2, 'a+/?'),
    page([two], 2),
    page([{ ...two, ...pass, fileStatus: 'mismatch' }]),
  )
  const rows = await read()
  expect(rows.map((r) => r.id)).toEqual(['1', '2'])
  await expect(check(ctx, rows, file)).rejects.toThrow(L.wrongFile)
  await expect(check(ctx, [rows[1]], { assetId: '1', ruleVersion: 'test' })).rejects.toThrow(
    L.wrongFile,
  )
  await expect(check(ctx, [rows[1]], file)).resolves.toMatchObject([
    { id: '2', outcome: 'ok', file: 'mismatch' },
  ])
  expect(
    fn.mock.calls.map(([path, init]) => {
      expect(path).toBe('/api/v1/environments/a/salt/inspect')
      expect(init.signal).toBe(ctx.signal)
      return JSON.parse(String(init.body))
    }),
  ).toEqual([
    { mode: 'candidates', limit: 200 },
    { mode: 'candidates', limit: 200, cursor: 'a+/?' },
    { mode: 'check', targets: [{ assetId: '2', binding: two.binding }], file },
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
])('不使用不完整、旧版、错属或冲突的候选 %#', async (...responses) => {
  mock(...responses)
  await expect(read()).rejects.toBeInstanceOf(InvalidReport)
})

it('当前主控的缺失归属只读，另一主控不能混入', async () => {
  const fn = mock(
    page([
      {
        ...two,
        binding: undefined,
        minionId: undefined,
        masterIp: undefined,
        blockedReason: '未确认',
      },
    ]),
    page([two]),
  )
  const rows = await read('salt:101')
  expect(rows[0].blocked).toBe('未确认')
  await expect(check(ctx, rows)).rejects.toThrow(L.invalid)
  await expect(read('salt:102')).rejects.toThrow(L.partialScope)
  expect(fn).toHaveBeenCalledTimes(2)
})

it.each([
  { assetId: '1' },
  { binding: one.binding },
  { masterId: 102 },
  { minionId: 'x' },
  { status: 'other' },
  { status: 'timeout', fileStatus: 'match' },
  { fileStatus: 'unknown' },
  { channel: 'agent' },
])('拒绝主机、绑定、状态或文件结论不符的回执 %#', async (patch) => {
  mock(page([two]), page([{ ...two, ...pass, ...patch }]))
  await expect(check(ctx, await read(), file)).rejects.toBeInstanceOf(InvalidReport)
})

it('整批顺序、应答与阶段核对，缺证不判不一致，主机规则只能属于当前资产', async () => {
  mock(
    page([one, two]),
    page([
      { ...two, ...pass },
      { ...one, ...pass },
    ]),
    page([{ ...two, ...pass, reason: '缺少依据' }]),
    { items: [{ assetId: '1', ruleVersion: 'v1', destination: file.path }] },
  )
  const rows = await read()
  await expect(check(ctx, rows)).rejects.toThrow(L.unexpected)
  await expect(check(ctx, [rows[1]], file)).resolves.toMatchObject([
    { outcome: 'ok', file: 'unchecked', reason: '缺少依据' },
  ])
  await expect(rules(ctx, '2')).rejects.toThrow(L.wrongFile)
})

it('对照受管路径的根、分段、长度和字符限制', () => {
  const root = '/opt/hiops/files/'
  expect(validPath(file.path)).toBe(true)
  expect(validPath(root + 'test/_a-b.cfg')).toBe(true)
  for (const path of [
    '/tmp/demo',
    root,
    ...['..', 'a/../b', 'a/', 'a//b', 'a b', '.test', 'b'.repeat(129), 'x/'.repeat(256) + 'b'].map(
      (s) => root + s,
    ),
  ])
    expect(validPath(path)).toBe(false)
})

it('概况区分本页与总量，缺失或矛盾的新计数不能用于翻页', () => {
  const report = {
    ...data,
    onlineNodes: 0,
    totalNodes: 0,
    saltMasters: 0,
    managedFiles: 0,
    saltBindings: 0,
    nodeFindings: [],
    masterFindings: [],
    nodeTotal: 201,
    masterTotal: 101,
    onlineTotal: 201,
  }
  expect(matchesReport(report, 'a')).toBe(true)
  for (const patch of [
    { onlineTotal: 202 },
    { masterTotal: -1 },
    { masterTotal: undefined },
    { nextCursor: '' },
  ])
    expect(matchesReport({ ...report, ...patch }, 'a')).toBe(false)
})

it('单台受管文件规则恰好 200 条通过，超过 200 条或规则版本重复均拒绝', async () => {
  const makeRules = (count: number) =>
    Array.from({ length: count }, (_, i) => ({
      assetId: '2',
      ruleVersion: `rule-${String(i + 1).padStart(3, '0')}`,
      destination: `/opt/hiops/files/p609/f-${i + 1}.conf`,
    }))
  const duplicate = makeRules(2)
  duplicate[1].ruleVersion = duplicate[0].ruleVersion
  mock({ items: makeRules(200) }, { items: makeRules(201) }, { items: duplicate })
  const got = await rules(ctx, '2')
  expect(got).toHaveLength(200)
  await expect(rules(ctx, '2')).rejects.toThrow(L.wrongFile)
  await expect(rules(ctx, '2')).rejects.toThrow(L.wrongFile)
})
