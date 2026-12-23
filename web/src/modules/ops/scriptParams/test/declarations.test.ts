import { expect, it } from 'vitest'
import type { OpsScript } from '../../api'
import { issues, readRows, rulesForSave, size } from '../declarations'
import L from '../messages.json'

const record: OpsScript = {
  id: 's',
  appId: 'a',
  scriptName: 'sample',
  scriptDesc: '',
  type: 'shell',
  content: '# fixture',
  grade: 'ordinary',
  paramRules: {},
  outputs: [],
  sha256: 'a'.repeat(64),
  status: 'approved',
  statusLabel: '',
}
const row = (name: string, expression = '.*', id = 0) => ({ name, expression, id })
it.each(['__proto__', 'constructor', 'toString', 'hasOwnProperty', '_', 'a'.repeat(64)])(
  '合法名称 %s 保存重开',
  (name) => {
    const rows = [row(name, ' (?P<word>[a-z]+) ')]
    const paramRules = rulesForSave(rows)!
    expect(Object.keys(paramRules)).toEqual([name])
    expect(
      readRows({ ...record, paramRules: JSON.parse(JSON.stringify(paramRules)) }, 'a'),
    ).toEqual(rows)
  },
)
it.each(['', '2var', 'a.b', 'a-b', 'a'.repeat(65), '中', 'x y'])('非法名称 %#', (key) => {
  expect(rulesForSave([row(key)])).toBeUndefined()
})
it('规范化后重复的名称不可覆盖，区分大小写', () => {
  const rows = [row('flag'), row(' flag ')]
  expect(issues(rows).map((e) => e.name)).toEqual([L.duplicate, L.duplicate])
  expect(rulesForSave(rows)).toBeUndefined()
  expect(rulesForSave([row('flag'), row('Flag')])).toEqual({ flag: '.*', Flag: '.*' })
})
it('声明 64 和 65 项，空表保留', () => {
  const rows = Array.from({ length: 65 }, (_, i) => row('p' + i, '.*', i))
  expect(rulesForSave(rows)).toBeUndefined()
  expect(Object.keys(rulesForSave(rows.slice(1))!)).toHaveLength(64)
  expect(rulesForSave([])).toEqual({})
})
it.each(['字'.repeat(85) + ' ', '🙂'.repeat(64)])('按 UTF-8 计数并保留末尾空白 %#', (expr) => {
  expect(size(expr)).toBe(256)
  expect(rulesForSave([row('p', expr)])).toEqual({ p: expr })
  expect(rulesForSave([row('p', expr + ' ')])).toBeUndefined()
})
it('表达式不可留空，保留字面空格，语法由服务端判定', () => {
  expect(rulesForSave([row('p', '')])).toBeUndefined()
  for (const raw of [' ', '(?i)blue', '['])
    expect(rulesForSave([row('p', raw)])).toEqual({ p: raw })
})
it.each([
  { grade: 'normal' },
  { grade: undefined },
  { paramRules: null },
  { paramRules: [] },
  { paramRules: undefined },
  { paramRules: { bad: 1 } },
  { paramRules: { ' a ': 'x' } },
  { paramRules: { p: '' } },
  { paramRules: { p: 'a'.repeat(257) } },
  { outputs: undefined },
  { outputs: null },
  { outputs: [1] },
  { outputs: ['1x'] },
  { outputs: ['a', 'a'] },
  { appId: 'b' },
  { type: 'other' },
  { content: '' },
])('保护不完整或错属旧稿 %#', (patch) => {
  expect(readRows({ ...record, ...patch } as OpsScript, 'a')).toBeUndefined()
})
