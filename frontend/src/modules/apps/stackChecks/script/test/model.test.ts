import { expect, it } from 'vitest'
import { checked, known, switchType, type Draft } from '../../model'
import { argumentsFor, catalog, compatible, encode, protectedScript, valueError } from '../model'
import { scriptSession } from '../access'

const hash = 'a'.repeat(64)
const item = {
  appId: 'a',
  id: 's',
  type: 'shell',
  paramRules: { zone: '.*' },
  executeUser: 'svc-1',
  scriptName: 'sample',
  sha256: hash,
  status: 'approved',
}
const list = (...items: unknown[]) => catalog(items, 'dev', 'a')
const [script] = list(item)
const cfg = { scriptId: 's', scriptArgs: { zone: '  ' }, executeUser: 'svc-1' }
const old = { name: 'check', checkType: 'script', config: cfg, timeoutSeconds: 1 }
const rows = [{ key: 'zone', value: '  ' }]
const paramRules = (n: number) =>
  Object.fromEntries(Array.from({ length: n }, (_, i) => ['a' + i, '.*']))
it('只保留列表元数据，忽略正文和规则原文', () => {
  const marker = crypto.randomUUID()
  expect(
    list({
      ...item,
      content: marker,
      paramRules: { zone: marker },
      envId: 'dev',
      approvedSha256: hash.toUpperCase(),
    }),
  ).toEqual([
    { id: 's', name: 'sample', digest: hash, kind: 'shell', user: 'svc-1', keys: ['zone'] },
  ])
})
it.each(['shell', 'sh', 'python', 'python3'])('解释器 %s 和可选绑定账号', (type) => {
  const [s] = list({ ...item, type, executeUser: undefined })
  expect(s.kind).toBe(type.startsWith('p') ? 'python' : 'shell')
  expect(encode({}, s, rows, 0)).toEqual({
    scriptId: 's',
    scriptArgs: cfg.scriptArgs,
    expectExitCode: 0,
  })
})
it.each([
  { appId: 'b' },
  { appId: undefined },
  { environmentId: 'lab' },
  { envId: 'lab' },
  { scriptStatus: 'pending' },
  { status: 'revoked' },
  { status: 'submitted' },
  { sha256: 'bad' },
  { digestMismatch: true },
  { digestMismatch: null },
  { approvedSha256: '1'.repeat(64) },
  { type: 'other' },
  { type: undefined },
  { id: ' a' },
  { id: '' },
  { scriptName: ' ' },
  { executeUser: 'a'.repeat(33) },
  { executeUser: 'a b' },
  { executeUser: null },
  { paramRules: undefined },
  { paramRules: null },
  { paramRules: [] },
  { paramRules: paramRules(65) },
  { paramRules: { x: '' } },
  { paramRules: { x: '界'.repeat(86) } },
  { paramRules: { x: 3 } },
  { paramRules: { 'a b': '.*' } },
  { paramRules: { ['a'.repeat(65)]: '.*' } },
])('不安全或不完整的登记不能选择 %#', (patch) => expect(list({ ...item, ...patch })).toEqual([]))
it('相同编号、账号匹配歧义、同摘要规则冲突均须排除', () => {
  expect(list(item, item)).toEqual([])
  const extra = { ...item, id: 't', type: 'sh' }
  expect(list(item, { ...extra, executeUser: '' })).toEqual([])
  expect(list(item, { ...extra, paramRules: { zone: 'other' } })).toEqual([])
  expect(list(item, { ...extra, executeUser: 'second' })).toHaveLength(2)
  expect(list(item, extra)).toHaveLength(2)
})
const forbidden =
  'PATH IFS ENV BASH_ENV SHELLOPTS BASHOPTS CDPATH GCONV_PATH LC_ALL LANG LOCPATH NLSPATH TMPDIR LD_ LD_EXTRA PYTHON PYTHONPATH password databaseUrl auth_token COOKIE'.split(
    ' ',
  )
