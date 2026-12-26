import { expect, it } from 'vitest'
import {
  advice,
  category,
  fileLabel,
  gridState,
  groupHosts,
  statistics,
  status,
  type Row,
} from '../results'
import L from '../messages.json'

const host: Row = { id: 'one', name: '同名', address: '192.0.2.1', outcome: 'ok' }

it('汇总按每台结果，文件有差异不重复计为正常，缺失和未检查不冒充成功', () => {
  const rows: Row[] = [
    host,
    { ...host, file: 'match' },
    { ...host, file: 'mismatch' },
    { ...host, file: 'missing' },
    { ...host, outcome: 'timeout', file: 'unchecked' },
    { ...host, outcome: 'unregistered' },
    { ...host, outcome: 'disabled' },
    { ...host, file: 'unchecked' },
    { ...host, outcome: 'failed', file: 'unchecked' },
    { ...host, outcome: 'pending' },
  ]
  expect(statistics(rows)).toEqual({
    counts: { ok: 2, timeouts: 1, registration: 2, different: 2 },
    files: 3,
    absent: 1,
    reasons: new Map([
      [L.statusText.unregistered, 1],
      [L.statusText.disabled, 1],
    ]),
  })
  expect(rows.map(gridState)).toEqual([
    'ok',
    'ok',
    'err',
    'err',
    'err',
    'warn',
    'idle',
    'idle',
    'idle',
    'idle',
  ])
  for (const row of rows.slice(-3)) expect(category(row)).toBeUndefined()
})

it('文件结论写中文，没选文件核对的留空；节点说了原因就用节点的原因', () => {
  expect(fileLabel(host)).not.toBe(L.fileText.match)
  expect(fileLabel({ ...host, file: 'missing' })).toBe('文件不存在')
  expect(advice({ ...host, file: 'mismatch' })).toBe(L.fileAdvice.mismatch)
  expect(advice({ ...host, file: 'unchecked', reason: '没有读取权限' })).toBe('没有读取权限')
  expect(advice({ ...host, outcome: 'unregistered' })).toBe(L.advice.unregistered)
  expect(status({ ...host, outcome: 'disabled' })).toBe('已停用')
})

it('蜂窝图按结论分组，有问题的在前，同名主机仍分开', () => {
  const result = groupHosts([
    host,
    { ...host, id: 'two' },
    { ...host, id: 'slow', outcome: 'timeout' },
    { ...host, id: 'drift', file: 'mismatch' },
    { ...host, id: 'last', outcome: 'missing' },
  ])
  expect(result.groups.map((g) => [g.name, g.items.map((i) => i.id)])).toEqual([
    [L.timeouts, ['slow']],
    [L.different, ['drift']],
    [L.unfinished, ['last']],
    [L.ok, ['one', 'two']],
  ])
  expect(result.counts).toEqual({ ok: 2, err: 2, idle: 1, warn: 0 })
})
