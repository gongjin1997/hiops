import { describe, expect, it } from 'vitest'
import type { SaltMaster } from '../../api'
import { approved, payload, readReceipt, stamp, type Job, type Receipt } from '../jobs'

const rule = {
  assetId: 'a',
  source: 'salt://file/demo.txt',
  destination: '/opt/hiops/files/demo.txt',
  sha256: 'a'.repeat(64),
  ruleVersion: 'r1',
  bindingVersion: 'g1',
  masterRevision: 1,
}
const binding = {
  assetId: 'a',
  hostName: 'web',
  hostIp: '192.0.2.1',
  masterId: 7,
  minionId: 'one',
  bindingVersion: 'g1',
  masterIp: '192.0.2.7',
  updatedAt: '',
}
const master = {
  id: 7,
  revision: 1,
  address: binding.masterIp,
  endpoint: 'https://salt.invalid',
} as SaltMaster
const b = { ...rule, assetId: 'b', ruleVersion: 'r2', bindingVersion: 'g2' }
const second = {
  ...binding,
  assetId: 'b',
  bindingVersion: 'g2',
  minionId: 'two',
  hostName: 'web2',
  hostIp: '192.0.2.2',
}
const choices = approved(rule, [rule, b], [binding, second], [master])
const id = 'a'.repeat(32)
const receipt = (asset = 'a'): Receipt => ({
  ...(asset === 'a' ? binding : second),
  ...(asset === 'a' ? rule : b),
  state: 'ready',
  backupStatus: 'pending',
})
const job: Job = {
  jobId: id,
  envId: 'lab',
  source: rule.source,
  destination: rule.destination,
  backup: true,
  createdAt: '2026-12-21T00:00:00Z',
  status: 'pending',
  items: [receipt(), receipt('b')],
}

describe('受管文件按每台资产的登记核对', () => {
  it('只提交自己登记的四个标识，保留备份选项和生产确认', () => {
    expect(payload(choices, true, '生产甲')).toEqual({
      backup: true,
      confirmEnvironment: '生产甲',
      targets: [
        { assetId: 'a', bindingVersion: 'g1', masterRevision: 1, ruleVersion: 'r1' },
        { assetId: 'b', bindingVersion: 'g2', masterRevision: 1, ruleVersion: 'r2' },
      ],
    })
    expect(payload(choices, false)).not.toHaveProperty('confirmEnvironment')
    expect(() => payload([], true)).toThrow()
    expect(() => payload([...choices, choices[0]], true)).toThrow()
    expect(() =>
      payload(
        Array.from({ length: 33 }, (_, n) => ({ ...choices[0], assetId: String(n) })),
        true,
      ),
    ).toThrow()
  })
  it('不拼错属、已换主控、旧归属、重复或不同内容的规则', () => {
    for (const invalid of [
      { masterRevision: 2 },
      { bindingVersion: 'old' },
      { source: 'salt://file/other' },
      { sha256: 'b'.repeat(64) },
      { destination: '/opt/hiops/files/other' },
    ]) {
      expect(
        approved(rule, [rule, { ...b, ...invalid }], [binding, second], [master]),
      ).toHaveLength(1)
    }
    expect(approved(rule, [rule, b, b], [binding, second], [master])).toHaveLength(1)
    expect(
      approved(rule, [rule], [binding], [{ ...master, endpoint: 'http://salt.invalid' }]),
    ).toEqual([])
    expect(approved(rule, [rule], [binding, binding], [master])).toEqual([])
  })
  it('受理与终态分开，乱序按资产匹配，未知保留', () => {
    const accepted = readReceipt(job, 'lab', undefined, stamp(choices, true))
    const next = {
      ...job,
      status: 'unknown',
      items: [
        { ...receipt('b'), state: 'unknown', backupStatus: 'unknown' },
        { ...receipt(), state: 'failed', backupStatus: 'failed' },
      ],
    }
    expect(readReceipt(next, 'lab', id, stamp(accepted.items, true, accepted)).status).toBe(
      'unknown',
    )
  })
  it('错号、跨环境、部分或重复行、换归属及未成功的备份不能冒充成功', () => {
    for (const bad of [
      { jobId: 'b'.repeat(32) },
      { envId: 'other' },
      { items: [] },
      { items: [receipt()] },
      { items: [receipt(), receipt()] },
      { items: [{ ...receipt(), minionId: 'other' }, receipt('b')] },
      { backup: false },
      { status: 'succeeded' },
      { status: 'succeeded', items: job.items.map((i) => ({ ...i, state: 'succeeded' })) },
    ]) {
      expect(() => readReceipt({ ...job, ...bad }, 'lab', id, stamp(choices, true))).toThrow()
    }
  })
})

it('备份只接受当前目标加真实日期，派生名不占登记长度，关闭备份拒绝夹带', () => {
  const root = '/opt/hiops/files/'
  const destination = root + ('x'.repeat(121) + '/').repeat(3) + 'y'.repeat(128)
  const version = destination + '.20240229010101'
  const item = {
    ...receipt(),
    state: 'succeeded',
    backupStatus: 'succeeded',
    backupPath: version,
    backupSha256: 'e'.repeat(64),
  }
  const result = { ...job, destination, items: [item], status: 'succeeded' }
  expect(readReceipt(result, 'lab').items[0].backupPath).toBe(version)
  for (const backupPath of [
    version.replace('2024', '2026'),
    version.replace('x', 'z'),
    version + 'x',
    destination,
  ]) {
    expect(() => readReceipt({ ...result, items: [{ ...item, backupPath }] }, 'lab')).toThrow()
  }
  expect(() =>
    readReceipt({ ...result, backup: false, items: [{ ...item, backupStatus: 'skipped' }] }, 'lab'),
  ).toThrow()
})
