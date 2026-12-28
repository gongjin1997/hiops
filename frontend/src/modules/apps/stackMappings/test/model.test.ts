import { expect, it } from 'vitest'
import {
  catalog,
  encode,
  issue,
  problem,
  read,
  sameVersion,
  stackFields,
  type Mapping,
} from '../model'
import L from '../messages.json'
const sha = 'a'.repeat(64)
const row = {
  id: 's',
  appId: 'a',
  scriptName: 'sample',
  name: 'name',
  sha256: sha,
  approvedSha256: sha,
  status: 'approved',
  paramRules: { region: '.*', extra: '[a-z]*', ['__proto__']: 'ok' },
}
const list = catalog([row], 'main', 'a')
const script = list[0]
const cmd = {
  scriptId: 's',
  commandName: 'sample',
  timeoutSeconds: 30,
  paramMappings: { region: 'demo' },
}
const fixed: Mapping = { key: 'region', source: 'fixed', value: ' demo ' }
const ref = (k: string) => '$' + '{' + k + '}'
const fields = stackFields([
  { key: 'envTag', type: 'string' },
  { key: '启用', type: 'bool' },
  { key: 'secret', type: 'string', sensitive: true },
  { key: 'nodes', type: 'host' },
  ...['hostName', 'hostIp', 'stackId', '{other}'].map((key) => ({ key, type: 'string' as const })),
])
it('只提供堆栈编号和已保存版本可共享的参数', () => {
  expect(fields).toEqual(['stackId', 'envTag', '启用'])
})
it.each(fields)('堆栈字段 %s 同形往返', (key) => {
  const input = { ...cmd, paramMappings: { region: ref(key) } }
  const rows = read(input)!
  expect(rows).toEqual([{ key: 'region', source: 'field', value: key }])
  expect(encode(rows, script, fields)).toEqual(input.paramMappings)
  expect(encode([{ ...fixed, value: ref(key) }], script, fields)).toBeUndefined()
})
it.each(['', '	 false ', '字'.repeat(682) + '12', 'a\r\nb', '9007199254740993'])(
  '固定文本原文保留 %#',
  (value) => {
    expect(encode([{ ...fixed, value }], script, fields)).toEqual({ region: value })
  },
)
it.each([
  'a' + ref('envTag'),
  ref('unknown'),
  ref('hostName'),
  ref('nodes'),
  ref('secret'),
  ref('stackId') + ref('envTag'),
])('拒绝拼接、主机字段和未声明的共享参数 %#', (value) => {
  const original = { ...cmd, paramMappings: { region: value } }
  const rows = read(original)!
  expect(encode(rows, script, fields)).toBeUndefined()
  expect(problem(original, list, fields)).toBeTruthy()
  expect(encode([{ ...fixed, value }], script, fields)).toBeUndefined()
})
it('特殊参数名作为自有属性传递', () => {
  expect(JSON.stringify(encode([{ ...fixed, key: '__proto__' }], script, fields))).toBe(
    '{"__proto__":" demo "}',
  )
})
it.each([
  { key: '' },
  { key: 'unknown' },
  { value: '\0' },
  { value: '界'.repeat(683) },
  { source: 'field', value: 'other' },
  { source: 'field', value: '' },
  { source: 'invalid' },
])('拦截无效来源、键和超长值 %#', (patch) => {
  expect(encode([{ ...fixed, ...patch } as Mapping], script, fields)).toBeUndefined()
})
it('不允许重复键、失效脚本、混合类型或未知结构', () => {
  expect(issue(fixed, 1, [fixed, fixed], script, fields)).toBe(L.duplicate)
  expect(encode([fixed, fixed], script, fields)).toBeUndefined()
  expect(problem(cmd, [], fields)).toBe(L.unavailable)
  for (const paramMappings of [null, [fixed], { region: 23 }])
    expect(read({ ...cmd, paramMappings } as unknown as typeof cmd)).toBeUndefined()
})
it.each([
  { appId: 'other' },
  { envId: 'other' },
  { appId: undefined },
  { sha256: 'bad' },
  { approvedSha256: 'b'.repeat(64) },
  { digestMismatch: true },
  { status: 'revoked' },
  { scriptName: ' ' },
  { paramRules: undefined },
  { paramRules: { a: '' } },
  { paramRules: { 'a-b': 'v' } },
  { paramRules: { bad: true } },
  { paramRules: { x: 'x'.repeat(257) } },
])('拒绝错属、无效和异常声明 %#', (patch) => {
  expect(catalog([{ ...row, ...patch } as typeof row], 'main', 'a')).toEqual([])
})
it('重复脚本编号不开放候选，64 个合法声明可用', () => {
  expect(catalog([row, row], 'main', 'a')).toEqual([])
  const paramRules = Object.fromEntries(Array.from({ length: 64 }, (_, i) => ['p' + i, '.*']))
  expect(catalog([{ ...row, paramRules }], 'main', 'a')[0].keys).toHaveLength(64)
  expect(catalog([{ ...row, paramRules: { ...paramRules, extra: 'x' } }], 'main', 'a')).toEqual([])
})
it('整组及每个带版本标记的条目都归属本版', () => {
  const valid = { templateId: 't', templateVersion: 'v', commands: [cmd], statusChecks: [] }
  expect(sameVersion(valid, 't', 'v')).toBe(true)
  for (const patch of [
    { templateId: 'x' },
    { templateVersion: 'b' },
    { commands: [{ ...cmd, templateId: 'x' }] },
    { statusChecks: [{ templateVersion: 'other' }] },
    { commands: null },
  ])
    expect(sameVersion({ ...valid, ...patch } as typeof valid, 't', 'v')).toBe(false)
})
