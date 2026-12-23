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
it('字段仅限本版解析器支持的八项，大小写敏感', () => {
  expect(stackFields).toEqual([
    'stackId',
    'hostName',
    'hostIp',
    'port',
    'workPath',
    'logPath',
    'runUser',
    'processRule',
  ])
})
it.each(stackFields)('堆栈字段 %s 同形往返', (key) => {
  const input = { ...cmd, paramMappings: { region: ref(key) } }
  const rows = read(input)!
  expect(rows).toEqual([{ key: 'region', source: 'field', value: key }])
  expect(encode(rows, script, input)).toEqual(input.paramMappings)
  expect(encode([{ ...fixed, value: ref(key) }], script, cmd)).toBeUndefined()
})
it.each(['', '	 false ', '字'.repeat(682) + '12', 'a\r\nb', '9007199254740993'])(
  '固定文本原文保留 %#',
  (value) => {
    expect(encode([{ ...fixed, value }], script, cmd)).toEqual({ region: value })
  },
)
it.each(['a' + ref('hostName'), ref('unknown'), ref('stackId') + ref('port')])(
  '历史复合值仅原样保留 %#',
  (value) => {
    const original = { ...cmd, paramMappings: { region: value } }
    const rows = read(original)!
    expect(rows[0].source).toBe('legacy')
    expect(encode(rows, script, original)).toEqual(original.paramMappings)
    expect(encode(rows, script, cmd)).toBeUndefined()
    expect(encode([{ ...fixed, value }], script, cmd)).toBeUndefined()
  },
)
it('特殊参数名作为自有属性传递', () => {
  expect(JSON.stringify(encode([{ ...fixed, key: '__proto__' }], script, cmd))).toBe(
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
  expect(encode([{ ...fixed, ...patch } as Mapping], script, cmd)).toBeUndefined()
})
it('不允许重复键、失效脚本、混合类型或未知结构', () => {
  expect(issue(fixed, 1, [fixed, fixed], script, cmd)).toBe(L.duplicate)
  expect(encode([fixed, fixed], script, cmd)).toBeUndefined()
  expect(problem(cmd, [])).toBe(L.unavailable)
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