it.each(forbidden)('拒绝保留或敏感声明 %s', (key) => {
  expect(list({ ...item, paramRules: { [key]: '.*' } })).toEqual([])
  expect(protectedScript({ ...cfg, scriptArgs: { [key]: 'test' } })).toBe(true)
})
it('参数名、登记账号、条数和表达式的合法上限', () => {
  const rules = {
    ...paramRules(61),
    ['a'.repeat(64)]: '界'.repeat(85) + 'a',
    path: '.*',
    python: '.*',
  }
  expect(list({ ...item, executeUser: 'a'.repeat(32), paramRules: rules })[0].keys).toHaveLength(64)
})
it.each([0, 1, 255])('退出码 %i，保留原空白及非脚本配置', (code) => {
  const c = { ...cfg, scriptType: 'sh', scriptDigest: hash, extra: 1, targetHosts: ['x'] }
  expect(encode(c, script, argumentsFor(c, script), code)).toEqual({ ...c, expectExitCode: code })
})
it.each([-1, 256, 1.5, '0', '', NaN, Infinity, null])('无效退出码 %#', (code) => {
  expect(encode(cfg, script, rows, code)).toBeUndefined()
  expect(checked([{ ...old, config: { ...cfg, expectExitCode: code } }])).toBeUndefined()
})
it.each(['', ' \r\n ', '0', 'false', '界'.repeat(682) + 'aa'])(
  '空文本、数字文本和多字节文本 %#',
  (value) => {
    expect(encode({}, script, [{ key: 'zone', value }], 0)?.scriptArgs).toEqual({ zone: value })
  },
)
it.each(['a\0b', '\ud800', '界'.repeat(683), false, 0, null, undefined])(
  '拒绝非法参数 %#',
  (value) => {
    expect(valueError(value)).toBeTruthy()
  },
)
it('六个内置名与普通声明一样逐项填写', () => {
  const names = [
    'HIOPS_ACTION',
    'HIOPS_SERVICE',
    'HIOPS_VERSION',
    'HIOPS_FROM_VERSION',
    'HIOPS_HOST',
    'HIOPS_ARTIFACT_DIR',
  ].sort()
  const [s] = list({ ...item, paramRules: Object.fromEntries(names.map((k) => [k, '.*'])) })
  const args = argumentsFor({}, s)
  expect(args.map((a) => a.key)).toEqual(names)
  expect(encode({}, s, args, 0)).toBeUndefined()
  const values = args.map((a, i) => ({ ...a, value: String(i) }))
  expect(encode({}, s, values, 0)?.scriptArgs).toEqual(
    Object.fromEntries(names.map((k, i) => [k, String(i)])),
  )
})
it('不补内置字段，不执行声明表达式，不接受少项、未知或重复键', () => {
  const [s] = list({ ...item, paramRules: { stackId: '[a-z]+', hostName: '[a-z]+' } })
  const next = argumentsFor({}, s)
  expect(next).toEqual([{ key: 'hostName' }, { key: 'stackId' }])
  for (const a of [
    next,
    [],
    rows,
    [...rows, ...rows],
    [
      { key: 'hostName', value: 'x' },
      { key: 'hostName', value: 'y' },
    ],
    [
      { key: 'hostName', value: 'x' },
      { key: 'other', value: 'z' },
    ],
  ])
    expect(encode({}, s, a, 0)).toBeUndefined()
})
it('以自有键读写参数', () => {
  const [s] = list({ ...item, paramRules: JSON.parse('{"__proto__":".*","constructor":".*"}') })
  const blank = argumentsFor({}, s)
  expect(blank.every((r) => r.value === undefined)).toBe(true)
  const result = encode(
    {},
    s,
    blank.map((a) => ({ ...a, value: '1' })),
    0,
  )
  expect(JSON.stringify(result?.scriptArgs)).toBe('{"__proto__":"1","constructor":"1"}')
})
it.each([{ scriptName: 'sample' }, { scriptDigest: hash }, { ...cfg, scriptName: 'sample' }])(
  '名称和摘要不能代替登记编号，也不能用名称指定第二个脚本 %#',
  (config) => {
    expect(checked([{ ...old, config }])).toBeUndefined()
  },
)
it.each([
  { ...cfg, scriptDigest: 'b'.repeat(64) },
  { ...cfg, executeUser: 'other' },
  { ...cfg, scriptType: 'python' },
  { ...cfg, scriptArgs: { old: 'v' } },
])('登记条件不符时重选脚本清空参数，保留扩展与目标 %#', (prior) => {
  const extra = { future: 3, targetHosts: ['test'] }
  const c = { ...extra, ...prior }
  expect(compatible(c, script)).toBe(false)
  const row = { ...old, config: c }
  expect(checked([row])).toEqual([row])
  expect(argumentsFor(c, script)[0].value).toBeUndefined()
  expect(encode(c, script, rows, 255)).toEqual({ ...extra, ...cfg, expectExitCode: 255 })
})
it('新切换的行要选脚本，撤权后不能提交，授权标识不进入请求', () => {
  const row: Draft = switchType(
    { ...old, checkType: 'tcp', config: { host: 'x', port: 1 } },
    'script',
  )
  expect(known(row)).toBe(true)
  expect(checked([row])).toBeUndefined()
  const session = {}
  const pending = { ...old, [scriptSession]: session }
  expect(checked([pending], {})).toBeUndefined()
  expect(checked([pending])).toBeUndefined()
  expect(Reflect.ownKeys(checked([pending], session)![0])).toEqual(Reflect.ownKeys(old))
  expect(checked([old])).toEqual([old])
})
it('保护旧参数，拒绝写回或换型', () => {
  const c = { ...cfg, scriptArgs: { zone: 'Bearer ' + crypto.randomUUID() } }
  const row = { ...old, config: c }
  expect(checked([row])).toBeUndefined()
  expect(switchType(row, 'tcp')).toBe(row)
  expect(encode(c, script, rows, 0)).toBeUndefined()
})
