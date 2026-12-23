import { expect, it } from 'vitest'
import {
  category,
  fileLabel,
  gridState,
  groupHosts,
  statistics,
  status,
  type Row,
} from '../results'
import L from '../messages.json'

const agent: Row = { id: 'agent', name: '同名', address: '192.0.2.1', outcome: 'ok' }
const salt: Row = {
  ...agent,
  id: 'salt',
  address: '192.0.2.2',
  master: { key: 'm', name: '示例主控', minion: 'm1' },
}

it.each(['rejected', 'denied'] as const)('按通道翻译 %s，不混用 Salt 密钥与节点状态', (outcome) => {
  expect(status({ ...salt, outcome })).toBe(L.statusText[outcome])
  expect(status({ ...agent, outcome })).toBe(
    outcome === 'denied' ? L.statusText.forbidden : L.statusText.disabled,
  )
})

it('汇总按每台结果，文件不一致不重复计为正常，缺失和未检查不冒充成功', () => {
  const rows: Row[] = [
    agent,
    { ...salt, file: 'match' },
    { ...salt, file: 'mismatch' },
    { ...agent, outcome: 'timeout' },
    { ...salt, outcome: 'registered' },
    { ...salt, outcome: 'duplicateReg' },
    { ...agent, outcome: 'rejected' },
    { ...salt, file: 'unchecked' },
    { ...salt, outcome: 'failed', file: 'unchecked' },
    { ...agent, outcome: 'pending' },
  ]
  expect(statistics(rows)).toMatchObject({
    counts: { ok: 2, timeouts: 2, registration: 2, different: 1 },
    agents: 1,
    files: 2,
  })
  expect(gridState(rows[2])).toBe('err')
  expect(gridState(rows[5])).toBe('warn')
  expect(gridState(rows[6])).toBe('idle')
  expect(fileLabel({ ...agent, file: 'match' })).not.toBe(L.match)
  for (const row of rows.slice(-3)) {
    expect(category(row)).toBeUndefined()
    expect(gridState(row)).toBe('idle')
  }
})

it('同名的主控与资产仍分开，通道聚合保留原编号、状态和数量', () => {
  const rows: Row[] = [
    agent,
    salt,
    { ...salt, id: 'alt', outcome: 'timeout', master: { ...salt.master!, key: 'other' } },
    { ...salt, id: 'last', outcome: 'missing' },
  ]
  const result = groupHosts(rows)
  expect(result.groups.map((g) => [g.key, g.items.map((i) => i.id)])).toEqual([
    ['agent', ['agent']],
    ['salt:m', ['salt', 'last']],
    ['salt:other', ['alt']],
  ])
  expect(result.counts).toEqual({ ok: 2, err: 1, idle: 1, warn: 0 })
})
